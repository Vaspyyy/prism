package render

import (
	"io"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/fsx"
	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
)

// Row is one output line. A nil E with Err set is an inline error (tree view).
type Row struct {
	E      *fsx.Entry
	Prefix string
	Err    error
}

func Rows(es []*fsx.Entry) []Row {
	rows := make([]Row, len(es))
	for i, e := range es {
		rows[i] = Row{E: e}
	}
	return rows
}

// Flatten walks a built tree into rows with box-drawing prefixes (root excluded).
func Flatten(root *fsx.Entry) []Row {
	var rows []Row
	var walk func(e *fsx.Entry, indent string)
	walk = func(e *fsx.Entry, indent string) {
		n := len(e.Children)
		for i, c := range e.Children {
			conn, next := "├── ", "│   "
			if i == n-1 && e.ChildErr == nil {
				conn, next = "╰── ", "    "
			}
			rows = append(rows, Row{E: c, Prefix: indent + conn})
			walk(c, indent+next)
		}
		if e.ChildErr != nil {
			rows = append(rows, Row{Prefix: indent + "╰── ", Err: e.ChildErr})
		}
	}
	walk(root, "")
	return rows
}

func (r *Renderer) anyGit(rows []Row) bool {
	if !r.cfg.Git {
		return false
	}
	for _, row := range rows {
		if row.E != nil && !row.E.Git.Clean() {
			return true
		}
	}
	return false
}

func (r *Renderer) anyGitEntries(es []*fsx.Entry) bool {
	if !r.cfg.Git {
		return false
	}
	for _, e := range es {
		if !e.Git.Clean() {
			return true
		}
	}
	return false
}

type flusher struct {
	w io.Writer
	strings.Builder
}

func (f *flusher) line() {
	f.WriteByte('\n')
	if f.Len() > 32<<10 {
		f.flush()
	}
}

func (f *flusher) flush() {
	if f.Len() == 0 {
		return
	}
	io.WriteString(f.w, f.String())
	f.Reset()
}

type byteFlusher struct {
	w   io.Writer
	buf []byte
}

func newByteFlusher(w io.Writer) *byteFlusher {
	return &byteFlusher{w: w, buf: make([]byte, 0, 64<<10)}
}

func (f *byteFlusher) flushIfFull() {
	if len(f.buf) >= 48<<10 {
		f.flush()
	}
}

func (f *byteFlusher) flush() {
	if len(f.buf) == 0 {
		return
	}
	f.w.Write(f.buf)
	f.buf = f.buf[:0]
}

// List prints one entry per line, with tree prefixes if present.
func (r *Renderer) List(w io.Writer, rows []Row) {
	gitCol := r.anyGit(rows)
	if !r.cfg.Peek {
		// Streaming fast path: zero pre-allocated []string slice!
		bf := newByteFlusher(w)
		for _, row := range rows {
			if row.E == nil {
				bf.buf = r.faint.AppendStyled(bf.buf, row.Prefix)
				bf.buf = append(bf.buf, r.errText(row.Err)...)
				bf.buf = append(bf.buf, '\n')
				bf.flushIfFull()
				continue
			}
			if gitCol {
				bf.buf = append(bf.buf, r.gitShort(row.E.Git)...)
				bf.buf = append(bf.buf, ' ')
			}
			if row.Prefix != "" {
				bf.buf = r.faint.AppendStyled(bf.buf, row.Prefix)
			}
			bf.buf = r.appendName(bf.buf, row.E, true)
			bf.buf = append(bf.buf, '\n')
			bf.flushIfFull()
		}
		bf.flush()
		return
	}

	f := &flusher{w: w}
	names, nameW := r.names(rows)
	for i, row := range rows {
		if row.E == nil {
			f.WriteString(r.faint.Render(row.Prefix))
			f.WriteString(r.errText(row.Err))
			f.line()
			continue
		}
		if gitCol {
			f.WriteString(r.gitShort(row.E.Git))
			f.WriteByte(' ')
		}
		f.WriteString(r.withPeek(names[i], nameW, row.E))
		f.line()
	}
	f.flush()
}

// Grid lays entries out column-major, like ls, fitted to the terminal width.
// Computes widths directly from raw names (zero textw.Strip), finds optimal
// row count via binary search, and streams directly into a byte buffer.
func (r *Renderer) Grid(w io.Writer, es []*fsx.Entry) {
	n := len(es)
	if n == 0 {
		return
	}
	gitCol := r.anyGitEntries(es)
	gitExtra := 0
	if gitCol {
		gitExtra = 2
	}
	widths := make([]int, n)
	sum := 0
	for i, e := range es {
		wd := r.nameDisplayWidth(e) + gitExtra
		widths[i] = wd
		sum += wd
	}

	const gap = 2
	W := max(r.cfg.Width, 1)

	// Reusable colW buffer + binary search for the smallest row count that fits.
	var colW []int
	fits := func(rows int) bool {
		cols := (n + rows - 1) / rows
		if cap(colW) < cols {
			colW = make([]int, cols)
		} else {
			colW = colW[:cols]
			clear(colW)
		}
		for i, wd := range widths {
			if c := i / rows; wd > colW[c] {
				colW[c] = wd
			}
		}
		if cols == 1 {
			return true
		}
		total := gap * (cols - 1)
		for _, x := range colW {
			total += x
			if total > W {
				return false
			}
		}
		return total <= W
	}

	lo := max(1, sum/W)
	hi := n
	for lo < hi {
		mid := lo + (hi-lo)/2
		if fits(mid) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	rows := lo
	fits(rows) // populate final colW

	bf := newByteFlusher(w)
	for row := range rows {
		for c := range colW {
			i := c*rows + row
			if i >= n {
				break
			}
			if gitCol {
				bf.buf = append(bf.buf, r.gitShort(es[i].Git)...)
				bf.buf = append(bf.buf, ' ')
			}
			bf.buf = r.appendName(bf.buf, es[i], false)
			if (c+1)*rows+row < n {
				bf.buf = appendSpaces(bf.buf, colW[c]-widths[i]+gap)
			}
		}
		bf.buf = append(bf.buf, '\n')
		bf.flushIfFull()
	}
	bf.flush()
}

type column int

const (
	colInode column = iota
	colPerms
	colLinks
	colUser
	colGroup
	colSize
	colTime
	colBar
	colHeat
	colGit
	colCommit
)

var colTitle = [...]string{"Inode", "Permissions", "Links", "User", "Group", "Size", "Modified", "", "Heat", "Git", "Last commit"}
var colRight = [...]bool{true, false, true, false, false, true, true, false, false, false, false}

func (r *Renderer) columns() []column {
	var cols []column
	if r.cfg.Inode {
		cols = append(cols, colInode)
	}
	cols = append(cols, colPerms)
	if r.cfg.Links {
		cols = append(cols, colLinks)
	}
	if r.cfg.Owner {
		cols = append(cols, colUser)
	}
	if r.cfg.Group {
		cols = append(cols, colGroup)
	}
	cols = append(cols, colSize)
	if r.cfg.Bars {
		cols = append(cols, colBar)
	}
	cols = append(cols, colTime)
	if r.cfg.Heat {
		cols = append(cols, colHeat)
	}
	if r.cfg.Git {
		cols = append(cols, colGit)
	}
	if r.cfg.Commits {
		cols = append(cols, colCommit)
	}
	return cols
}

func u64Digits(v uint64) int {
	n := 1
	for v >= 10 {
		v /= 10
		n++
	}
	return n
}

// Long prints the detailed table view. Rows may carry tree prefixes.
// Measures column widths directly from Entry fields (ZERO [][]string 2D matrix,
// ZERO textw.Strip calls) and streams directly into a 64 KiB byte buffer.
func (r *Renderer) Long(w io.Writer, rows []Row) {
	cols := r.columns()
	n := len(cols)
	titles := colTitle
	if r.cfg.Octal {
		titles[colPerms] = "Mode"
	}
	r.measure(rows)

	var names []string
	var nameW int
	if r.cfg.Peek {
		names, nameW = r.names(rows)
	}

	widths := make([]int, n)
	if r.cfg.Header {
		for j, c := range cols {
			widths[j] = len(titles[c])
		}
	}

	// Pass 1: measure raw column widths with zero ANSI string allocations.
	var (
		hasBar    = r.cfg.Bars
		hasHeat   = r.cfg.Heat
		hasCommit = r.cfg.Commits
		heatCache []string
		heatW     []int
		commCache []string
		commW     []int
	)
	if hasHeat {
		heatCache = make([]string, len(rows))
		heatW = make([]int, len(rows))
	}
	if hasCommit {
		commCache = make([]string, len(rows))
		commW = make([]int, len(rows))
	}

	for i, row := range rows {
		e := row.E
		if e == nil {
			continue
		}
		for j, c := range cols {
			var wd int
			switch c {
			case colInode:
				wd = u64Digits(e.Sys.Inode)
			case colPerms:
				if r.cfg.Octal {
					wd = 4
				} else {
					wd = 10
				}
			case colLinks:
				wd = u64Digits(e.Sys.Nlink)
			case colUser:
				wd = plainWidth(e.Sys.Owner)
			case colGroup:
				wd = plainWidth(e.Sys.Group)
			case colSize:
				wd = r.sizeWidth(e)
			case colTime:
				txt, _ := r.whenPlain(e.ModTime)
				wd = len(txt)
			case colBar:
				wd = 13 // 12 bar cells + ▏
			case colHeat:
				s := r.heat(e)
				heatCache[i] = s
				wd = width(s)
				heatW[i] = wd
			case colGit:
				wd = 2
			case colCommit:
				s := r.commit(e)
				commCache[i] = s
				wd = width(s)
				commW[i] = wd
			}
			if wd > widths[j] {
				widths[j] = wd
			}
		}
	}
	_ = hasBar

	const gap = "  "
	bf := newByteFlusher(w)
	if r.cfg.Header {
		st := r.fg[theme.Muted].Underline()
		for j, c := range cols {
			t := titles[c]
			pad := widths[j] - len(t)
			if colRight[c] {
				bf.buf = appendSpaces(bf.buf, pad)
				bf.buf = st.AppendStyled(bf.buf, t)
			} else {
				bf.buf = st.AppendStyled(bf.buf, t)
				bf.buf = appendSpaces(bf.buf, pad)
			}
			bf.buf = append(bf.buf, gap...)
		}
		bf.buf = st.AppendStyled(bf.buf, "Name")
		bf.buf = append(bf.buf, '\n')
	}

	indent := len(gap) * n
	for _, x := range widths {
		indent += x
	}

	var numScratch [24]byte
	for i, row := range rows {
		e := row.E
		if e == nil {
			bf.buf = appendSpaces(bf.buf, indent)
			bf.buf = r.faint.AppendStyled(bf.buf, row.Prefix)
			bf.buf = append(bf.buf, r.errText(row.Err)...)
			bf.buf = append(bf.buf, '\n')
			bf.flushIfFull()
			continue
		}
		for j, c := range cols {
			switch c {
			case colInode:
				s := strconv.AppendUint(numScratch[:0], e.Sys.Inode, 10)
				bf.buf = appendSpaces(bf.buf, widths[j]-len(s))
				bf.buf = r.fg[theme.Purple].AppendStyled(bf.buf, string(s))
			case colPerms:
				if r.cfg.Octal {
					bf.buf = r.fg[theme.Purple].AppendStyled(bf.buf, octal(e.Mode))
					bf.buf = appendSpaces(bf.buf, widths[j]-4)
				} else {
					bf.buf = r.appendPerms(bf.buf, e)
					bf.buf = appendSpaces(bf.buf, widths[j]-10)
				}
			case colLinks:
				s := strconv.AppendUint(numScratch[:0], e.Sys.Nlink, 10)
				bf.buf = appendSpaces(bf.buf, widths[j]-len(s))
				bf.buf = r.fg[theme.Subtle].AppendStyled(bf.buf, string(s))
			case colUser:
				bf.buf = r.userStyle(e).AppendStyled(bf.buf, e.Sys.Owner)
				bf.buf = appendSpaces(bf.buf, widths[j]-plainWidth(e.Sys.Owner))
			case colGroup:
				bf.buf = r.groupStyle(e).AppendStyled(bf.buf, e.Sys.Group)
				bf.buf = appendSpaces(bf.buf, widths[j]-plainWidth(e.Sys.Group))
			case colSize:
				bf.buf = appendSpaces(bf.buf, widths[j]-r.sizeWidth(e))
				bf.buf = r.appendSize(bf.buf, e)
			case colTime:
				txt, st := r.whenPlain(e.ModTime)
				bf.buf = appendSpaces(bf.buf, widths[j]-len(txt))
				bf.buf = st.AppendStyled(bf.buf, txt)
			case colBar:
				bf.buf = append(bf.buf, r.bar(e)...)
				bf.buf = appendSpaces(bf.buf, widths[j]-13)
			case colHeat:
				bf.buf = append(bf.buf, heatCache[i]...)
				bf.buf = appendSpaces(bf.buf, widths[j]-heatW[i])
			case colGit:
				bf.buf = r.appendGitLong(bf.buf, e.Git)
				bf.buf = appendSpaces(bf.buf, widths[j]-2)
			case colCommit:
				bf.buf = append(bf.buf, commCache[i]...)
				bf.buf = appendSpaces(bf.buf, widths[j]-commW[i])
			}
			bf.buf = append(bf.buf, gap...)
		}
		if r.cfg.Peek {
			bf.buf = append(bf.buf, r.withPeek(names[i], nameW, e)...)
		} else {
			if row.Prefix != "" {
				bf.buf = r.faint.AppendStyled(bf.buf, row.Prefix)
			}
			bf.buf = r.appendName(bf.buf, e, true)
		}
		bf.buf = append(bf.buf, '\n')
		bf.flushIfFull()
	}
	bf.flush()
}
