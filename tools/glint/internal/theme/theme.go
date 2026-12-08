// Package theme holds color palettes and a zero-dependency, precomputed ANSI styler.
package theme

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
)

// Profile describes the terminal's color capability.
type Profile int

const (
	Ascii Profile = iota
	ANSI
	ANSI256
	TrueColor
)

// DetectProfile inspects environment variables (NO_COLOR, CLICOLOR_FORCE,
// COLORTERM, TERM_PROGRAM, TERM) with zero syscalls and zero external deps.
func DetectProfile() Profile {
	if _, noColor := os.LookupEnv("NO_COLOR"); noColor {
		return Ascii
	}
	if os.Getenv("CLICOLOR") == "0" && os.Getenv("CLICOLOR_FORCE") == "" {
		return Ascii
	}
	term := os.Getenv("TERM")
	if term == "dumb" {
		return Ascii
	}
	if ct := strings.ToLower(os.Getenv("COLORTERM")); ct == "truecolor" || ct == "24bit" {
		return TrueColor
	}
	switch os.Getenv("TERM_PROGRAM") {
	case "lumen", "WezTerm", "ghostty", "iTerm.app", "vscode", "Hyper":
		return TrueColor
	}
	if strings.Contains(term, "256color") || strings.Contains(term, "kitty") || strings.Contains(term, "ghostty") || strings.Contains(term, "direct") {
		return ANSI256
	}
	if term != "" {
		return ANSI
	}
	return Ascii
}

type Slot int

const (
	Text Slot = iota
	Subtle
	Muted
	Faint
	Red
	Orange
	Yellow
	Green
	Teal
	Cyan
	Blue
	Purple
	Pink
	Base    // terminal background, used for text on colored blocks
	Surface // slightly lifted background, used for highlights
	NumSlots
)

var slotNames = [...]string{"text", "subtle", "muted", "faint", "red", "orange", "yellow", "green", "teal", "cyan", "blue", "purple", "pink", "base", "surface"}

func ParseSlot(name string) (Slot, bool) {
	l := strings.ToLower(name)
	for i, n := range slotNames {
		if n == l {
			return Slot(i), true
		}
	}
	return 0, false
}

// Accents are the colorful slots, handy for cycling (treemaps, language bars).
var Accents = []Slot{Blue, Purple, Pink, Red, Orange, Yellow, Green, Teal, Cyan}

type Palette [NumSlots]string

// ansi16 markers for the "terminal" theme (inherits the terminal's own palette,
// e.g. Lumen's configured theme, with short SGR codes).
const (
	ansiPrefix = "ansi:"
)

var Palettes = map[string]Palette{
	"catppuccin": {
		Text: "#cdd6f4", Subtle: "#bac2de", Muted: "#7f849c", Faint: "#585b70",
		Red: "#f38ba8", Orange: "#fab387", Yellow: "#f9e2af", Green: "#a6e3a1",
		Teal: "#94e2d5", Cyan: "#89dceb", Blue: "#89b4fa", Purple: "#cba6f7", Pink: "#f5c2e7",
		Base: "#1e1e2e", Surface: "#313244",
	},
	"tokyonight": {
		Text: "#c0caf5", Subtle: "#a9b1d6", Muted: "#737aa2", Faint: "#565f89",
		Red: "#f7768e", Orange: "#ff9e64", Yellow: "#e0af68", Green: "#9ece6a",
		Teal: "#73daca", Cyan: "#7dcfff", Blue: "#7aa2f7", Purple: "#bb9af7", Pink: "#ff7eb6",
		Base: "#1a1b26", Surface: "#292e42",
	},
	"gruvbox": {
		Text: "#ebdbb2", Subtle: "#d5c4a1", Muted: "#a89984", Faint: "#665c54",
		Red: "#fb4934", Orange: "#fe8019", Yellow: "#fabd2f", Green: "#b8bb26",
		Teal: "#8ec07c", Cyan: "#83a598", Blue: "#83a598", Purple: "#d3869b", Pink: "#d3869b",
		Base: "#282828", Surface: "#3c3836",
	},
	"nord": {
		Text: "#eceff4", Subtle: "#d8dee9", Muted: "#7b88a1", Faint: "#4c566a",
		Red: "#bf616a", Orange: "#d08770", Yellow: "#ebcb8b", Green: "#a3be8c",
		Teal: "#8fbcbb", Cyan: "#88c0d0", Blue: "#81a1c1", Purple: "#b48ead", Pink: "#c895bf",
		Base: "#2e3440", Surface: "#3b4252",
	},
	"terminal": {
		Text: "ansi:39", Subtle: "ansi:37", Muted: "ansi:90", Faint: "ansi:90",
		Red: "ansi:31", Orange: "ansi:91", Yellow: "ansi:33", Green: "ansi:32",
		Teal: "ansi:96", Cyan: "ansi:36", Blue: "ansi:34", Purple: "ansi:35", Pink: "ansi:95",
		Base: "ansi:30", Surface: "ansi:90",
	},
}

func Names() []string {
	names := make([]string, 0, len(Palettes)+1)
	for n := range Palettes {
		names = append(names, n)
	}
	names = append(names, "wal")
	sort.Strings(names)
	return names
}

// Lookup resolves a theme name; "wal" reads pywal's generated colors.
func Lookup(name string) (Palette, error) {
	if name == "wal" {
		return walPalette()
	}
	if p, ok := Palettes[name]; ok {
		return p, nil
	}
	return Palette{}, fmt.Errorf("unknown theme %q (have %s)", name, strings.Join(Names(), ", "))
}

func walPalette() (Palette, error) {
	dir := os.Getenv("XDG_CACHE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".cache")
	}
	data, err := regfile.Read(filepath.Join(dir, "wal", "colors.json"), 1<<20)
	if err != nil {
		return Palette{}, fmt.Errorf("theme wal: %w (run pywal first)", err)
	}
	var w struct {
		Special map[string]string `json:"special"`
		Colors  map[string]string `json:"colors"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return Palette{}, fmt.Errorf("theme wal: %w", err)
	}
	c := func(n int) string { return w.Colors[fmt.Sprintf("color%d", n)] }
	p := Palette{
		Text: w.Special["foreground"], Subtle: c(7), Muted: c(8), Faint: c(8),
		Red: c(1), Orange: c(9), Yellow: c(3), Green: c(2), Teal: c(14), Cyan: c(6),
		Blue: c(4), Purple: c(5), Pink: c(13), Base: w.Special["background"], Surface: c(0),
	}
	if p[Text] != "" && p[Base] != "" {
		p[Faint] = BlendHex(p[Base], p[Text], 0.35)
		p[Surface] = BlendHex(p[Base], p[Text], 0.12)
	}
	return p, nil
}

// Style is a precomputed SGR sequence. The zero value renders text unchanged.
type Style struct {
	on     bool
	seq    string // raw SGR params, e.g. "38;2;137;180;250"
	prefix string // prebuilt "\x1b[" + seq + "m" (zero alloc in Render/Seq/Append)
}

func makeStyle(on bool, seq string) Style {
	if !on || seq == "" {
		return Style{on: on}
	}
	return Style{on: true, seq: seq, prefix: "\x1b[" + seq + "m"}
}

func (s Style) Render(t string) string {
	if s.prefix == "" || t == "" {
		return t
	}
	return s.prefix + t + "\x1b[0m"
}

// AppendStyled appends styled text to dst without intermediate string allocation.
func (s Style) AppendStyled(dst []byte, t string) []byte {
	if s.prefix == "" || t == "" {
		return append(dst, t...)
	}
	dst = append(dst, s.prefix...)
	dst = append(dst, t...)
	return append(dst, "\x1b[0m"...)
}

// Seq is the raw escape sequence that turns this style on ("" when disabled).
func (s Style) Seq() string { return s.prefix }

func (s Style) add(code string) Style {
	if !s.on || code == "" {
		return s
	}
	if s.seq == "" {
		return makeStyle(true, code)
	}
	return makeStyle(true, s.seq+";"+code)
}

func (s Style) Bold() Style      { return s.add("1") }
func (s Style) Faint() Style     { return s.add("2") }
func (s Style) Italic() Style    { return s.add("3") }
func (s Style) Underline() Style { return s.add("4") }
func (s Style) Strike() Style    { return s.add("9") }

type rgb struct {
	r, g, b uint8
	ok      bool
}

type Painter struct {
	profile Profile
	Pal     Palette

	// Precomputed styles for all 15 slots — zero parsing or allocation in hot loops!
	fg       [NumSlots]Style
	fgBold   [NumSlots]Style
	fgItalic [NumSlots]Style
	fgFaint  [NumSlots]Style
	bgSeq    [NumSlots]string
	colors   [NumSlots]rgb
}

func NewPainter(profile Profile, pal Palette) *Painter {
	p := &Painter{profile: profile, Pal: pal}
	for s := range NumSlots {
		col := pal[s]
		if c, ok := parseHex(col); ok {
			p.colors[s] = rgb{c[0], c[1], c[2], true}
		}
		if profile == Ascii || col == "" {
			continue
		}
		fgCode := colorCode(profile, col, false)
		p.fg[s] = makeStyle(true, fgCode)
		p.fgBold[s] = p.fg[s].Bold()
		p.fgItalic[s] = p.fg[s].Italic()
		p.fgFaint[s] = p.fg[s].Faint()
		p.bgSeq[s] = colorCode(profile, col, true)
	}
	return p
}

func (p *Painter) Enabled() bool    { return p.profile != Ascii }
func (p *Painter) Profile() Profile { return p.profile }
func (p *Painter) Plain() Style     { return Style{on: p.Enabled()} }

func (p *Painter) Fg(s Slot) Style       { return p.fg[s] }
func (p *Painter) FgBold(s Slot) Style   { return p.fgBold[s] }
func (p *Painter) FgItalic(s Slot) Style { return p.fgItalic[s] }
func (p *Painter) FgFaint(s Slot) Style  { return p.fgFaint[s] }

func (p *Painter) Hex(hex string) Style {
	if !p.Enabled() || hex == "" {
		return Style{on: p.Enabled()}
	}
	return makeStyle(true, colorCode(p.profile, hex, false))
}

// On adds a background color to a style.
func (p *Painter) On(st Style, bg Slot) Style {
	if !p.Enabled() || p.bgSeq[bg] == "" {
		return st
	}
	st.on = true
	return st.add(p.bgSeq[bg])
}

func (p *Painter) OnHex(st Style, hex string) Style {
	if !p.Enabled() || hex == "" {
		return st
	}
	st.on = true
	return st.add(colorCode(p.profile, hex, true))
}

// Gradient colors each rune of s along a blend between two slots.
func (p *Painter) Gradient(s string, from, to Slot, bold bool) string {
	if !p.Enabled() {
		return s
	}
	ca, cb := p.colors[from], p.colors[to]
	runes := []rune(s)
	if !ca.ok || !cb.ok || len(runes) < 2 || p.profile != TrueColor {
		st := p.fg[from]
		if bold {
			st = p.fgBold[from]
		}
		return st.Render(s)
	}
	var buf []byte
	buf = make([]byte, 0, len(s)+len(runes)*24)
	n := float64(len(runes) - 1)
	for i, r := range runes {
		t := float64(i) / n
		rr, gg, bb := blendRGB(ca.r, ca.g, ca.b, cb.r, cb.g, cb.b, t)
		if bold {
			buf = append(buf, "\x1b[1;38;2;"...)
		} else {
			buf = append(buf, "\x1b[38;2;"...)
		}
		buf = strconv.AppendInt(buf, int64(rr), 10)
		buf = append(buf, ';')
		buf = strconv.AppendInt(buf, int64(gg), 10)
		buf = append(buf, ';')
		buf = strconv.AppendInt(buf, int64(bb), 10)
		buf = append(buf, 'm')
		buf = append(buf, string(r)...)
	}
	buf = append(buf, "\x1b[0m"...)
	return string(buf)
}

// Blend mixes two slots (t=0 → a, t=1 → b) and returns a hex color.
func (p *Painter) Blend(a, b Slot, t float64) string {
	ca, cb := p.colors[a], p.colors[b]
	if !ca.ok || !cb.ok {
		return p.Pal[a]
	}
	r, g, bl := blendRGB(ca.r, ca.g, ca.b, cb.r, cb.g, cb.b, t)
	return formatHex(r, g, bl)
}

// BlendHex mixes two hex colors (t=0 → a, t=1 → b).
func BlendHex(a, b string, t float64) string {
	ca, ok1 := parseHex(a)
	cb, ok2 := parseHex(b)
	if !ok1 || !ok2 {
		return a
	}
	r, g, bl := blendRGB(ca[0], ca[1], ca[2], cb[0], cb[1], cb[2], t)
	return formatHex(r, g, bl)
}

// ----------------------------------------------------------------- color math

func parseHex(s string) ([3]uint8, bool) {
	if len(s) != 7 || s[0] != '#' {
		return [3]uint8{}, false
	}
	r, ok1 := hexByte(s[1], s[2])
	g, ok2 := hexByte(s[3], s[4])
	b, ok3 := hexByte(s[5], s[6])
	return [3]uint8{r, g, b}, ok1 && ok2 && ok3
}

func hexByte(hi, lo byte) (uint8, bool) {
	a, ok1 := hexNib(hi)
	b, ok2 := hexNib(lo)
	return (a << 4) | b, ok1 && ok2
}

func hexNib(c byte) (uint8, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func formatHex(r, g, b uint8) string {
	const digits = "0123456789abcdef"
	return string([]byte{'#', digits[r>>4], digits[r&15], digits[g>>4], digits[g&15], digits[b>>4], digits[b&15]})
}

// blendRGB blends in linear light (gamma 2.2 approx) for smooth gradients.
func blendRGB(r1, g1, b1, r2, g2, b2 uint8, t float64) (uint8, uint8, uint8) {
	if t <= 0 {
		return r1, g1, b1
	}
	if t >= 1 {
		return r2, g2, b2
	}
	mix := func(a, b uint8) uint8 {
		fa, fb := float64(a)/255.0, float64(b)/255.0
		v := math.Sqrt(fa*fa*(1-t) + fb*fb*t)
		return uint8(math.Round(v * 255.0))
	}
	return mix(r1, r2), mix(g1, g2), mix(b1, b2)
}

func colorCode(prof Profile, spec string, bg bool) string {
	if code, ok := strings.CutPrefix(spec, ansiPrefix); ok {
		if !bg {
			return code
		}
		if n, err := strconv.Atoi(code); err == nil {
			if (n >= 30 && n <= 37) || (n >= 90 && n <= 97) || n == 39 {
				return strconv.Itoa(n + 10)
			}
		}
		return code
	}
	c, ok := parseHex(spec)
	if !ok {
		return ""
	}
	switch prof {
	case TrueColor:
		var buf [20]byte
		out := buf[:0]
		if bg {
			out = append(out, "48;2;"...)
		} else {
			out = append(out, "38;2;"...)
		}
		out = strconv.AppendInt(out, int64(c[0]), 10)
		out = append(out, ';')
		out = strconv.AppendInt(out, int64(c[1]), 10)
		out = append(out, ';')
		out = strconv.AppendInt(out, int64(c[2]), 10)
		return string(out)
	case ANSI256:
		idx := rgbTo256(c[0], c[1], c[2])
		if bg {
			return "48;5;" + strconv.Itoa(idx)
		}
		return "38;5;" + strconv.Itoa(idx)
	case ANSI:
		idx := rgbTo16(c[0], c[1], c[2])
		if bg {
			return strconv.Itoa(idx + 10)
		}
		return strconv.Itoa(idx)
	}
	return ""
}

func rgbTo256(r, g, b uint8) int {
	// Nearest point in the 6x6x6 xterm color cube vs 24-step grayscale ramp.
	cubeIdx := func(v uint8) int {
		if v < 48 {
			return 0
		}
		if v < 115 {
			return 1
		}
		return int(v-35) / 40
	}
	cubeVal := [6]int{0, 95, 135, 175, 215, 255}
	ri, gi, bi := cubeIdx(r), cubeIdx(g), cubeIdx(b)
	cr, cg, cb := cubeVal[ri], cubeVal[gi], cubeVal[bi]
	cubeDist := sq(int(r)-cr) + sq(int(g)-cg) + sq(int(b)-cb)

	avg := (int(r) + int(g) + int(b)) / 3
	gray := 0
	if avg > 238 {
		gray = 23
	} else if avg > 3 {
		gray = (avg - 3) / 10
	}
	gv := 8 + 10*gray
	grayDist := sq(int(r)-gv) + sq(int(g)-gv) + sq(int(b)-gv)
	if grayDist < cubeDist {
		return 232 + gray
	}
	return 16 + 36*ri + 6*gi + bi
}

func rgbTo16(r, g, b uint8) int {
	bright := int(r)+int(g)+int(b) > 380
	code := 30
	if r > 128 {
		code |= 1
	}
	if g > 128 {
		code |= 2
	}
	if b > 128 {
		code |= 4
	}
	if bright {
		code += 60
	}
	return code
}

func sq(x int) int { return x * x }
