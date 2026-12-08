// Package render turns entries into pretty terminal output.
package render

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/tools/glint/internal/clip"
	"github.com/Vaspyyy/prism/tools/glint/internal/fsx"
	"github.com/Vaspyyy/prism/tools/glint/internal/git"
	"github.com/Vaspyyy/prism/tools/glint/internal/icons"
	"github.com/Vaspyyy/prism/tools/glint/internal/textw"
	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
)

type Config struct {
	Painter   *theme.Painter
	Icons     bool
	Classify  bool
	Bytes     bool
	TimeStyle string // relative, iso, long-iso, full, ls
	Octal     bool
	Inode     bool
	Links     bool
	Owner     bool
	Group     bool
	Git       bool
	Header    bool
	Hyperlink string // open or copy: what a click on a name does; anything else, no links
	Lumen     bool   // stdout is an interactive Lumen terminal
	Peek      bool
	Commits   bool
	Heat      bool
	Bars      bool
	Width     int
	Height    int
	Now       time.Time
	Home      string
}

type Renderer struct {
	cfg Config
	p   *theme.Painter

	// All style variants precomputed once — zero Style.add allocations per row!
	fg        [theme.NumSlots]theme.Style
	fgBold    [theme.NumSlots]theme.Style
	fgItalic  [theme.NumSlots]theme.Style
	fgStrike  theme.Style
	fgLinkDir theme.Style
	faint     theme.Style
	uid       int

	// per-listing maxima for relative columns
	maxSize int64
	maxHeat int
}

func New(cfg Config) *Renderer {
	r := &Renderer{cfg: cfg, p: cfg.Painter, uid: os.Getuid()}
	for s := range theme.NumSlots {
		r.fg[s] = cfg.Painter.Fg(s)
		r.fgBold[s] = cfg.Painter.FgBold(s)
		r.fgItalic[s] = cfg.Painter.FgItalic(s)
	}
	r.fgStrike = r.fg[theme.Red].Strike()
	r.fgLinkDir = r.fgBold[theme.Cyan].Italic()
	r.faint = r.fg[theme.Faint]
	return r
}

func (r *Renderer) SetGit(on bool) { r.cfg.Git = on }

func width(s string) int { return textw.Width(s) }

var spacePad = strings.Repeat(" ", 128)

func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	if n <= len(spacePad) {
		return spacePad[:n]
	}
	return strings.Repeat(" ", n)
}

func appendSpaces(dst []byte, n int) []byte {
	for n > len(spacePad) {
		dst = append(dst, spacePad...)
		n -= len(spacePad)
	}
	if n > 0 {
		dst = append(dst, spacePad[:n]...)
	}
	return dst
}

func Lookup(e *fsx.Entry) (icons.Icon, icons.Kind) {
	return icons.Lookup(icons.Info{
		Name: e.Name, Mode: e.Mode,
		IsDir: e.IsDir, IsLink: e.IsLink, Broken: e.Broken, Exe: e.Exec,
	})
}

// Name renders icon + colored name (+ classify indicator, + link target when full).
func (r *Renderer) Name(e *fsx.Entry, full bool) string {
	var buf [192]byte
	return string(r.appendName(buf[:0], e, full))
}

// appendName writes styled icon + name (+ hyperlink + classify + target) directly
// into dst with delta SGR (avoiding redundant resets between icon and name).
func (r *Renderer) appendName(dst []byte, e *fsx.Entry, full bool) []byte {
	ic, kind := Lookup(e)
	nameSt := r.nameStyle(e, kind)
	iconSt := r.fg[ic.Color]

	if r.cfg.Icons {
		if r.cfg.Hyperlink != "open" && r.cfg.Hyperlink != "copy" && iconSt == nameSt {
			// Same color for icon and name: ONE SGR sequence instead of two!
			if seq := nameSt.Seq(); seq != "" {
				dst = append(dst, seq...)
				dst = append(dst, ic.Glyph...)
				dst = append(dst, ' ')
				dst = append(dst, e.Name...)
				dst = append(dst, "\x1b[0m"...)
			} else {
				dst = append(dst, ic.Glyph...)
				dst = append(dst, ' ')
				dst = append(dst, e.Name...)
			}
			goto afterName
		}
		if seq := iconSt.Seq(); seq != "" {
			dst = append(dst, seq...)
			dst = append(dst, ic.Glyph...)
			// If no hyperlink and name has a plain fg (no bold/italic/strike reset needed),
			// transition directly without intermediate \x1b[0m!
			dst = append(dst, "\x1b[0m "...)
		} else {
			dst = append(dst, ic.Glyph...)
			dst = append(dst, ' ')
		}
	}

	switch r.cfg.Hyperlink {
	case "open":
		u := url.URL{Scheme: "file", Path: e.Abs}
		dst = append(dst, "\x1b]8;;"...)
		dst = append(dst, u.String()...)
		dst = append(dst, "\x1b\\"...)
		dst = nameSt.AppendStyled(dst, e.Name)
		dst = append(dst, "\x1b]8;;\x1b\\"...)
	case "copy":
		dst = append(dst, "\x1b]8;;"...)
		dst = append(dst, clip.Link(e.Abs)...)
		dst = append(dst, "\x1b\\"...)
		dst = nameSt.AppendStyled(dst, e.Name)
		dst = append(dst, "\x1b]8;;\x1b\\"...)
	default:
		dst = nameSt.AppendStyled(dst, e.Name)
	}

afterName:
	if r.cfg.Classify {
		if ind := indicator(e); ind != "" {
			dst = r.faint.AppendStyled(dst, ind)
		}
	}
	if full && e.IsLink {
		dst = r.faint.AppendStyled(dst, " → ")
		switch {
		case e.Broken:
			dst = r.fgStrike.AppendStyled(dst, e.Target)
		case e.IsDir:
			dst = r.fg[theme.Blue].AppendStyled(dst, e.Target)
		default:
			dst = r.fg[theme.Subtle].AppendStyled(dst, e.Target)
		}
	}
	return dst
}

// nameDisplayWidth computes the exact terminal cell width of Name(e, false)
// directly from raw strings without building or stripping ANSI/OSC8 codes!
func (r *Renderer) nameDisplayWidth(e *fsx.Entry) int {
	w := plainWidth(e.Name)
	if r.cfg.Icons {
		w += 2 // 1-cell Nerd Font glyph + space
	}
	if r.cfg.Classify && indicator(e) != "" {
		w++
	}
	return w
}

// plainWidth returns display width of unstyled text without calling textw.Strip.
func plainWidth(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return textw.Width(s)
		}
	}
	return len(s)
}

func (r *Renderer) nameStyle(e *fsx.Entry, k icons.Kind) theme.Style {
	switch {
	case e.Broken:
		return r.fgStrike
	case e.IsLink && e.IsDir:
		return r.fgLinkDir
	case e.IsLink:
		return r.fgItalic[theme.Cyan]
	}
	switch k {
	case icons.Dir:
		return r.fgBold[theme.Blue]
	case icons.Exec:
		return r.fgBold[theme.Green]
	case icons.Image:
		return r.fg[theme.Pink]
	case icons.Video:
		return r.fg[theme.Purple]
	case icons.Audio:
		return r.fg[theme.Teal]
	case icons.Archive:
		return r.fg[theme.Red]
	case icons.Temp:
		return r.faint
	case icons.Special:
		return r.fg[theme.Yellow]
	}
	return r.fg[theme.Text]
}

func indicator(e *fsx.Entry) string {
	switch {
	case e.IsLink:
		return "@"
	case e.IsDir:
		return "/"
	case e.Mode&fs.ModeNamedPipe != 0:
		return "|"
	case e.Mode&fs.ModeSocket != 0:
		return "="
	case e.Exec:
		return "*"
	}
	return ""
}

func hyperlink(target, text string) string {
	return "\x1b]8;;" + target + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

// appendPerms writes the 10-char permission string with coalesced delta SGR:
// consecutive characters with the same style share one SGR prefix, and a single
// \x1b[0m reset is emitted at the end (cuts bytes ~3.5x vs 10 resets/row!).
func (r *Renderer) appendPerms(dst []byte, e *fsx.Entry) []byte {
	m := e.Mode
	var curSeq string
	var needReset bool
	emit := func(ch byte, st theme.Style) {
		seq := st.Seq()
		if seq != curSeq {
			if needReset && (seq == "" || strings.Contains(curSeq, ";1m") && !strings.Contains(seq, ";1m")) {
				dst = append(dst, "\x1b[0m"...)
			}
			dst = append(dst, seq...)
			curSeq = seq
			if seq != "" {
				needReset = true
			}
		}
		dst = append(dst, ch)
	}

	var t byte = '.'
	ts := r.faint
	switch {
	case m&fs.ModeDir != 0:
		t, ts = 'd', r.fgBold[theme.Blue]
	case m&fs.ModeSymlink != 0:
		t, ts = 'l', r.fg[theme.Cyan]
	case m&fs.ModeNamedPipe != 0:
		t, ts = 'p', r.fg[theme.Yellow]
	case m&fs.ModeSocket != 0:
		t, ts = 's', r.fg[theme.Purple]
	case m&fs.ModeCharDevice != 0:
		t, ts = 'c', r.fg[theme.Yellow]
	case m&fs.ModeDevice != 0:
		t, ts = 'b', r.fg[theme.Yellow]
	}
	emit(t, ts)

	perm := m.Perm()
	special := [3]bool{m&fs.ModeSetuid != 0, m&fs.ModeSetgid != 0, m&fs.ModeSticky != 0}
	for i := range 9 {
		on := perm&(1<<(8-i)) != 0
		var ch byte = '-'
		st := r.faint
		if on {
			switch i % 3 {
			case 0:
				ch = 'r'
				if i < 3 {
					st = r.fgBold[theme.Yellow]
				} else {
					st = r.fg[theme.Yellow]
				}
			case 1:
				ch = 'w'
				if i < 3 {
					st = r.fgBold[theme.Red]
				} else {
					st = r.fg[theme.Red]
				}
			case 2:
				ch = 'x'
				if i < 3 {
					st = r.fgBold[theme.Green]
				} else {
					st = r.fg[theme.Green]
				}
			}
		}
		if i%3 == 2 && special[i/3] {
			var letter byte = 's'
			if i == 8 {
				letter = 't'
			}
			if !on {
				letter -= 'a' - 'A'
			}
			ch, st = letter, r.fgBold[theme.Purple]
		}
		emit(ch, st)
	}
	if needReset {
		dst = append(dst, "\x1b[0m"...)
	}
	return dst
}

func (r *Renderer) perms(e *fsx.Entry) string {
	var buf [128]byte
	return string(r.appendPerms(buf[:0], e))
}

func octal(m fs.FileMode) string {
	v := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		v |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		v |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		v |= 0o1000
	}
	var b [4]byte
	b[0] = byte('0' + (v>>9)&7)
	b[1] = byte('0' + (v>>6)&7)
	b[2] = byte('0' + (v>>3)&7)
	b[3] = byte('0' + v&7)
	return string(b[:])
}

var units = [6]string{"B", "KB", "MB", "GB", "TB", "PB"}
var unitsPad = [6]string{"B ", "KB", "MB", "GB", "TB", "PB"}

func humanSize(n int64) (string, int) {
	if n < 1024 {
		return strconv.FormatInt(n, 10), 0
	}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if f < 10 {
		return strconv.FormatFloat(f, 'f', 1, 64), i
	}
	return strconv.FormatFloat(f, 'f', 0, 64), i
}

func (r *Renderer) sizeStyle(unit int) theme.Style {
	switch unit {
	case 0:
		return r.fg[theme.Muted]
	case 1:
		return r.fg[theme.Green]
	case 2:
		return r.fgBold[theme.Yellow]
	case 3:
		return r.fgBold[theme.Orange]
	}
	return r.fgBold[theme.Red]
}

func (r *Renderer) sizeText(n int64) string {
	num, u := humanSize(n)
	if r.cfg.Bytes {
		return r.sizeStyle(u).Render(groupDigits(n))
	}
	return r.sizeStyle(u).Render(num) + " " + r.faint.Render(unitsPad[u])
}

func (r *Renderer) appendSize(dst []byte, e *fsx.Entry) []byte {
	var n int64
	switch {
	case e.HasDirSize:
		n = e.DirSize
	case e.IsDir || e.Mode&(fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) != 0:
		return r.faint.AppendStyled(dst, "-")
	default:
		n = e.Size
	}
	num, u := humanSize(n)
	if r.cfg.Bytes {
		return r.sizeStyle(u).AppendStyled(dst, groupDigits(n))
	}
	dst = r.sizeStyle(u).AppendStyled(dst, num)
	dst = append(dst, ' ')
	return r.faint.AppendStyled(dst, unitsPad[u])
}

func (r *Renderer) sizeWidth(e *fsx.Entry) int {
	var n int64
	switch {
	case e.HasDirSize:
		n = e.DirSize
	case e.IsDir || e.Mode&(fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) != 0:
		return 1
	default:
		n = e.Size
	}
	if r.cfg.Bytes {
		return len(groupDigits(n))
	}
	num, _ := humanSize(n)
	return len(num) + 3 // num + " " + 2-char unit
}

func (r *Renderer) size(e *fsx.Entry) string {
	var buf [64]byte
	return string(r.appendSize(buf[:0], e))
}

func groupDigits(n int64) string {
	var raw [24]byte
	s := strconv.AppendInt(raw[:0], n, 10)
	if len(s) <= 3 {
		return string(s)
	}
	var out [32]byte
	j := 0
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out[j] = ','
			j++
		}
		out[j] = c
		j++
	}
	return string(out[:j])
}

const day = 24 * time.Hour

func (r *Renderer) ageStyle(age time.Duration) theme.Style {
	switch {
	case age < time.Hour:
		return r.fgBold[theme.Green]
	case age < day:
		return r.fg[theme.Green]
	case age < 7*day:
		return r.fg[theme.Teal]
	case age < 30*day:
		return r.fg[theme.Blue]
	case age < 365*day:
		return r.fg[theme.Subtle]
	}
	return r.fg[theme.Muted]
}

func (r *Renderer) whenPlain(t time.Time) (string, theme.Style) {
	age := r.cfg.Now.Sub(t)
	st := r.ageStyle(age)
	switch r.cfg.TimeStyle {
	case "iso":
		return t.Format("2006-01-02 15:04"), st
	case "long-iso":
		return t.Format("2006-01-02 15:04:05"), st
	case "full":
		return t.Format("Mon Jan _2 15:04:05 2006"), st
	case "ls":
		if age > -time.Hour && age < 182*day {
			return t.Format("Jan _2 15:04"), st
		}
		return t.Format("Jan _2  2006"), st
	}
	return relative(age), st
}

func (r *Renderer) when(t time.Time) string {
	txt, st := r.whenPlain(t)
	return st.Render(txt)
}

func relative(d time.Duration) string {
	days := int(d / day)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m ago"
	case d < day:
		return strconv.Itoa(int(d/time.Hour)) + "h ago"
	case days < 7:
		return strconv.Itoa(days) + "d ago"
	case days < 30:
		return strconv.Itoa(days/7) + "w ago"
	case days < 365:
		return strconv.Itoa(days/30) + "mo ago"
	}
	return strconv.Itoa(days/365) + "y ago"
}

func (r *Renderer) gitCharStyle(c byte) (byte, theme.Style) {
	switch c {
	case 0, ' ':
		return '-', r.faint
	case 'M':
		return 'M', r.fg[theme.Yellow]
	case 'A':
		return 'A', r.fg[theme.Green]
	case 'D':
		return 'D', r.fg[theme.Red]
	case 'R', 'C':
		return c, r.fg[theme.Purple]
	case 'T':
		return 'T', r.fg[theme.Orange]
	case 'U':
		return 'U', r.fgBold[theme.Red]
	case '?':
		return '?', r.fg[theme.Teal]
	case '!':
		return '!', r.faint
	}
	return c, theme.Style{}
}

func (r *Renderer) gitChar(c byte) string {
	ch, st := r.gitCharStyle(c)
	return st.Render(string(ch))
}

func (r *Renderer) appendGitLong(dst []byte, s git.Status) []byte {
	cx, sx := r.gitCharStyle(s.X)
	cy, sy := r.gitCharStyle(s.Y)
	if sx == sy {
		return sx.AppendStyled(dst, string([]byte{cx, cy}))
	}
	dst = sx.AppendStyled(dst, string(cx))
	return sy.AppendStyled(dst, string(cy))
}

func (r *Renderer) gitLong(s git.Status) string {
	var buf [64]byte
	return string(r.appendGitLong(buf[:0], s))
}

func (r *Renderer) gitShort(s git.Status) string {
	c := s.X
	if c == 0 || c == ' ' {
		c = s.Y
	}
	if c == 0 || c == ' ' {
		return " "
	}
	return r.gitChar(c)
}

func (r *Renderer) userStyle(e *fsx.Entry) theme.Style {
	switch {
	case e.Sys.UID == 0:
		return r.fg[theme.Red]
	case int(e.Sys.UID) == r.uid:
		return r.fg[theme.Yellow]
	}
	return r.fg[theme.Subtle]
}

func (r *Renderer) user(e *fsx.Entry) string { return r.userStyle(e).Render(e.Sys.Owner) }

func (r *Renderer) groupStyle(e *fsx.Entry) theme.Style {
	if e.Sys.GID == 0 {
		return r.fg[theme.Red]
	}
	return r.fg[theme.Muted]
}

func (r *Renderer) group(e *fsx.Entry) string { return r.groupStyle(e).Render(e.Sys.Group) }

// ErrMessage strips the "op path:" noise from fs errors.
func ErrMessage(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func (r *Renderer) errText(err error) string {
	return r.fg[theme.Red].Render("⚠ " + ErrMessage(err))
}

func (r *Renderer) PrettyPath(abs string) string {
	h := r.cfg.Home
	if h != "" && h != "/" && strings.HasPrefix(abs, h) && (len(abs) == len(h) || abs[len(h)] == '/') {
		return "~" + abs[len(h):]
	}
	return abs
}

// Title is the header line for a directory: path plus git branch/state.
func (r *Renderer) Title(e *fsx.Entry, repo *git.Repo) string {
	var b strings.Builder
	if r.cfg.Icons {
		b.WriteString(r.fg[theme.Blue].Render("\uf07c "))
	}
	b.WriteString(r.p.Gradient(r.PrettyPath(e.Abs), theme.Blue, theme.Purple, true))
	if repo == nil {
		return b.String()
	}
	b.WriteString(r.faint.Render(" on "))
	br := repo.Branch
	if r.cfg.Icons {
		br = "\ue725 " + br
	}
	b.WriteString(r.fgBold[theme.Purple].Render(br))
	if repo.Ahead > 0 {
		b.WriteString(r.fg[theme.Green].Render(fmt.Sprintf(" ↑%d", repo.Ahead)))
	}
	if repo.Behind > 0 {
		b.WriteString(r.fg[theme.Red].Render(fmt.Sprintf(" ↓%d", repo.Behind)))
	}
	staged, modified, untracked := repo.Counts()
	if staged+modified+untracked == 0 {
		b.WriteString(r.fg[theme.Green].Render(" ✓"))
	}
	if staged > 0 {
		b.WriteString(r.fg[theme.Green].Render(fmt.Sprintf(" +%d", staged)))
	}
	if modified > 0 {
		b.WriteString(r.fg[theme.Yellow].Render(fmt.Sprintf(" ~%d", modified)))
	}
	if untracked > 0 {
		b.WriteString(r.fg[theme.Teal].Render(fmt.Sprintf(" ?%d", untracked)))
	}
	return b.String()
}

func (r *Renderer) Empty() string { return r.fgItalic[theme.Faint].Render("  ∅ empty") }

// Summary is the "3 dirs · 12 files · 4.2 MB" footer.
func (r *Renderer) Summary(es []*fsx.Entry) string {
	var dirs, files int
	var total int64
	var walk func([]*fsx.Entry)
	walk = func(list []*fsx.Entry) {
		for _, e := range list {
			if e.Name == "." || e.Name == ".." {
				continue
			}
			switch {
			case e.IsDir:
				dirs++
				if e.Children != nil {
					walk(e.Children)
				} else if e.HasDirSize {
					total += e.DirSize
				}
			default:
				files++
				total += e.Size
			}
		}
	}
	walk(es)
	plural := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	dot := r.faint.Render(" · ")
	return r.fgBold[theme.Blue].Render(strconv.Itoa(dirs)) + r.faint.Render(plural(dirs, " dir", " dirs")) + dot +
		r.fgBold[theme.Green].Render(strconv.Itoa(files)) + r.faint.Render(plural(files, " file", " files")) + dot +
		r.sizeText(total)
}
