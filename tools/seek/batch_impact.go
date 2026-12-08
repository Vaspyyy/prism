package seek

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Vaspyyy/prism/evidence"
	"github.com/Vaspyyy/prism/ref"
	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
	"github.com/Vaspyyy/prism/testcmd"
	"github.com/Vaspyyy/prism/tools/seek/internal/files"
	"github.com/Vaspyyy/prism/tools/seek/internal/group"
	"github.com/Vaspyyy/prism/tools/seek/internal/render"
	"github.com/Vaspyyy/prism/tools/seek/internal/search"
	"github.com/Vaspyyy/prism/work"
)

// ImpactCaller is a non-test caller or usage of a target symbol.
type ImpactCaller struct {
	Ref  string `json:"ref"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Kind string `json:"kind,omitempty"`
	Text string `json:"text"`
}

// ImpactImpl is a trait/interface implementation or method receiver tied to a type/trait.
type ImpactImpl struct {
	Ref  string `json:"ref"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Kind string `json:"kind"`
	Sig  string `json:"sig"`
}

// ImpactReport summarizes the definition, callers, implementations, and test mentions
// of a single Prism ref. Exported so `recap --impact` can call it in-process.
type ImpactReport struct {
	Target  string         `json:"target"`
	Ref     string         `json:"ref"`
	Kind    string         `json:"kind"`
	Line    int            `json:"line"`
	End     int            `json:"end"`
	Sig     string         `json:"sig,omitempty"`
	Word    string         `json:"word"`
	Callers []ImpactCaller `json:"callers"`
	Impls   []ImpactImpl   `json:"impls"`
	Tests   []string       `json:"tests"`
	Next    []report.Next  `json:"next,omitempty"`
}

// AnalyzeImpact computes in-process impact analysis for one or more Prism refs
// in info.Root. If paths is nil, it lists the repository files once and reuses
// the list across all targetRefs.
func AnalyzeImpact(info *repo.Info, targetRefs []string, paths []string) ([]ImpactReport, error) {
	if info == nil {
		return nil, fmt.Errorf("impact analysis requires a repository or working directory")
	}
	prevShown := shown
	shown = printedPaths(info)
	defer func() { shown = prevShown }()

	if paths == nil {
		var err error
		paths, err = files.List([]string{info.Root}, files.Options{})
		if err != nil {
			return nil, err
		}
	}

	// Cache file reads & symbol parses across refs in the same batch.
	srcCache := map[string]source{}
	tsCache := map[string][]ref.Target{}
	getFile := func(rel string) (source, []ref.Target, bool) {
		if s, ok := srcCache[rel]; ok {
			return s, tsCache[rel], true
		}
		data, skip := search.Read(info.Abs(rel))
		if skip != "" {
			return source{}, nil, false
		}
		s := source{rel: rel, data: data}
		ts := ref.Targets(rel, group.Symbols(rel, data))
		srcCache[rel] = s
		tsCache[rel] = ts
		return s, ts, true
	}

	out := make([]ImpactReport, 0, len(targetRefs))
	cwd := workDir()
	for _, raw := range targetRefs {
		r := ref.Parse(raw, info.IsRev)
		if r.Path == "" || (r.Name == "" && !r.IsLocation()) {
			continue
		}
		rel := r.Path
		if res, err := info.Resolve(r.Path, "."); err == nil && res.Exists {
			rel = res.Rel
		}
		s, ts, ok := getFile(rel)
		if !ok {
			continue
		}
		m := ref.Match(r, ts, []string{rel})
		if len(m) == 0 {
			continue
		}
		idx := m[0]
		t := ts[idx]
		refs := ref.Refs(ts)
		word := nameWord(t)
		p, err := search.Compile(word, search.Options{Fixed: true})
		if err != nil {
			continue
		}
		inDefs := map[string][][2]int{
			rel: {{t.Line, max(t.End, t.Line)}},
		}
		rest, _ := elsewhere(paths, p, inDefs, false)
		render.Order(rest)
		ms := testMentions(rest, word)

		rep := ImpactReport{
			Target:  raw,
			Ref:     refs[idx].String(),
			Kind:    t.Kind,
			Line:    t.Line,
			End:     t.End,
			Sig:     firstSig(s.data, t.Line),
			Word:    word,
			Callers: []ImpactCaller{},
			Impls:   []ImpactImpl{},
			Tests:   []string{},
		}

		testSet := map[string]bool{}
		var testTargets []ref.Target
		for _, tm := range ms {
			if !testSet[tm.ref] {
				testSet[tm.ref] = true
				rep.Tests = append(rep.Tests, tm.ref)
				testTargets = append(testTargets, tm.test)
			}
		}

		seenCaller := map[string]bool{}
		seenImpl := map[string]bool{}
		for _, gf := range rest {
			fpath := shown(gf.Path)
			var fts []ref.Target
			var frefs []ref.Ref
			for _, g := range gf.Groups {
				if g.Test != "" {
					continue // listed under Tests
				}
				// Check if this group's symbol is an implementation/method of our target type/trait.
				if g.Sym >= 0 && isImplOf(g, word, t.Kind) {
					if fts == nil {
						fts = ref.Targets(fpath, gf.Syms)
						frefs = ref.Refs(fts)
					}
					iref := frefs[g.Sym].String()
					if !seenImpl[iref] {
						seenImpl[iref] = true
						rep.Impls = append(rep.Impls, ImpactImpl{
							Ref:  iref,
							Path: fpath,
							Line: g.Line,
							Kind: g.Kind,
							Sig:  g.Sig,
						})
					}
					continue
				}
				// Regular non-test caller / usage.
				var callerRef string
				if g.Sym >= 0 {
					if fts == nil {
						fts = ref.Targets(fpath, gf.Syms)
						frefs = ref.Refs(fts)
					}
					callerRef = frefs[g.Sym].String()
				} else if len(g.Hits) > 0 {
					callerRef = ref.Location(fpath, g.Hits[0].Line, 0).String()
				}
				if callerRef == "" || seenCaller[callerRef] || testSet[callerRef] {
					continue
				}
				// Skip pure comment/string mentions when classifying callers.
				var codeHit *group.Hit
				for hi := range g.Hits {
					lbl := g.Hits[hi].Label
					if lbl != "comment" && lbl != "string" {
						codeHit = &g.Hits[hi]
						break
					}
				}
				if codeHit == nil {
					continue
				}
				seenCaller[callerRef] = true
				rep.Callers = append(rep.Callers, ImpactCaller{
					Ref:  callerRef,
					Path: fpath,
					Line: codeHit.Line,
					Kind: codeHit.Label,
					Text: strings.TrimSpace(codeHit.Text),
				})
			}
		}

		if len(testTargets) > 0 && cwd != "" {
			next := testcmd.Next(info.Root, cwd, testTargets, evidence.Mentions, word)
			if len(next) > report.MaxNext {
				next = next[:report.MaxNext]
			}
			rep.Next = next
		}
		out = append(out, rep)
	}
	return out, nil
}

// isImplOf reports whether group g defines an implementation, subclass, or
// receiver method for a type/interface/trait named word.
func isImplOf(g *group.Group, word, targetKind string) bool {
	if word == "" {
		return false
	}
	sig := g.Sig
	switch g.Kind {
	case "impl":
		// Rust: `impl Trait for Type` or `impl Type`
		return containsWord(sig, word)
	case "class", "struct", "record", "object":
		// Java/TS/Kotlin/C++/Python: `class X implements Trait`, `class X extends Base`, `class X(Base):`
		if strings.Contains(sig, "implements ") || strings.Contains(sig, "extends ") || strings.Contains(sig, " : ") || strings.Contains(sig, "(") {
			if lastPart(g.Name) != word && containsWord(sig, word) {
				return true
			}
		}
	case "func":
		// Go receiver method: `func (r *Type) Method(...)`
		if strings.HasPrefix(sig, "func (") && strings.Contains(sig, ")") {
			recv := sig[len("func ("):strings.IndexByte(sig, ')')]
			if containsWord(recv, word) && (targetKind == "type" || targetKind == "struct" || targetKind == "interface") {
				return true
			}
		}
	}
	return false
}

func containsWord(s, w string) bool {
	idx := 0
	for {
		k := strings.Index(s[idx:], w)
		if k < 0 {
			return false
		}
		a := idx + k
		b := a + len(w)
		left := a == 0 || !isWordChar(s[a-1])
		right := b == len(s) || !isWordChar(s[b])
		if left && right {
			return true
		}
		idx = a + 1
	}
}

func isWordChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func firstSig(data []byte, line int) string {
	if line < 1 {
		return ""
	}
	cur := 1
	pos := 0
	for pos < len(data) && cur < line {
		nl := bytes.IndexByte(data[pos:], '\n')
		if nl < 0 {
			return ""
		}
		pos += nl + 1
		cur++
	}
	end := bytes.IndexByte(data[pos:], '\n')
	if end < 0 {
		end = len(data)
	} else {
		end += pos
	}
	sig := strings.TrimSpace(strings.TrimSuffix(string(data[pos:end]), "\r"))
	if i := strings.IndexByte(sig, '{'); i > 0 {
		sig = strings.TrimSpace(sig[:i])
	}
	return sig
}

// isBatchRefs checks if pattern + o.paths are all Prism refs pointing to
// existing regular files (e.g. `seek a.go:Foo b.go:Bar c.go:Baz`).
func isBatchRefs(o options, info *repo.Info) ([]refPattern, bool) {
	if info == nil || o.patternFlag || o.so.Fixed || len(o.paths) == 0 || !strings.Contains(o.pattern, ":") {
		return nil, false
	}
	allArgs := make([]string, 0, 1+len(o.paths))
	allArgs = append(allArgs, o.pattern)
	allArgs = append(allArgs, o.paths...)
	for _, a := range allArgs {
		if !strings.Contains(a, ":") {
			return nil, false
		}
		// Reject directories passed as path scopes.
		if fi, err := os.Stat(a); err == nil && fi.IsDir() {
			return nil, false
		}
	}
	out := make([]refPattern, 0, len(allArgs))
	for _, a := range allArgs {
		sub := o
		sub.pattern = a
		rp, ok := asRef(sub, info)
		if !ok {
			return nil, false
		}
		out = append(out, rp)
	}
	return out, true
}

// batchRefSearch reads multiple symbol definitions across files in one call
// (`seek a.go:Foo b.go:Bar ...`) without running a repo-wide caller scan.
func batchRefSearch(out *bufio.Writer, errw io.Writer, args []string, o options, info *repo.Info, rps []refPattern, color bool, bg *background) int {
	cx := bg.context()
	budget := 400
	if o.budgetSet {
		if o.budget == 0 {
			budget = 1 << 30
		} else {
			budget = o.budget
		}
	}

	var (
		allDefFiles []*group.File
		jsonDefs    []report.Symbol
		missing     []string
		resolved    int
	)
	for _, rp := range rps {
		if rp.r.Rev != "" {
			missing = append(missing, rp.r.String()+" (revision refs require recap show)")
			continue
		}
		srcs, ts, why := readSources(info, rp.files)
		if why != "" {
			missing = append(missing, rp.r.String()+" ("+why+")")
			continue
		}
		m := ref.Match(rp.r, ts, rp.files)
		if len(m) == 0 {
			missing = append(missing, rp.r.String()+" (no matching definition)")
			continue
		}
		word, _, p, err := namePattern(o, ts[m[0]])
		if err != nil {
			missing = append(missing, rp.r.String()+" ("+err.Error()+")")
			continue
		}
		_ = word
		defFiles, _, whole := refDefs(info, srcs, ts, m, p)
		refs := ref.Refs(ts)
		defFiles = refBlocks(defFiles, whole, ts, m, refs, cx)
		allDefFiles = append(allDefFiles, defFiles...)
		for _, i := range m {
			t := ts[i]
			resolved++
			jsonDefs = append(jsonDefs, report.Symbol{
				Ref:   refs[i].String(),
				Path:  t.Path,
				Name:  t.Name,
				Kind:  t.Kind,
				Line:  t.Line,
				End:   t.End,
				Sig:   sigOf(defFiles, t),
				Marks: cx.Marks(refs[i].String()),
			})
		}
	}

	if o.json {
		env := envelope(args, info)
		env.Context = cx.Context()
		res := report.Seek{
			Pattern:     strings.Join(append([]string{o.pattern}, o.paths...), " "),
			Definitions: jsonDefs,
			Groups:      []report.SeekGroup{},
		}
		if res.Definitions == nil {
			res.Definitions = []report.Symbol{}
		}
		res.Counts.Files = len(allDefFiles)
		env.Result = res
		if len(missing) > 0 && resolved == 0 {
			env.Fail(report.CodeNoMatch, strings.Join(missing, "; "))
		}
		report.Write(out, env)
		if len(missing) > 0 {
			return 1
		}
		return 0
	}

	if resolved == 0 {
		for _, m := range missing {
			fmt.Fprintln(errw, "seek: "+m)
		}
		return 1
	}

	roDefs := render.Options{Budget: max(budget-1, 1), Color: color, Bodies: true, Path: shown, Mark: markFunc(cx)}
	layout := render.Plan(allDefFiles, roDefs)
	render.Marks(allDefFiles, layout, roDefs)
	fmt.Fprintf(out, "seek: %s (%s)\n", plural(len(rps), "ref"), plural(resolved, "definition"))
	render.Print(out, allDefFiles, layout, roDefs)
	if reduced, _ := layout.Reduced(allDefFiles, roDefs); reduced > 0 {
		fmt.Fprintln(out, shortened)
	}
	for _, m := range missing {
		fmt.Fprintln(out, "  missing: "+m)
	}
	if len(missing) > 0 {
		return 1
	}
	return 0
}

// impactSearch handles `seek --impact <ref> [more refs...]`.
func impactSearch(out *bufio.Writer, errw io.Writer, args []string, o options, info *repo.Info, paths []string, color bool, bg *background) int {
	targets := []string{o.pattern}
	for _, p := range o.paths {
		if strings.Contains(p, ":") {
			if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
				targets = append(targets, p)
			}
		}
	}
	reports, err := AnalyzeImpact(info, targets, paths)
	if err != nil {
		if o.json {
			return failJSON(out, args, info, bg.wait(), report.CodeFailed, err.Error(), nil, 2)
		}
		fmt.Fprintln(errw, "seek: "+err.Error())
		return 2
	}
	cx := bg.context()
	if len(reports) == 0 {
		msg := fmt.Sprintf("no definition matched %s", strings.Join(targets, ", "))
		if o.json {
			return failJSON(out, args, info, cx, report.CodeNoMatch, msg, nil, 1)
		}
		fmt.Fprintln(errw, "seek: "+msg)
		return 1
	}

	if o.json {
		env := envelope(args, info)
		env.Context = cx.Context()
		if len(reports) == 1 {
			env.Result = reports[0]
			env.Next = reports[0].Next
		} else {
			env.Result = struct {
				Impacts []ImpactReport `json:"impacts"`
			}{Impacts: reports}
			for _, r := range reports {
				for _, n := range r.Next {
					if len(env.Next) < report.MaxNext {
						env.Next = append(env.Next, n)
					}
				}
			}
		}
		report.Write(out, env)
		return 0
	}

	_ = color
	var allNext []report.Next
	seenNext := map[string]bool{}
	for idx, rep := range reports {
		if idx > 0 {
			fmt.Fprintln(out)
		}
		marks := work.Suffix(cx.Marks(rep.Ref))
		rng := fmt.Sprintf("L%d", rep.Line)
		if rep.End > rep.Line {
			rng = fmt.Sprintf("L%d-%d", rep.Line, rep.End)
		}
		fmt.Fprintf(out, "seek --impact: %s%s (%s, %s) — %s, %s, %s\n",
			rep.Ref, marks, rep.Kind, rng,
			plural(len(rep.Callers), "caller"),
			plural(len(rep.Impls), "impl"),
			plural(len(rep.Tests), "test mention"))
		if rep.Sig != "" {
			fmt.Fprintf(out, "  def: %s\n", rep.Sig)
		}
		if len(rep.Impls) > 0 {
			fmt.Fprintf(out, "  implementations (%d):\n", len(rep.Impls))
			for i, im := range rep.Impls {
				if i >= 12 {
					fmt.Fprintf(out, "    … +%d more implementations\n", len(rep.Impls)-i)
					break
				}
				fmt.Fprintf(out, "    %s  %s\n", im.Ref, im.Sig)
			}
		}
		if len(rep.Callers) > 0 {
			fmt.Fprintf(out, "  callers (%d):\n", len(rep.Callers))
			for i, c := range rep.Callers {
				if i >= 20 {
					fmt.Fprintf(out, "    … +%d more callers\n", len(rep.Callers)-i)
					break
				}
				tag := ""
				if c.Kind != "" {
					tag = " [" + c.Kind + "]"
				}
				fmt.Fprintf(out, "    %s (L%d)%s  %s\n", c.Ref, c.Line, tag, clipLine(c.Text, 80))
			}
		}
		if len(rep.Tests) > 0 {
			fmt.Fprintf(out, "  tests mentioning %s (%d):\n", rep.Word, len(rep.Tests))
			for i, tr := range rep.Tests {
				if i >= 15 {
					fmt.Fprintf(out, "    … +%d more tests\n", len(rep.Tests)-i)
					break
				}
				fmt.Fprintf(out, "    %s\n", tr)
			}
		}
		for _, n := range rep.Next {
			if !seenNext[n.Cmd] && len(allNext) < report.MaxNext {
				seenNext[n.Cmd] = true
				allNext = append(allNext, n)
			}
		}
	}
	for _, l := range report.NextLines(allNext) {
		fmt.Fprintln(out, l)
	}
	return 0
}

func clipLine(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-1] + "…"
}
