// Package outline finds the definitions in a source file (functions, types,
// classes, Markdown headings) with cheap per-language rules, and where each
// one ends. It is not a parser: it is enough to tell where things live and
// which definition a changed line belongs to, and fast enough to run on
// every file of a repository. A line inside a string or comment that spans
// lines (see Multiline) defines nothing.
//
// testdata/corpus has a file in every language outline supports, with
// docstrings, template and raw strings, heredocs and block comments, and
// testdata/corpus.golden lists every symbol Parse finds there. A change to
// the rules shows up as a diff of that file: review it, then rewrite it
// with `go test ./outline -update`.
package outline

import (
	"bytes"
	"io"
	"os"
	"regexp"
	"regexp/syntax"
	"strings"
	"sync"
)

// Symbol is one definition.
type Symbol struct {
	Line   int    // first line, 1-based
	End    int    // last line (inclusive); Line if the end isn't known
	Kind   string // "func", "type", "class", "h2", …
	Name   string
	Sig    string // the defining line, trimmed: name plus signature
	Parent int    // index of the enclosing symbol, or -1
}

type rule struct {
	re      *regexp.Regexp
	kind    string // "" means: take the kind from capture group 1
	qualify bool   // group 1 (if matched) qualifies the name: a Go method's receiver type
	need    []string
}

type ruleSpec struct {
	pattern string
	kind    string
	qualify bool
}

type ruleSet struct {
	specs []ruleSpec
	once  sync.Once
	rules []rule
}

func (rs *ruleSet) get() []rule {
	rs.once.Do(func() {
		rules := make([]rule, len(rs.specs))
		for i, sp := range rs.specs {
			rules[i] = rule{
				re:      regexp.MustCompile(sp.pattern),
				kind:    sp.kind,
				qualify: sp.qualify,
			}
		}
		rs.rules = prepare(rules)
	})
	return rs.rules
}

func rs(specs ...ruleSpec) *ruleSet { return &ruleSet{specs: specs} }
func r(kind, pattern string) ruleSpec {
	return ruleSpec{pattern: pattern, kind: kind}
}

// prepare works out the literals a rule's matches contain (one of them),
// so that lines without any skip the regex.
func prepare(rules []rule) []rule {
	for i := range rules {
		if sre, err := syntax.Parse(rules[i].re.String(), syntax.Perl); err == nil {
			rules[i].need = required(sre.Simplify())
		}
	}
	return rules
}

// required returns literals one of which every match of re contains, or
// nil if there is no such set.
func required(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			return nil
		}
		return []string{string(re.Rune)}
	case syntax.OpCapture, syntax.OpPlus:
		return required(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return required(re.Sub[0])
		}
	case syntax.OpConcat:
		var best []string
		for _, s := range re.Sub {
			if r := required(s); r != nil && (best == nil || shortest(r) > shortest(best)) {
				best = r
			}
		}
		return best
	case syntax.OpAlternate:
		var all []string
		for _, s := range re.Sub {
			r := required(s)
			if r == nil {
				return nil
			}
			all = append(all, r...)
		}
		return all
	}
	return nil
}

func shortest(lits []string) int {
	n := -1
	for _, l := range lits {
		if n < 0 || len(l) < n {
			n = len(l)
		}
	}
	return n
}

func (ru *rule) mayMatch(line string) bool {
	if ru.need == nil {
		return true
	}
	for _, l := range ru.need {
		if strings.Contains(line, l) {
			return true
		}
	}
	return false
}

// how a language marks where a definition ends
type style int

const (
	braces   style = iota // { … }
	indent                // the next line indented as much or less (Python, GDScript)
	keyword               // indentation, plus a closing "end" line (Ruby, Lua)
	headings              // the next heading of the same or a higher level
	rigDecl               // Rig top-level declarations (fn/kernel with clauses, soa, data, const)
)

type lang struct {
	rules *ruleSet
	style style
	// a block opens on the line its header ends on, as gofmt and Kotlin's
	// style have it, so a declaration that ends its line without one has
	// none (headerGoesOn has the exceptions)
	sameLine bool
	// a statement may end without a semicolon, so a value ends with its
	// line unless something says it goes on
	noSemi bool
	// a statement can go on in a line that is indented more, with no
	// operator at the break (not in Go, where a line ends its statement
	// unless it ends with an operator or an open bracket)
	deeper bool
	// ... but not where two values would meet at the break, which ends a
	// statement in JavaScript. Kotlin and Scala can't tell: a name can be
	// an operator there (a or b).
	asi bool
	// a /* in a comment opens another, which has its own */
	nests bool
	// Scala 3 braceless blocks (`object M:`, `class C:`, `trait T:`, `enum E:`)
	scala3 bool
	// C/C++ constructor brace initializer lists (`: a{1}`, `, b{2}`) precede the body `{`
	cppInit bool
}

var (
	goRules = rs(
		ruleSpec{pattern: `^func (?:\(\s*(?:\w+\s+)?\*?(\w+)(?:\[[^\]]*\])?\s*\) )?(\w+)`, kind: "func", qualify: true},
		r("", `^(type) (\w+)`),
	)
	rustRules = rs(
		r("", `^\s*(?:#\[[^\]]*\]\s*)*(?:pub(?:\([^)]*\))? )?(?:async )?(?:unsafe )?(?:const )?(fn|struct|enum|trait|mod|type|union|static|macro_rules!) (\w+)`),
		// also impls nested in mod tests or a function; tuple and array types
		// and { N } in the generics. The header ends in a name or a bracket:
		// impl X for Y; is a macro's, and impl Fn(u8), and impl Iterator<
		// start a parameter's type. Or it goes on in the next line, in the
		// generics of the type a trait is implemented for (for Foo<) or in
		// its own (impl <'a,).
		r("impl", `^\s*impl(?:<[^>]*>)? ((?:[\w:<>, '&()\[\];]|\{ [\w: +*-]+ \})*?[\w>)\]]|[\w:<>, '&()\[\];]* for [\w:<>, '&()\[\];]*[<,]|<[^>$]*) *(?: \{|$| where)`),
	)
	pyRules = rs(
		r("", `^\s*(?:async )?(def|class) ([\p{L}_][\p{L}\p{N}_]*)`), // also nested helpers and classes
	)
	jsRules = rs(
		// also nested declarations (helpers inside a factory function)
		r("function", `^\s*(?:export |return )?(?:default )?(?:async )?function(?:\s*\*\s*|\s+)(\w+)`),
		r("", `^(?:export )?(?:default )?(?:abstract )?(class|interface|enum|type) (\w+)`),
		r("const", `^\s*(?:export )?(?:const|let|var) (\w+)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:<[^<>]*>\s*)?(?:\([^)]*\)|\w+)\s*(?::[^=]+)?=>`),
		r("method", `^(?:  |    |\t)(?:public |private |protected |static |async |readonly |override |get |set )*\*?(\w+)\s*\([^)]*\)\s*(?::[^{]+)?\{\s*$`),
		// a function assigned to a property (worker.onmessage = (e) => {…}), and
		// an arrow function with a block body as an object property (set: (v) => {)
		r("function", `^\s*((?:[\w$]+\.)+[\w$]+)\s*=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*=>|[\w$]+\s*=>)`),
		r("method", `^\s+([\w$]+)\s*:\s*(?:async\s+)?(?:function\s*\([^)]*\)|\([^)]*\)\s*=>|[\w$]+\s*=>)\s*\{\s*$`),
	)
	cRules = rs(
		r("", `^(?:typedef )?(struct|enum|union|class|namespace) (\w+)`),
		r("define", `^#define (\w+)`),
		// definitions start in column 0: a return type, the name, a parameter
		// list, then either the end of the line or the opening brace
		r("func", `^(?:[A-Za-z_][\w:<>,]*[\s*&]+)+([A-Za-z_][\w:~]*)\s*\([^;{}]*\)\s*(?:const\s*)?(?:\{.*)?$`),
		r("func", `^(?:[A-Za-z_][\w:<>,]*[\s*&]+)+([A-Za-z_][\w:~]*)\s*\([^;{})]*,\s*$`),
		// C++ out-of-line constructor/destructor (`Foo::Foo(...) : a{1}` or `Foo::~Foo()`)
		r("func", `^([A-Za-z_]\w*::[~]?[A-Za-z_]\w*)\s*\([^;{}]*\)\s*(?::.*|\{.*)?$`),
	)
	javaRules = rs(
		r("enum", `^\s{0,4}(?:public |private |protected |internal )*enum class (\w+)`), // Kotlin's, before Java's enum Name
		r("", `^\s{0,4}(?:public |private |protected |internal |abstract |final |sealed |data |open |static |inner |value |annotation |fun |case )*(class|interface|trait|enum|record|object) (\w+)`),
		r("fun", `^\s{0,4}(?:public |private |protected |internal |override |suspend |inline |open |abstract |final |operator |infix |tailrec )*fun (?:<[^>]*> )?(?:\w+\.)?(?:`+"`"+`([^`+"`"+`]+)`+"`"+`|(\w+))`),
		r("method", `^    (?:public |private |protected |static |final |synchronized |abstract )+[\w<>\[\], ]+ (\w+)\s*\(`),
	)
	gdRules = rs(
		r("", `^(func|class_name|signal|class|enum) (\w+)`),
	)
	shRules = rs(
		r("function", `^(?:function )?([\w-]+)\s*\(\)\s*\{?`),
		r("function", `^function ([\w-]+)`),
	)
	luaRules = rs(r("function", `^(?:local )?function ([\w.:]+)`))
	rbRules  = rs(r("", `^\s{0,2}(def|class|module) ([\w.?!:]+)`))
	mdRules  = rs(r("", `^(#{1,3}) (.+)`))
	rigRules = rs(
		r("kernel", `^kernel fn ([A-Za-z_]\w*)`),
		r("fn", `^fn ([A-Za-z_]\w*)`),
		r("", `^(soa|data|const) ([A-Za-z_]\w*)`),
	)
)

var (
	goLang    = lang{rules: goRules, sameLine: true, noSemi: true}
	rustLang  = lang{rules: rustRules}
	pyLang    = lang{rules: pyRules, style: indent}
	jsLang    = lang{rules: jsRules, noSemi: true, deeper: true, asi: true}
	cLang     = lang{rules: cRules, cppInit: true}
	javaLang  = lang{rules: javaRules}
	ktLang    = lang{rules: javaRules, sameLine: true, noSemi: true, deeper: true, nests: true}
	scalaLang = lang{rules: javaRules, sameLine: true, noSemi: true, deeper: true, nests: true, scala3: true}
	gdLang    = lang{rules: gdRules, style: indent}
	shLang    = lang{rules: shRules}
	luaLang   = lang{rules: luaRules, style: keyword}
	rbLang    = lang{rules: rbRules, style: keyword}
	mdLang    = lang{rules: mdRules, style: headings}
	rigLang   = lang{rules: rigRules, style: rigDecl}
)

var langByExt = map[string]*lang{
	"go": &goLang, "rs": &rustLang, "py": &pyLang, "pyi": &pyLang,
	"js": &jsLang, "mjs": &jsLang, "cjs": &jsLang, "ts": &jsLang, "tsx": &jsLang, "jsx": &jsLang, "mts": &jsLang,
	"svelte": &jsLang, "vue": &jsLang,
	"c": &cLang, "h": &cLang, "cc": &cLang, "cpp": &cLang, "cxx": &cLang, "hpp": &cLang, "hh": &cLang,
	"java": &javaLang, "kt": &ktLang, "kts": &ktLang, "cs": &javaLang, "scala": &scalaLang,
	"gd": &gdLang, "sh": &shLang, "bash": &shLang, "zsh": &shLang,
	"lua": &luaLang, "rb": &rbLang, "md": &mdLang, "markdown": &mdLang,
	"rig": &rigLang,
}

func langOf(name string) *lang { return langByExt[ext(name)] }

// Supported reports whether the file type has outline rules.
func Supported(name string) bool { return langOf(name) != nil }

// MaxSize is the largest file Parse looks at.
const MaxSize = 4 << 20

// Read reads a file for Parse: a regular file of at most MaxSize bytes. A
// symlink, device, pipe or bigger file gives ok false and isn't read, so a
// working-tree path that is now a symlink to /dev/zero or to a file outside
// the repository can't hang a tool or leak into its output. (git stores a
// symlink as its target's path, so its outline would be the wrong file's
// anyway.)
func Read(path string) (data []byte, ok bool) {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > MaxSize {
		return nil, false
	}
	f, err := openFile(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	// the path may have been swapped since Lstat: what was opened must be
	// a regular file too, and reading stops at the limit
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	data, err = io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil || len(data) > MaxSize {
		return nil, false
	}
	return data, true
}

// Parse returns the symbols of a file's contents (at most limit), with
// their ends and parents. name only selects the language. A definition
// whose line starts inside a multi-line string or comment (a docstring, a
// template string, a block comment: exactly the lines Multiline labels)
// isn't one, so every tool sees the same symbols and ordinals.
func Parse(name string, data []byte, limit int) []Symbol {
	return parse(name, data, limit, false)
}

// parse is Parse; with keepText it also looks for definitions on the lines
// Multiline labels (for a test that they are the ones Parse drops).
func parse(name string, data []byte, limit int, keepText bool) []Symbol {
	lg := langOf(name)
	if lg == nil || len(data) > MaxSize || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return nil
	}
	lines := splitLines(data)
	md := lg.style == headings
	// Strings and comments that span lines define nothing: a definition's
	// line must start in code. text marks the lines that don't, for the
	// ends of indented blocks.
	sy := syntaxByExt[ext(name)]
	if sy == nil {
		sy = noText
	}
	src := newSource(sy, lines, len(data))
	var lx *lexer
	if !md {
		lx = newLexer(src)
	}
	strip := sy.line != "" && sy.line != "#" // a rule may match a line with a # comment, as before
	needText := lx != nil && (lg.style == indent || lg.style == keyword)
	var text []bool
	var out []Symbol
	rules := lg.rules.get()
	inFence := false
	for i, line := range lines {
		full := len(out) >= limit
		if full && !needText {
			break
		}
		if md && strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
		}
		if inFence {
			continue
		}
		inText := false
		if lx != nil {
			inText = lx.in != code // the code in a template's ${…} is code
			label := lx.line(i)
			if inText {
				if text == nil {
					text = make([]bool, len(lines))
				}
				text[i] = true
			}
			if label != "" && !keepText {
				continue // no definition starts here: Multiline labels the line
			}
		}
		if full {
			continue // past the limit only the text lines are still needed, for indentEnd
		}
		if strip || inText { // a name after a comment that closes on the line: */ function f() { in a bundle
			line = stripComments(line, lx.segs)
			if strings.TrimSpace(line) == "" {
				continue
			}
		}
		for _, ru := range rules {
			if !ru.mayMatch(line) {
				continue
			}
			m := ru.re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			kind, name := ru.kind, ""
			for gi := len(m) - 1; gi >= 1; gi-- {
				if m[gi] != "" {
					name = m[gi]
					break
				}
			}
			if kind == "" && len(m) >= 3 {
				kind = m[1]
			}
			if ru.qualify && m[1] != "" {
				name = m[1] + "." + name
			}
			if md {
				kind = "h" + string(rune('0'+len(m[1])))
			}
			if lg == &jsLang && kind == "method" && !validJSMethodLine(line) {
				continue
			}
			if isNoise(name) {
				break
			}
			sig := strings.TrimSpace(line)
			if i := strings.IndexByte(sig, '{'); i > 0 && !md {
				sig = strings.TrimSpace(sig[:i]) // signature only, not a one-line body
			}
			out = append(out, Symbol{Line: i + 1, End: i + 1, Kind: kind, Name: strings.TrimSpace(name), Sig: clip(sig), Parent: -1})
			break
		}
		if lg == &jsLang && (len(out) == 0 || out[len(out)-1].Line != i+1) {
			if name := matchTSGenericArrow(line); name != "" && !isNoise(name) {
				sig := strings.TrimSpace(line)
				if idx := strings.IndexByte(sig, '{'); idx > 0 {
					sig = strings.TrimSpace(sig[:idx])
				}
				out = append(out, Symbol{Line: i + 1, End: i + 1, Kind: "const", Name: name, Sig: clip(sig), Parent: -1})
			}
		}
	}
	findEnds(lg, src, text, out)
	findParents(out)
	return out
}

// clip shortens a signature to at most 110 characters.
func clip(sig string) string {
	if r := []rune(sig); len(r) > 110 {
		return string(r[:109]) + "…"
	}
	return sig
}

// sigBefore is line n up to byte body, where the definition's block opens,
// made a signature as parse makes one: without comments, trimmed, clipped.
// It is for a line with a { before the block's (func f() interface{} {),
// where parse stopped at the first.
func sigBefore(src *source, n, body int) string {
	lx := newLexer(src)
	lx.scan(n)
	var b strings.Builder
	for _, sg := range lx.segs {
		if sg.kind != comment && sg.from < body {
			b.WriteString(src.lines[n][sg.from:min(sg.to, body)])
		}
	}
	return clip(strings.TrimSpace(b.String()))
}

// stripComments returns the line without its comments, keeping strings
// as they are ("/*" in a string isn't a comment).
func stripComments(line string, segs []seg) string {
	n := 0
	for _, sg := range segs {
		if sg.kind == comment {
			n++
		}
	}
	switch {
	case n == 0:
		return line
	case n == 1 && segs[len(segs)-1].kind == comment:
		return line[:segs[len(segs)-1].from]
	}
	var b strings.Builder
	for _, sg := range segs {
		if sg.kind != comment {
			b.WriteString(line[sg.from:sg.to])
		}
	}
	return b.String()
}

// splitLines splits data into lines without their "\n" or "\r\n".
func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	text := string(data)
	lines := make([]string, 0, strings.Count(text, "\n")+1)
	for len(text) > 0 {
		line := text
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			line, text = text[:i], text[i+1:]
		} else {
			text = ""
		}
		lines = append(lines, strings.TrimSuffix(line, "\r"))
	}
	return lines
}

func findEnds(lg *lang, src *source, text []bool, syms []Symbol) {
	lines := src.lines
	for k := range syms {
		s := &syms[k]
		switch lg.style {
		case braces:
			// Scala 3 indentation-based blocks (`object M:`, `class C:`, `trait T:`, `enum E:`).
			if lg.scala3 && strings.HasSuffix(strings.TrimSpace(lines[s.Line-1]), ":") {
				s.End = indentEnd(lines, text, s.Line-1, false)
				break
			}
			// stop looking for the opening brace at the next definition
			limit := len(lines)
			if k+1 < len(syms) {
				limit = syms[k+1].Line - 1
			}
			var body int
			s.End, body = braceEnd(src, s.Line-1, limit, s.Kind, lg, syms[k+1:])
			if body > 0 && s.End > s.Line && strings.IndexByte(lines[s.Line-1][:body], '{') >= 0 {
				s.Sig = sigBefore(src, s.Line-1, body) // the block that goes on is the body, not the first on the line
			}
		case indent, keyword:
			s.End = indentEnd(lines, text, s.Line-1, lg.style == keyword)
		case headings:
			s.End = len(lines)
			for j := k + 1; j < len(syms); j++ {
				if syms[j].Kind <= s.Kind { // "h1" < "h2": same or higher level
					s.End = syms[j].Line - 1
					break
				}
			}
		case rigDecl:
			limit := len(lines)
			if k+1 < len(syms) {
				limit = syms[k+1].Line - 1
			}
			s.End = rigEnd(src, s.Line-1, limit, s.Kind)
		}
		if s.End < s.Line {
			s.End = s.Line
		}
	}
}

// rigEnd returns the 1-based closing line of a Rig top-level declaration.
// const is single-line; data closes on its matching ]; soa closes on its
// matching }; fn and kernel may carry require/ensure { … } clauses before
// the body { … }, so they close on the body's matching } (not a clause's)
// and stop before any later top-level declaration even when Parse's limit
// left it out of syms.
func rigEnd(src *source, start, limit int, kind string) int {
	if kind == "const" {
		return start + 1
	}
	openCh, closeCh := byte('{'), byte('}')
	if kind == "data" {
		openCh, closeCh = '[', ']'
	}
	isFn := kind == "fn" || kind == "kernel"
	lx := newLexer(src)
	depth, opened, lastClose := 0, false, 0
	seenParams, inClause, blockIsClause := false, false, false
	for j := start; j < limit; j++ {
		if j > start && depth == 0 && isRigTopLevel(src.lines[j]) {
			break
		}
		if src.endBudget -= len(src.lines[j]) + 1; src.endBudget < 0 {
			break
		}
		lx.scan(j)
		line := src.lines[j]
		for _, sg := range lx.segs {
			if sg.kind != code {
				continue
			}
			wordStart := -1
			for k := sg.from; k <= sg.to; k++ {
				if k < sg.to && isIdent(line[k]) {
					if wordStart < 0 {
						wordStart = k
					}
					continue
				}
				if wordStart >= 0 && isFn && depth == 0 && seenParams {
					if wordStart == 0 || (line[wordStart-1] != '%' && line[wordStart-1] != '$' && line[wordStart-1] != '.') {
						switch line[wordStart:k] {
						case "require", "ensure", "perf_budget":
							inClause = true
						}
					}
				}
				wordStart = -1
				if k == sg.to {
					break
				}
				switch line[k] {
				case ')':
					if isFn && depth == 0 {
						seenParams = true
					}
				case openCh:
					if depth == 0 {
						blockIsClause = inClause
						inClause = false
					}
					depth++
					opened = true
				case closeCh:
					if depth > 0 {
						depth--
						if depth == 0 {
							lastClose = j + 1
							if !isFn || !blockIsClause {
								return lastClose
							}
						}
					}
				}
			}
		}
	}
	if depth > 0 {
		return limit
	}
	if lastClose > 0 {
		return lastClose
	}
	if opened {
		return limit
	}
	return start + 1
}

// isRigTopLevel reports whether a line starts a Rig top-level item at column 0.
func isRigTopLevel(line string) bool {
	return strings.HasPrefix(line, "fn ") ||
		strings.HasPrefix(line, "kernel fn ") ||
		strings.HasPrefix(line, "soa ") ||
		strings.HasPrefix(line, "data ") ||
		strings.HasPrefix(line, "const ") ||
		strings.HasPrefix(line, "import ")
}

// braceEnd returns the 1-based line of the brace that closes the block
// opened on or after line start (0-based). A declaration without a block
// (`type ID int`, `fn f();`) ends on its own line, and one whose value is
// an expression (fun f() = x, const f = () => `…`) where that expression
// ends. With lg.sameLine, the block opens on the line its header ends on.
// later are the definitions after this one: its block opens before the
// next of them, unless that one is inside its brackets. body is where the
// block's { is on the definition's own line, or -1 when it isn't there.
func braceEnd(src *source, start, limit int, kind string, lg *lang, later []Symbol) (end, body int) {
	lines := src.lines
	body = -1
	if kind == "define" { // #define with continuation lines
		j := start
		for j+1 < len(lines) && strings.HasSuffix(strings.TrimRight(lines[j], " \t"), "\\") {
			j++
		}
		return j + 1, body
	}
	lx := newLexer(src) // the definition's line starts in code
	base := indentOf(lines[start])
	// a Kotlin class's constructor can follow on a line of its own
	ctor := lg.sameLine && (kind == "class" || kind == "enum" || kind == "interface" || kind == "object")
	depth, opened, parens := 0, false, 0
	var last, prev byte      // the last code byte that isn't blank, and the one right before it (or ' ')
	inStmt, angle := true, 0 // still in the definition's statement; inside <generics>
	// A value without a { block that has a string in it (const f = () =>
	// `…`, type T = "a" | "b", fun f() = """…"""): the definition ends
	// where that expression does, at a ; or at a line that the next doesn't
	// continue, with its brackets closed.
	value, strBody, nest, brackets := false, false, 0, 0
	inner := 0               // the { open in a type's brackets, which aren't blocks
	wrap := 0                // the ( open around the value, which aren't parameters: = ((a) => {
	funcBody := false        // the block that is open follows a parameter list: f() {
	closed := 0              // the line a block closed on that the definition went on after, or 0
	header := start          // the last line that started in the header's brackets
	tag := false             // the value starts with a <: a JSX element (or XML in Scala), whose lines aren't statements
	atValue := func() bool { // right after = or =>
		return last == '=' && !strings.ContainsRune("=!<>", rune(prev)) || last == '>' && prev == '='
	}
	giveUp := func() (int, int) { // no block, or no end, was found
		if closed > 0 {
			return closed, body
		}
		if header > start {
			return header + 1, body
		}
		return start + 1, body
	}
	for j := start; j < len(lines); j++ {
		// The block opens before the next definition, and within 30 lines
		// of the definition's line or of the last block of its header.
		// What's inside the definition's brackets is neither: the functions
		// in a call (= Effect.gen(function* () {), a long table (= &[).
		if !opened && j > start && (j >= limit || j-max(start, closed-1) > 31) {
			switch {
			case strBody && nest > 0: // definitions in the value's brackets ({ f: function() {…} })
			case strBody:
				if j >= limit {
					return j, body // the line before the next definition
				}
			case (parens > 0 || brackets > 0) && inside(lines[j], base):
			default:
				return giveUp()
			}
		}
		if src.endBudget -= len(lines[j]) + 1; src.endBudget < 0 {
			break // as if the file ended here
		}
		if !opened && (parens > 0 || brackets > 0 || wrap > 0 || angle > 0) {
			header = j
		}
		lx.scan(j)
		line := lines[j]
		gap := true                          // a blank (or a new line) since last
		lineEnd, endPrev := byte(0), byte(0) // how the line ends: its last code byte ('"' for a string), the one before
		for si, sg := range lx.segs {
			if sg.kind == str {
				lineEnd, endPrev = '"', 0
				top := !opened && parens == 0 && angle == 0 && inStmt
				value = value || top && atValue()
				if top && value && !strBody {
					strBody, nest = true, brackets+inner
				}
			}
			if sg.kind != code {
				continue // strings and comments; the code in a template's ${…} counts
			}
			for k := sg.from; k < sg.to; k++ {
				c := line[k]
				if opened { // in a block, or after one, only braces count
					switch c {
					case '{':
						if depth == 0 && j == start {
							body = k
						}
						depth++
					case '}':
						if depth--; depth != 0 {
							break
						}
						switch {
						case funcBody && nextByte(line, lx.segs, si, k+1) != '(':
							// a function's body is the last of it, unless
							// it's called right there: function (x) {…}(function () {
							return j + 1, body
						case blockFollows(line, lx.segs, si, k+1, value):
							// it wasn't the body: func f() interface{} {
						case goesOnAfterBlock(lines, j, base, restCode(line, lx.segs, si, k+1), lg, lx.in == comment, angle > 0 || tag, tag):
							// nor here: it was in a type or in an expression
							// that goes on (<T extends { id: string }>(, a
							// union's | { … }, a chain's .map { … }), and
							// what follows is read as before a block
							opened, closed = false, j+1
							for limit < len(lines) && limit <= j && len(later) > 0 {
								limit, later = later[0].Line-1, later[1:]
							}
							if limit <= j {
								limit = len(lines)
							}
						default:
							return j + 1, body
						}
					}
					continue
				}
				blank := c == ' ' || c == '\t'
				if !blank {
					lineEnd, endPrev = c, lineEnd
				}
				if strBody && c == '{' && nest <= 0 && (last == '>' && prev == '=' || !strings.ContainsRune("?:,([=|&!+-*/%^~<>", rune(last))) {
					strBody, brackets, inner = false, 0, 0 // a block after all: the string was in a type (f = (a): T["k"] => {)
				}
				if !blank && c != '=' && c != '>' && !opened && parens == 0 && angle == 0 && inStmt && atValue() {
					value = true
					tag = tag || c == '<'
				}
				// a ( around an arrow function's object (=> ({ a: 1 })) or around
				// the whole function (= ((a) => {): what's in it is the value
				wraps := c == '(' && !opened && parens == 0 && !strBody && wrapsValue(line[k+1:], last, prev)
				was := last // the code byte before this one
				switch {
				case blank:
					gap = true
				case gap:
					prev, last, gap = ' ', c, false
				default:
					prev, last = last, c
				}
				if strBody {
					switch c {
					case '(', '[', '{':
						nest++
					case ')', ']', '}':
						nest--
					case ';':
						if nest <= 0 {
							return j + 1, body
						}
					}
					continue
				}
				if !opened && parens > 0 && c != '(' && c != ')' {
					continue // braces in the parameters ({ a, b } = opts, struct{ x int }) aren't the body
				}
				if !opened && parens == 0 {
					switch {
					case c == '<':
						angle++
					case c == '>' && prev != '=' && prev != '-': // not => or ->
						angle--
					case c == '[':
						brackets++
					case c == ']':
						brackets--
					case brackets > 0 && (c == '{' || c == '}' || c == ';'):
						// in a type's brackets, not the body or the end:
						// fn f() -> [u8; 4] {, func f[T interface{ M() }]() {
						switch c {
						case '{':
							inner++
						case '}':
							inner--
						}
						continue
					}
				}
				switch c {
				case '(':
					if wraps {
						wrap++
					} else {
						parens++
					}
				case ')':
					if parens == 0 && wrap > 0 {
						wrap--
					} else {
						parens--
					}
				case '{':
					if depth == 0 && j == start {
						body = k
					}
					depth++
					opened, funcBody = true, was == ')' && !value
				case '}':
					// the block the definition is in closes: it had none
					// of its own (a declaration in a macro's braces)
					return max(header+1, closed), body
				case ';':
					if depth == 0 {
						return j + 1, body
					}
				}
			}
		}
		if opened || lineEnd == 0 {
			continue // how the line ends matters only before the block, and a line without code doesn't end
		}
		tail := codeEnd(line, lx.segs)
		goesOn := strings.IndexByte(continuesAfter, lineEnd) >= 0 && (lineEnd != '>' || endPrev == '=') && // a > ends a type, => goes on
			!((lineEnd == '+' || lineEnd == '-') && endPrev == lineEnd) && // and so does i++
			// where a line can end a statement, value! and find()!! do, and
			// Entity? in Kotlin; in JavaScript a ? is half a ?:
			!(lg.noSemi && (lineEnd == '!' || lineEnd == '?' && !lg.asi)) ||
			// if (x) / a / else / b: the line below a condition or an else is its branch
			tail == "else" || lineEnd == ')' && lg.deeper && isCondition(restCode(line, lx.segs, 0, 0))
		ends := !lx.inText() && !goesOn && !nextContinues(lines, j, base, lg, lx.in == comment, tail, angle > 0 || tag)
		if strBody {
			if ends && nest <= 0 && lineEnd != 0 { // a line of only a comment doesn't end it
				return j + 1, body
			}
			continue
		}
		if ends && !opened && parens <= 0 && brackets <= 0 && wrap <= 0 && lineEnd != 0 && (value && lg.noSemi || lg.sameLine) && !headerGoesOn(lines, j, ctor, lg) {
			// the expression ended without a block (fun f() = x), or the
			// header did (type ID int): a block further down isn't its
			return j + 1, body
		}
		if ends && !opened && parens <= 0 && angle <= 0 {
			inStmt = false // the statement ended without a value: a later = isn't its
		}
	}
	if opened || strBody {
		return len(lines), body
	}
	return giveUp()
}

// blockFollows reports whether the rest of a line, after a {…} that closed
// at byte k-1 of its part si, opens another block of the same definition.
// Then the one that closed wasn't the body: it was in a type
// (func f() interface{} {, (): { ok: boolean } => {, -> Vec<{ N }> {) or
// in an expression (= try { … } catch (e: E) {). The block isn't the
// definition's when a statement ends before it (;), when two names follow
// each other outside brackets, as a keyword and a name do where another
// definition starts (} function next() {; the words in goesOnWith aside),
// or at an = once the definition has its value: the next declarator
// (}, g = () => {).
func blockFollows(line string, segs []seg, si, k int, value bool) bool {
	word := -1     // where the name the scan is in started, or -1
	named := false // a name ended, and only blanks since
	nest := 0      // the ( and [ open since the block closed: (x T) are parameters
	var before byte
	for ; si < len(segs); si, k = si+1, -1 {
		sg := segs[si]
		if sg.kind == comment {
			continue
		}
		if sg.kind != code {
			word, named, before = -1, false, '"'
			continue
		}
		for i := max(k, sg.from); i < sg.to; i++ {
			c := line[i]
			switch {
			case c == '{':
				return true
			case c == ';':
				if nest <= 0 {
					return false
				}
			case c == ' ' || c == '\t':
				if word >= 0 {
					named = nest <= 0 && !goesOnWith[line[word:i]]
				}
				word = -1
			case isIdent(c) || c >= 0x80:
				if named {
					return false
				}
				if word < 0 {
					word = i
				}
			default:
				switch c {
				case '(', '[':
					nest++
				case ')', ']':
					nest--
				case '=':
					lone := !strings.ContainsRune("=!<>", rune(before)) && (i+1 >= sg.to || line[i+1] != '=' && line[i+1] != '>')
					if lone && value && nest <= 0 {
						return false
					}
				}
				word, named = -1, false
			}
			before = c
		}
		word = -1 // a name doesn't go on in the next part
	}
	return false
}

// wrapsValue reports whether a ( that follows last and prev (see braceEnd)
// and comes before rest is around a value, so that a { in it can be the
// body: around the object an arrow function returns (=> ({ a: 1 }), but
// not the parameters of a second one, => ({ a }) => a), or around a whole
// arrow function (= ((a) => {, set: ((v) => {).
func wrapsValue(rest string, last, prev byte) bool {
	rest = strings.TrimLeft(rest, " \t")
	switch {
	case rest == "":
		return false
	case last == '>' && prev == '=':
		if rest[0] != '{' {
			return false
		}
		depth := 1 // the ( itself
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				if depth--; depth == 0 {
					return !strings.Contains(rest[i:], "=>")
				}
			}
		}
		return true
	case last == ':' || last == '=' && !strings.ContainsRune("=!<>", rune(prev)):
		return rest[0] == '('
	}
	return false
}

// headerGoesOn reports whether the next line of code goes on with the
// definition although line j ended like a statement: with its block, on a
// line of its own ({), its value (= x), or more of its header (where T : X,
// and with ctor a class's private constructor(…)), also after its
// annotations (@Inject, on that line or on lines of their own).
func headerGoesOn(lines []string, j int, ctor bool, lg *lang) bool {
	k, t := nextCode(lines, j, false, lg.nests)
	annotated := false
	for n := 0; k >= 0 && t[0] == '@' && n < 10; n++ { // a few annotations, not a file of them
		if t, annotated = afterAnnotation(t), true; t == "" {
			k, t = nextCode(lines, k, false, lg.nests)
		}
	}
	if k < 0 {
		return false
	}
	if ctor {
		for _, m := range []string{"public ", "private ", "protected ", "internal "} {
			t = strings.TrimPrefix(t, m)
		}
		if isWord(t, "constructor") {
			return true
		}
	}
	// an annotation is the next declaration's, unless a constructor follows it
	return !annotated && (t[0] == '{' || t[0] == '=' && !strings.HasPrefix(t, "==") || isWord(t, "where"))
}

// afterAnnotation is what follows the annotation t starts with: @Inject,
// @field:Json(name = "id").
func afterAnnotation(t string) string {
	i := 1
	for i < len(t) && (isIdent(t[i]) || t[i] == '.' || t[i] == ':' || t[i] >= 0x80) {
		i++
	}
	if i < len(t) && t[i] == '(' {
		for depth := 0; i < len(t); i++ {
			if t[i] == '(' {
				depth++
			} else if t[i] == ')' {
				if depth--; depth == 0 {
					i++
					break
				}
			}
		}
	}
	return strings.TrimLeft(t[i:], " \t")
}

// isWord reports whether t starts with the word w.
func isWord(t, w string) bool {
	return strings.HasPrefix(t, w) && (len(t) == len(w) || !isIdent(t[len(w)]))
}

// goesOnWith are the words that continue a definition after a block, with
// a name right after them: } else if (x) {, <T extends { id: string }>
// extends Base {, }): readonly T[] {, impl Tr<{ N }> for X {.
var goesOnWith = map[string]bool{
	"else": true, "if": true, "extends": true, "implements": true, "throws": true, "where": true,
	"readonly": true, "keyof": true, "typeof": true, "asserts": true, "infer": true, "for": true,
}

// An expression goes on after a line that ends with one of these, or
// when the next line starts with one of continuesBefore.
const (
	continuesAfter  = "+-*/%&|^?:.,([{=<>!~"
	continuesBefore = "+-%&|^?:.,>"
)

// nextCode is the next line after j that has code on it, within ten
// lines: its index and its text without the blanks around it, or -1.
// Comments aren't code; inComment says that line j ends in one, and nests
// that a comment in a comment has an end of its own (Kotlin's KDoc about
// /* block */ comments goes on after that).
func nextCode(lines []string, j int, inComment, nests bool) (int, string) {
	depth := 0 // the comments that are open
	if inComment {
		depth = 1
	}
	for k := j + 1; k < len(lines) && k <= j+10; k++ {
		t := strings.TrimSpace(lines[k])
		switch {
		case depth > 0:
			depth = commentDepth(t, depth, nests)
		case t == "" || strings.HasPrefix(t, "//"):
		case strings.HasPrefix(t, "/*"):
			depth = commentDepth(t[2:], 1, nests)
		default:
			return k, t
		}
	}
	return -1, ""
}

// commentDepth is how many comments are open after t, with depth of them
// open before it. What follows the last one's end on the line isn't looked
// at.
func commentDepth(t string, depth int, nests bool) int {
	for i := 0; i+1 < len(t); i++ {
		switch {
		case t[i] == '*' && t[i+1] == '/':
			if depth--; depth == 0 {
				return 0
			}
			i++
		case nests && t[i] == '/' && t[i+1] == '*':
			depth++
			i++
		}
	}
	return depth
}

// continues reports whether a line that starts with t goes on with the
// expression before it, with an operator: ...rest is the next element,
// not a member, and ++i is a statement.
func continues(t string) bool {
	return strings.IndexByte(continuesBefore, t[0]) >= 0 && !strings.HasPrefix(t, "...") && !strings.HasPrefix(t, "++") && !strings.HasPrefix(t, "--")
}

// carriesOn reports whether line k, whose text without the blanks around
// it is t, goes on with the statement of a definition indented by base by
// how it starts: with an operator, wherever it is (tabs and blanks mix),
// or with an else that isn't further out than the definition (that one
// belongs to an if around it). In JavaScript else can be a member's name:
// else() {, else = () => {. In a JSX element (tag) its end carries on too:
// />, </Row>.
func carriesOn(lines []string, k int, t string, base int, lg *lang, tag bool) bool {
	if !isWord(t, "else") {
		return continues(t) || tag && (strings.HasPrefix(t, "/>") || strings.HasPrefix(t, "</"))
	}
	rest := strings.TrimLeft(t[len("else"):], " \t")
	return indentOf(lines[k]) >= base && !(lg.asi && rest != "" && strings.IndexByte("(=:?<;,", rest[0]) >= 0)
}

// goesOnIn reports whether the statement of a definition indented by base
// goes on in line k after code that ends with tail (see codeEnd): by how
// the line starts (carriesOn) or by its indentation (isDeeper).
func goesOnIn(lines []string, k int, t string, base int, lg *lang, tail string, generics bool) bool {
	return carriesOn(lines, k, t, base, lg, generics) || !isWord(t, "else") && isDeeper(lines, k, t, base, lg, tail, generics)
}

// isDeeper reports whether line k goes on with the statement of a
// definition indented by base because it is indented more, as the lines
// of a statement are and the next statement isn't (where lg.deeper says
// so). It doesn't when it starts a statement (a keyword does that also
// where its indentation is off), or when two values would meet at the
// break (lg.asi). In generics and in a JSX element (generics) there are
// no statements: const T, the attributes of <Row.
func isDeeper(lines []string, k int, t string, base int, lg *lang, tail string, generics bool) bool {
	if !lg.deeper || indentOf(lines[k]) <= base {
		return false
	}
	return generics || !startsStatement(t) && !(lg.asi && isValue(tail, true) && isValue(t, false))
}

// nextContinues reports whether the next line of code goes on with the
// statement of a definition indented by base (see goesOnIn).
func nextContinues(lines []string, j, base int, lg *lang, inComment bool, tail string, generics bool) bool {
	k, t := nextCode(lines, j, inComment, lg.nests)
	return k >= 0 && goesOnIn(lines, k, t, base, lg, tail, generics)
}

// isCondition reports whether a line's code is the head of a statement
// whose body is the next line: if (x), } else if (x), for (…), while (…)
// with nothing after the ).
func isCondition(code string) bool {
	t := strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(code), "}"), " \t")
	if isWord(t, "else") {
		t = strings.TrimLeft(t[len("else"):], " \t")
	}
	for _, w := range []string{"if", "for", "while"} {
		if isWord(t, w) {
			t = strings.TrimLeft(t[len(w):], " \t")
			if t == "" || t[0] != '(' {
				return false
			}
			for i, depth := 0, 0; i < len(t); i++ {
				switch t[i] {
				case '(':
					depth++
				case ')':
					if depth--; depth == 0 {
						return strings.TrimSpace(t[i+1:]) == ""
					}
				}
			}
		}
	}
	return false
}

// statementWords start a statement or a declaration, never the next line
// of an expression.
var statementWords = map[string]bool{
	"export": true, "import": true, "package": true, "interface": true, "class": true, "object": true, "enum": true,
	"const": true, "let": true, "var": true, "val": true, "fun": true, "function": true, "def": true, "type": true,
	"typealias": true, "declare": true, "namespace": true, "abstract": true, "private": true, "public": true,
	"protected": true, "internal": true, "override": true, "open": true, "sealed": true, "data": true, "companion": true,
	"static": true, "final": true, "lazy": true, "implicit": true, "trait": true, "case": true, "return": true,
	"throw": true, "if": true, "for": true, "while": true, "do": true, "switch": true, "try": true,
}

// modifierWords start a declaration when a name follows: readonly zone,
// suspend fun, get size(). They are names themselves otherwise (get(x)).
var modifierWords = map[string]bool{
	"readonly": true, "async": true, "get": true, "set": true, "accessor": true, "suspend": true, "lateinit": true,
	"inline": true, "operator": true, "infix": true, "tailrec": true, "inner": true, "external": true, "expect": true,
	"actual": true, "annotation": true, "given": true,
}

// startsStatement reports whether a line that starts with t starts a
// statement or a declaration: with one of statementWords and something
// after it that isn't an operator (type is a name in type === "a"), or
// with an annotation.
func startsStatement(t string) bool {
	if t[0] == '@' {
		return true
	}
	i := 0
	for i < len(t) && isIdent(t[i]) {
		i++
	}
	rest := strings.TrimLeft(t[i:], " \t")
	if modifierWords[t[:i]] {
		return len(rest) < len(t[i:]) && (isIdent(rest[0]) || rest[0] >= 0x80)
	}
	if !statementWords[t[:i]] {
		return false
	}
	return rest == "" || isIdent(rest[0]) || rest[0] >= 0x80 || strings.IndexByte("({[<*\"'`@", rest[0]) >= 0 && t[:i] != "type"
}

// Operators spelled as words. Code that starts with one of joinWords goes
// on with the value before it, and code that ends with one of them or of
// wantWords isn't a value yet. (void isn't here: at the end of a line
// it's a type.)
var (
	joinWords = map[string]bool{
		"in": true, "of": true, "instanceof": true, "as": true, "satisfies": true, "is": true, "extends": true,
		"implements": true,
	}
	wantWords = map[string]bool{
		"typeof": true, "keyof": true, "infer": true, "readonly": true, "asserts": true, "new": true, "await": true,
		"yield": true, "delete": true, "return": true, "throw": true, "else": true, "case": true, "default": true,
		"abstract": true,
	}
)

// isValue reports whether code that ends with t (at its end), or that
// starts with t, is a value there: a name, a number, a string, or what a
// bracket closes (opens: only a {, since ( and [ and a template call or
// index the value before them), and at the start what !, ~, ++ and --
// are put before. Two values with nothing between them aren't one
// expression.
func isValue(t string, end bool) bool {
	if t == "" {
		return false
	}
	c := t[0]
	if end {
		c = t[len(t)-1]
	}
	switch {
	case isIdent(c) || c >= 0x80:
		i, j := 0, len(t)
		if end {
			for i = len(t); i > 0 && (isIdent(t[i-1]) || t[i-1] >= 0x80); i-- {
			}
		} else {
			for j = 0; j < len(t) && (isIdent(t[j]) || t[j] >= 0x80); j++ {
			}
		}
		return !joinWords[t[i:j]] && !(end && wantWords[t[i:j]])
	case c == '"' || c == '\'':
		return true
	case end:
		return c == ')' || c == ']' || c == '}' || c == '`'
	}
	return c == '{' || c == '#' || c == '~' || c == '!' && !strings.HasPrefix(t, "!=") ||
		strings.HasPrefix(t, "++") || strings.HasPrefix(t, "--")
}

// codeEnd is how the code of a line ends: its last word, or its last byte
// when that isn't part of one, " for a string, and "" when it has none.
func codeEnd(line string, segs []seg) string {
	for si := len(segs) - 1; si >= 0; si-- {
		sg := segs[si]
		switch sg.kind {
		case comment:
			continue
		case str:
			return `"`
		}
		t := strings.TrimRight(line[sg.from:sg.to], " \t")
		if t == "" {
			continue
		}
		i := len(t)
		for i > 0 && (isIdent(t[i-1]) || t[i-1] >= 0x80) {
			i--
		}
		if i == len(t) {
			i--
		}
		return t[i:]
	}
	return ""
}

// goesOnAfterBlock reports whether a definition indented by base goes on
// after a {…} that closed on line j, with rest after it on the line. It
// doesn't when a statement ends or another block opens in rest. It does
// when the header went on after the block (Foo<{ N }>, more than a comma)
// and the next line starts the body or more of it ({, where, for X). Where
// statements end without a semicolon (lg.noSemi), it also does on a next
// line that closes the generics the block was in (>), that is indented
// more (see isDeeper; in generics, whatever it starts with: const T) or
// that starts with an operator; after a comma, though, a line that isn't
// indented more is the next element. In a JSX element (tag) another block
// on the line is the next attribute's: <Row a={1} b={2} />.
func goesOnAfterBlock(lines []string, j, base int, rest string, lg *lang, inComment, generics, tag bool) bool {
	if strings.ContainsAny(rest, "{;") {
		return tag // what follows on the line is read as before a block, its ; too
	}
	k, t := nextCode(lines, j, inComment, lg.nests)
	if k < 0 {
		return false
	}
	if lg.noSemi {
		tail := strings.TrimRight(rest, " \t")
		if tail == "" {
			tail = "}"
		}
		if lg.deeper && (isCondition(rest) || strings.TrimSpace(rest) == "else") {
			return true // } else if (x) / a: the line below is the branch
		}
		after := strings.Contains(rest, ",") || t[0] == ','
		if t[0] == '>' || !isWord(t, "else") && isDeeper(lines, k, t, base, lg, tail, generics) || !after && carriesOn(lines, k, t, base, lg, generics) {
			return true
		}
	}
	if lg.cppInit && strings.TrimSpace(rest) == "" && (t[0] == ',' || t[0] == '{') {
		return true
	}
	return strings.Trim(rest, " \t,") != "" && (t[0] == '{' || isWord(t, "where") || isWord(t, "for"))
}

// validJSMethodLine rejects function calls ending with `{` such as
// `runPromise(Effect.gen(function*() {` that match the JS method rule shape:
// a real method declaration's opening `(` balances before `{` (or `: ReturnType {`).
func validJSMethodLine(line string) bool {
	// Object property methods (`name: (...) => {` or `name: function(...) {`) have a colon before `(`.
	trimmed := strings.TrimSpace(line)
	open := strings.IndexByte(trimmed, '(')
	if open < 0 {
		return true
	}
	if colon := strings.IndexByte(trimmed[:open], ':'); colon >= 0 {
		return true
	}
	brace := strings.LastIndexByte(trimmed, '{')
	if brace <= open {
		return false
	}
	depth := 0
	for i := open; i < brace; i++ {
		switch trimmed[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
			if depth == 0 {
				// After the parameter list closes, only optional return type annotation (`: ...`)
				// and whitespace may precede `{`.
				after := strings.TrimSpace(trimmed[i+1 : brace])
				return after == "" || strings.HasPrefix(after, ":")
			}
		}
	}
	return false
}

// matchTSGenericArrow parses TypeScript generic arrow functions with nested
// `<...>` type parameters such as:
//
//	export const card = <Message extends { id: string }>(m: Message) => ...
func matchTSGenericArrow(line string) string {
	if !strings.Contains(line, "=>") || !strings.Contains(line, "<") {
		return ""
	}
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "export ")
	var rest string
	for _, kw := range []string{"const ", "let ", "var "} {
		if after, ok := strings.CutPrefix(s, kw); ok {
			rest = after
			break
		}
	}
	if rest == "" {
		return ""
	}
	i := 0
	for i < len(rest) && isIdent(rest[i]) {
		i++
	}
	if i == 0 {
		return ""
	}
	name := rest[:i]
	after := strings.TrimSpace(rest[i:])
	eq := strings.IndexByte(after, '=')
	if eq < 0 || (eq+1 < len(after) && (after[eq+1] == '=' || after[eq+1] == '>')) {
		return ""
	}
	rhs := strings.TrimSpace(after[eq+1:])
	rhs = strings.TrimSpace(strings.TrimPrefix(rhs, "async "))
	if !strings.HasPrefix(rhs, "<") {
		return ""
	}
	// Balance `<...>` generics (ignoring `=>`).
	depth := 0
	end := -1
	for j := 0; j < len(rhs); j++ {
		switch rhs[j] {
		case '<':
			depth++
		case '>':
			if j > 0 && rhs[j-1] == '=' {
				continue
			}
			depth--
			if depth == 0 {
				end = j + 1
			}
		}
		if end > 0 {
			break
		}
	}
	if end < 0 {
		return ""
	}
	afterGen := strings.TrimSpace(rhs[end:])
	if !strings.HasPrefix(afterGen, "(") {
		return ""
	}
	if strings.Contains(afterGen, "=>") {
		return name
	}
	return ""
}

// restCode is the code in the rest of a line, from byte k of its part si.
func restCode(line string, segs []seg, si, k int) string {
	var b strings.Builder
	for ; si < len(segs); si, k = si+1, -1 {
		if sg := segs[si]; sg.kind == code {
			b.WriteString(line[max(k, sg.from):sg.to])
		}
	}
	return b.String()
}

// nextByte is the first byte of code in the rest of a line, from byte k of
// its part si, that isn't blank: '"' for a string, 0 when there is none.
func nextByte(line string, segs []seg, si, k int) byte {
	for ; si < len(segs); si, k = si+1, -1 {
		switch sg := segs[si]; sg.kind {
		case str:
			return '"'
		case code:
			for i := max(k, sg.from); i < sg.to; i++ {
				if line[i] != ' ' && line[i] != '\t' {
					return line[i]
				}
			}
		}
	}
	return 0
}

// inside reports whether a line can be within the brackets of a
// definition indented by base: it is indented more, closes a bracket, or
// has no code.
func inside(line string, base int) bool {
	t := strings.TrimSpace(line)
	return t == "" || indentOf(line) > base || strings.IndexByte(")]}>", t[0]) >= 0 ||
		strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*")
}

// indentEnd: the block ends before the next non-blank line that is
// indented as much as the definition or less (decorators and comments at
// that level belong to what follows). With endKeyword, a closing "end"
// line at the definition's level is part of it. A line inside a string or
// comment that spans lines (text) belongs to the block it is in, however
// it is indented.
func indentEnd(lines []string, text []bool, start int, endKeyword bool) int {
	base := indentOf(lines[start])
	last := start
	open := strings.Count(lines[start], "(") - strings.Count(lines[start], ")")
	for j := start + 1; j < len(lines); j++ {
		if text != nil && text[j] {
			last = j
			continue
		}
		t := strings.TrimSpace(lines[j])
		if t == "" {
			continue
		}
		if open > 0 { // a signature spread over several lines
			open += strings.Count(lines[j], "(") - strings.Count(lines[j], ")")
			last = j
			continue
		}
		if indentOf(lines[j]) <= base {
			if endKeyword && (t == "end" || strings.HasPrefix(t, "end ") || strings.HasPrefix(t, "end)") || strings.HasPrefix(t, "end,")) {
				return j + 1
			}
			break
		}
		last = j
	}
	return last + 1
}

func indentOf(l string) int {
	n := 0
	for _, c := range l {
		switch c {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

// findParents sets each symbol's Parent to the innermost symbol whose
// lines contain it (the nearest one before it).
func findParents(syms []Symbol) {
	contains := func(j, i int) bool {
		return syms[j].Line < syms[i].Line && syms[j].End >= syms[i].End && syms[j].End > syms[j].Line
	}
	furthest := 0 // the last line of any symbol so far
	for i := range syms {
		if furthest >= syms[i].End {
			// Blocks nest, so it is the symbol before it or one of that one's
			// parents, which is quick even with thousands of siblings. Only
			// ends that overlap (a miscounted brace) need the long way.
			for j := i - 1; j >= 0 && syms[i].Parent < 0; j = syms[j].Parent {
				if contains(j, i) {
					syms[i].Parent = j
				}
			}
			for j := i - 1; j >= 0 && syms[i].Parent < 0; j-- {
				if contains(j, i) {
					syms[i].Parent = j
				}
			}
		}
		furthest = max(furthest, syms[i].End)
	}
}

// Qualified is the symbol's name with its parents' names: "Repo.Open".
func Qualified(syms []Symbol, i int) string {
	name := syms[i].Name
	for p := syms[i].Parent; p >= 0; p = syms[p].Parent {
		if syms[p].Kind == "h1" || syms[p].Kind == "h2" || syms[p].Kind == "h3" {
			break // headings nest, but "Install.Linux" isn't a name anyone uses
		}
		parent := syms[p].Name
		if syms[p].Kind == "impl" { // "impl Shape for Circle": the methods are Circle's
			if _, typ, ok := strings.Cut(parent, " for "); ok {
				parent = typ
			}
			if i := strings.IndexByte(parent, '<'); i > 0 {
				parent = parent[:i] // Grid<'a>: Grid
			}
		}
		name = parent + "." + name
	}
	return name
}

func isNoise(name string) bool {
	switch name {
	case "if", "for", "while", "switch", "return", "else", "sizeof", "catch", "main_", "do", "case", "":
		return true
	}
	return false
}
