// Package doc implements `prism doc <pkg> [Symbol]` — an offline, local
// dependency API reader for Go, Rust, JS/TS, and Python.
//
// It resolves exact pinned versions from go.mod, Cargo.lock, package-lock.json,
// pnpm-lock.yaml, package.json, and pyproject.toml / .venv, then reads real
// signatures, types, and doc comments directly from local caches (GOMODCACHE,
// CARGO_HOME/registry/src, node_modules, .venv/lib/python*/site-packages) with
// zero network calls.
package doc

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
)

const version = "1.0.0"

// Symbol represents an exported API item read from a local dependency.
type Symbol struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"` // func, method, type, struct, interface, enum, trait, class, const, var
	Sig     string   `json:"sig"`
	Doc     string   `json:"doc,omitempty"`
	File    string   `json:"file,omitempty"`
	Line    int      `json:"line,omitempty"`
	Members []string `json:"members,omitempty"` // struct fields, interface methods, enum variants, class methods
}

// PackageDoc is the resolved documentation for a dependency package.
type PackageDoc struct {
	Name      string   `json:"name"`
	Version   string   `json:"version,omitempty"`
	Ecosystem string   `json:"ecosystem"` // go, rust, js, py
	SourceDir string   `json:"source_dir"`
	Doc       string   `json:"doc,omitempty"`
	Symbols   []Symbol `json:"symbols"`
}

// Result is the prism/1 JSON payload for `prism doc --json`.
type Result struct {
	Package PackageDoc `json:"package"`
	Query   string     `json:"query,omitempty"`
	Match   *Symbol    `json:"match,omitempty"`
	Matches []Symbol   `json:"matches,omitempty"`
}

type options struct {
	dir    string
	lang   string
	pkg    string
	symbol string
	all    bool
	max    int
	json   bool
	args   []string
}

// Run executes `prism doc` with os.Stdout/os.Stderr.
func Run(args []string) int {
	return runTo(args, os.Stdout, os.Stderr)
}

func runTo(args []string, stdout, stderr io.Writer) int {
	o := options{max: 40, args: args}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			printHelp(stdout)
			return 0
		case a == "-V" || a == "--version":
			fmt.Fprintln(stdout, "doc", version)
			return 0
		case a == "--json":
			o.json = true
		case a == "--all" || a == "-a":
			o.all = true
		case (a == "--dir" || a == "-C") && i+1 < len(args):
			i++
			o.dir = args[i]
		case strings.HasPrefix(a, "--dir="):
			o.dir = strings.TrimPrefix(a, "--dir=")
		case a == "--lang" && i+1 < len(args):
			i++
			o.lang = strings.ToLower(args[i])
		case strings.HasPrefix(a, "--lang="):
			o.lang = strings.ToLower(strings.TrimPrefix(a, "--lang="))
		case (a == "--max" || a == "-n") && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return fail(o, stdout, stderr, report.CodeUsage, "invalid --max value: "+args[i], nil)
			}
			o.max = n
		case strings.HasPrefix(a, "--max="):
			n, err := strconv.Atoi(strings.TrimPrefix(a, "--max="))
			if err != nil || n < 0 {
				return fail(o, stdout, stderr, report.CodeUsage, "invalid --max value", nil)
			}
			o.max = n
		case strings.HasPrefix(a, "-"):
			return fail(o, stdout, stderr, report.CodeUsage, "unknown flag: "+a, nil)
		default:
			pos = append(pos, a)
		}
	}

	if len(pos) == 0 {
		return fail(o, stdout, stderr, report.CodeUsage, "usage: prism doc <pkg> [Symbol] (try prism doc --help)", nil)
	}
	o.pkg = pos[0]
	if len(pos) > 1 {
		o.symbol = pos[1]
	}

	cwd := o.dir
	if cwd == "" {
		cwd, _ = os.Getwd()
	} else if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	pdoc, err := Resolve(cwd, o.pkg, o.lang, o.all)
	if err != nil {
		return fail(o, stdout, stderr, report.CodeNoMatch, err.Error(), nil)
	}

	// Symbol detail query.
	if o.symbol != "" {
		matches := matchSymbol(pdoc.Symbols, o.symbol)
		if len(matches) == 0 {
			cands := suggestSymbols(pdoc.Symbols, o.symbol, 6)
			msg := fmt.Sprintf("symbol %q not found in %s", o.symbol, pdoc.Name)
			if len(cands) > 0 && !o.json {
				msg += fmt.Sprintf(" (did you mean: %s?)", strings.Join(cands, ", "))
			}
			return fail(o, stdout, stderr, report.CodeNoMatch, msg, cands)
		}
		if o.json {
			return writeJSON(o, cwd, pdoc, matches, stdout)
		}
		renderSymbolDetail(stdout, pdoc, matches)
		return 0
	}

	if o.json {
		return writeJSON(o, cwd, pdoc, nil, stdout)
	}
	renderPackageOverview(stdout, pdoc, o.max)
	return 0
}

// Resolve locates and reads local dependency documentation across ecosystems.
func Resolve(cwd, pkg, lang string, includePrivate bool) (*PackageDoc, error) {
	ecosystems := detectEcosystemOrder(cwd, pkg, lang)
	var errs []string
	for _, eco := range ecosystems {
		var (
			pdoc *PackageDoc
			err  error
		)
		switch eco {
		case "go":
			pdoc, err = resolveGo(cwd, pkg, includePrivate)
		case "rust":
			pdoc, err = resolveRust(cwd, pkg, includePrivate)
		case "js":
			pdoc, err = resolveJS(cwd, pkg, includePrivate)
		case "py":
			pdoc, err = resolvePython(cwd, pkg, includePrivate)
		}
		if err == nil && pdoc != nil {
			sortSymbols(pdoc.Symbols)
			return pdoc, nil
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", eco, err))
		}
	}
	if len(errs) == 0 {
		return nil, fmt.Errorf("could not locate package %q locally", pkg)
	}
	return nil, fmt.Errorf("package %q not found locally (%s)", pkg, strings.Join(errs, "; "))
}

func detectEcosystemOrder(cwd, pkg, lang string) []string {
	switch lang {
	case "go", "golang":
		return []string{"go"}
	case "rust", "rs", "cargo":
		return []string{"rust"}
	case "js", "ts", "node", "npm":
		return []string{"js"}
	case "py", "python":
		return []string{"py"}
	}

	var order []string
	add := func(e string) {
		for _, x := range order {
			if x == e {
				return
			}
		}
		order = append(order, e)
	}

	// Strong syntax hints from the package name itself.
	if strings.HasPrefix(pkg, "@") {
		add("js")
	}
	if strings.Contains(pkg, "/") && strings.Contains(strings.Split(pkg, "/")[0], ".") {
		add("go")
	}

	// Manifest presence walking up from cwd.
	if findUp(cwd, "go.mod") != "" {
		add("go")
	}
	if findUp(cwd, "Cargo.toml") != "" || findUp(cwd, "Cargo.lock") != "" {
		add("rust")
	}
	if findUp(cwd, "package.json") != "" || findUp(cwd, "node_modules") != "" {
		add("js")
	}
	if findUp(cwd, "pyproject.toml") != "" || findUp(cwd, "requirements.txt") != "" || findVenv(cwd) != "" {
		add("py")
	}

	// Fallback: try all remaining ecosystems (covers Go stdlib outside a Go repo, etc.).
	for _, e := range []string{"go", "rust", "js", "py"} {
		add(e)
	}
	return order
}

func matchSymbol(syms []Symbol, query string) []Symbol {
	q := strings.TrimSpace(query)
	var exact, ci, suffix []Symbol
	qLow := strings.ToLower(q)
	for _, s := range syms {
		if s.Name == q {
			exact = append(exact, s)
			continue
		}
		sLow := strings.ToLower(s.Name)
		if sLow == qLow {
			ci = append(ci, s)
			continue
		}
		if strings.HasSuffix(sLow, "."+qLow) || strings.HasSuffix(sLow, "::"+qLow) {
			suffix = append(suffix, s)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	if len(ci) > 0 {
		return ci
	}
	if len(suffix) > 0 {
		return suffix
	}
	// Substring fallback if concise.
	var sub []Symbol
	for _, s := range syms {
		if strings.Contains(strings.ToLower(s.Name), qLow) {
			sub = append(sub, s)
		}
	}
	if len(sub) > 0 && len(sub) <= 8 {
		return sub
	}
	return nil
}

func suggestSymbols(syms []Symbol, query string, limit int) []string {
	q := strings.ToLower(query)
	var out []string
	for _, s := range syms {
		n := strings.ToLower(s.Name)
		if strings.Contains(n, q) || (len(q) >= 3 && strings.Contains(q, n)) {
			out = append(out, s.Name)
			if len(out) >= limit {
				break
			}
		}
	}
	if len(out) == 0 {
		for _, s := range syms {
			if len(q) > 0 && len(s.Name) > 0 && strings.ToLower(s.Name[:1]) == q[:1] {
				out = append(out, s.Name)
				if len(out) >= limit {
					break
				}
			}
		}
	}
	return out
}

func sortSymbols(syms []Symbol) {
	kindOrder := map[string]int{
		"type": 0, "struct": 0, "interface": 0, "trait": 0, "enum": 0, "class": 0,
		"func": 1, "method": 2, "const": 3, "var": 4,
	}
	sort.SliceStable(syms, func(i, j int) bool {
		ki, kj := kindOrder[syms[i].Kind], kindOrder[syms[j].Kind]
		if ki != kj {
			return ki < kj
		}
		return syms[i].Name < syms[j].Name
	})
}

func renderPackageOverview(w io.Writer, pdoc *PackageDoc, max int) {
	ver := ""
	if pdoc.Version != "" {
		ver = " " + pdoc.Version
	}
	fmt.Fprintf(w, "%s%s (%s) — %s\n", pdoc.Name, ver, pdoc.Ecosystem, pdoc.SourceDir)
	if pdoc.Doc != "" {
		fmt.Fprintf(w, "%s\n", firstSentence(pdoc.Doc, 140))
	}
	if len(pdoc.Symbols) == 0 {
		fmt.Fprintln(w, "(no exported symbols found)")
		return
	}

	limit := len(pdoc.Symbols)
	if max > 0 && limit > max {
		limit = max
	}
	fmt.Fprintf(w, "\n%d exported symbols", len(pdoc.Symbols))
	if limit < len(pdoc.Symbols) {
		fmt.Fprintf(w, " (showing %d; use --max 0 for all)", limit)
	}
	fmt.Fprintln(w, ":")

	for _, s := range pdoc.Symbols[:limit] {
		sig := truncateLine(s.Sig, 108)
		fmt.Fprintf(w, "  %-9s %s\n", s.Kind, sig)
		if s.Doc != "" {
			fmt.Fprintf(w, "            %s\n", firstSentence(s.Doc, 100))
		}
	}

	// Actionable next: hints.
	fmt.Fprintln(w)
	top := pdoc.Symbols[0].Name
	fmt.Fprintf(w, "next: prism doc %s %s   inspect full signature & doc\n", shellQuote(pdoc.Name), shellQuote(top))
	if pdoc.Symbols[0].File != "" {
		fmt.Fprintf(w, "next: seek %s:%s   read implementation source\n", shellQuote(pdoc.Symbols[0].File), top)
	}
}

func renderSymbolDetail(w io.Writer, pdoc *PackageDoc, matches []Symbol) {
	ver := ""
	if pdoc.Version != "" {
		ver = " " + pdoc.Version
	}
	fmt.Fprintf(w, "%s%s (%s)\n", pdoc.Name, ver, pdoc.Ecosystem)
	for idx, s := range matches {
		if idx > 0 {
			fmt.Fprintln(w, "---")
		}
		loc := ""
		if s.File != "" {
			loc = fmt.Sprintf("  [%s:%d]", s.File, s.Line)
		}
		fmt.Fprintf(w, "\n%s %s%s\n", s.Kind, s.Name, loc)
		fmt.Fprintf(w, "  %s\n", s.Sig)
		if s.Doc != "" {
			fmt.Fprintln(w)
			for _, line := range strings.Split(strings.TrimSpace(s.Doc), "\n") {
				fmt.Fprintf(w, "  %s\n", line)
			}
		}
		if len(s.Members) > 0 {
			fmt.Fprintln(w, "\n  members:")
			limit := len(s.Members)
			if limit > 30 {
				limit = 30
			}
			for _, m := range s.Members[:limit] {
				fmt.Fprintf(w, "    %s\n", truncateLine(m, 110))
			}
			if len(s.Members) > limit {
				fmt.Fprintf(w, "    … (%d more)\n", len(s.Members)-limit)
			}
		}
	}
	if len(matches) > 0 && matches[0].File != "" {
		fmt.Fprintf(w, "\nnext: seek %s:%s   read full source body\n", shellQuote(matches[0].File), matches[0].Name)
	}
}

func writeJSON(o options, cwd string, pdoc *PackageDoc, matches []Symbol, stdout io.Writer) int {
	info, _ := repo.Detect(cwd)
	env := report.New("doc", version, o.args, info)
	res := Result{
		Package: *pdoc,
		Query:   o.symbol,
	}
	if len(matches) == 1 {
		m := matches[0]
		res.Match = &m
		res.Matches = matches
	} else if len(matches) > 1 {
		res.Matches = matches
	} else if o.max > 0 && len(res.Package.Symbols) > o.max {
		env.Truncated = &report.Truncated{Shown: o.max, Total: len(res.Package.Symbols)}
		res.Package.Symbols = res.Package.Symbols[:o.max]
	}
	if len(matches) > 0 && matches[0].File != "" {
		env.Next = append(env.Next, report.Next{
			Cmd: fmt.Sprintf("seek %s:%s", shellQuote(matches[0].File), matches[0].Name),
			Why: "read full implementation source",
		})
	} else if len(pdoc.Symbols) > 0 {
		env.Next = append(env.Next, report.Next{
			Cmd: fmt.Sprintf("prism doc %s %s", shellQuote(pdoc.Name), shellQuote(pdoc.Symbols[0].Name)),
			Why: "inspect full signature and doc comment",
		})
	}
	env.Result = res
	if err := report.Write(stdout, env); err != nil {
		return 1
	}
	return 0
}

func fail(o options, stdout, stderr io.Writer, code, msg string, cands []string) int {
	if o.json {
		cwd := o.dir
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		info, _ := repo.Detect(cwd)
		env := report.New("doc", version, o.args, info)
		env.Fail(code, msg, cands...)
		_ = report.Write(stdout, env)
		if code == report.CodeUsage {
			return 2
		}
		return 1
	}
	fmt.Fprintf(stderr, "doc: %s\n", msg)
	if code == report.CodeUsage {
		return 2
	}
	return 1
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `prism doc v%s — offline local dependency API reader

USAGE:
  prism doc <pkg> [Symbol] [flags]

Reads exact pinned versions from go.mod, Cargo.lock, package-lock.json /
pnpm-lock.yaml / package.json, or pyproject.toml / .venv and extracts real
signatures, types, and doc comments directly from local caches with zero
network calls.

EXAMPLES:
  prism doc golang.org/x/sys/unix          list exported symbols of pinned Go package
  prism doc net/http Request               inspect Go stdlib http.Request & methods
  prism doc serde Deserialize              inspect pinned Rust crate trait from Cargo cache
  prism doc react useEffect                inspect TypeScript .d.ts from node_modules
  prism doc pydantic BaseModel             inspect Python package from .venv

FLAGS:
  --lang <go|rust|js|py>   force ecosystem instead of auto-detecting
  --dir, -C <path>         project directory (default: cwd)
  --max, -n <N>            max symbols to list (default 40; 0 = unlimited)
  --all, -a                include unexported/private symbols
  --json                   emit prism/1 JSON envelope
  -h, --help               show this help
`, version)
}

func findUp(start, name string) string {
	dir := start
	for {
		cand := filepath.Join(dir, name)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func firstSentence(doc string, limit int) string {
	s := strings.TrimSpace(doc)
	if s == "" {
		return ""
	}
	// Take first paragraph.
	if idx := strings.Index(s, "\n\n"); idx > 0 {
		s = s[:idx]
	}
	s = strings.Join(strings.Fields(s), " ")
	return truncateLine(s, limit)
}

func truncateLine(s string, limit int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if limit <= 0 || len(s) <= limit {
		return s
	}
	if limit <= 3 {
		return s[:limit]
	}
	return s[:limit-1] + "…"
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '/' || r == '.' || r == '_' || r == '-' || r == ':' || r == '@' || r == '+') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
