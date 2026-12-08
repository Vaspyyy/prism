package tui

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/fsx"
	"github.com/Vaspyyy/prism/tools/glint/internal/img"
	"github.com/Vaspyyy/prism/tools/glint/internal/peek"
	"github.com/Vaspyyy/prism/tools/glint/internal/project"
	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
	"github.com/Vaspyyy/prism/tools/glint/internal/render"
	"github.com/Vaspyyy/prism/tools/glint/internal/textw"
	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
)

// preview builds the right-hand pane lines for e, w×h cells.
func (m *model) preview(e *fsx.Entry, w, h int) []string {
	return m.previewPane(e, w, h).lines
}

// previewPane builds the right-hand pane for e, w×h cells, including an
// optional kitty graphics placement when the terminal supports it.
func (m *model) previewPane(e *fsx.Entry, w, h int) previewData {
	p, r := m.p, m.r
	faint := p.Fg(theme.Faint)
	lines := []string{r.Name(e, true)}

	meta := []string{}
	if !e.IsDir {
		meta = append(meta, humanBytes(e.Size))
	}
	meta = append(meta, e.Mode.String(), relTime(m.now, e.ModTime))
	pk := peek.Of(e)
	line2 := faint.Render(strings.Join(meta, " · "))
	if pk != nil {
		line2 += faint.Render(" · ") + r.PeekText(pk)
	}
	lines = append(lines, line2, faint.Render(strings.Repeat("─", w)))
	headerRows := len(lines)
	body := h - headerRows

	add := func(ls []string) previewData {
		for _, l := range ls {
			if len(lines) >= h {
				break
			}
			lines = append(lines, textw.Truncate(l, w))
		}
		return previewData{lines: lines}
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(e.Name), "."))
	switch {
	case e.Broken:
		return add([]string{p.Fg(theme.Red).Render("broken link → " + e.Target)})
	case e.IsDir:
		return add(m.dirPreview(e, w, body))
	case !e.Mode.IsRegular() && !e.IsLink, e.IsLink && !regfile.Is(e.Path):
		return previewData{lines: lines} // a pipe or a device, also behind a link, whatever it's called: nothing to read
	case img.Supported(ext):
		if m.hasKitty && body > 1 {
			if pngPath, tw, th, err := img.ThumbFile(e.Path, max(w*12, body*24)); err == nil && pngPath != "" {
				c, rr := img.CellsForDims(tw, th, w, body, img.CellAspect())
				if seq := img.KittyFile(pngPath, c, rr); seq != "" {
					return previewData{lines: lines, kittySeq: seq, kittyRow: headerRows}
				}
			}
		}
		im, err := img.Thumb(e.Path, max(w, h*2))
		if err != nil {
			return add([]string{p.Fg(theme.Red).Render(err.Error())})
		}
		return add(img.HalfBlocks(im, w, body))
	case ext == "zip" || ext == "jar" || ext == "apk" || ext == "whl" || ext == "epub":
		return add(zipList(e.Path, body))
	case ext == "tar" || ext == "tgz" || strings.HasSuffix(strings.ToLower(e.Name), ".tar.gz"):
		return add(tarList(e.Path, ext != "tar", body))
	case !e.Mode.IsRegular():
		return previewData{lines: lines}
	}
	return add(m.textPreview(e, ext, w, body))
}

func (m *model) dirPreview(e *fsx.Entry, w, h int) []string {
	var out []string
	if info := project.Detect(e.Path, nil); info != nil {
		out = append(out, m.r.PeekText(&fsx.Peek{Glyph: info.Glyph, Text: info.Label(), Color: info.Color}), "")
	}
	kids, err := fsx.ReadDir(e.Path, fsx.Options{Hidden: btoi(m.hidden)})
	if err != nil {
		return append(out, m.p.Fg(theme.Red).Render("⚠ "+render.ErrMessage(err)))
	}
	if len(kids) == 0 {
		return append(out, m.p.Fg(theme.Faint).Italic().Render("∅ empty"))
	}
	fsx.Sort(kids, m.sortKey, m.reverse, "first")
	room := h - len(out)
	for i, k := range kids {
		if i == room-1 && len(kids) > room {
			out = append(out, m.p.Fg(theme.Faint).Render(fmt.Sprintf("… %d more", len(kids)-i)))
			break
		}
		out = append(out, m.r.Name(k, false))
	}
	return out
}

func (m *model) textPreview(e *fsx.Entry, ext string, w, h int) []string {
	f, err := regfile.Open(e.Path)
	if err != nil {
		return []string{m.p.Fg(theme.Red).Render("⚠ " + render.ErrMessage(err))}
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 256<<10))
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return hexdump(m.p, data, h)
	}
	// Extract only the first h lines instead of splitting the entire 256 KiB buffer.
	raw := make([]string, 0, max(1, h))
	rem := string(data)
	for len(raw) < h {
		line, rest, found := strings.Cut(rem, "\n")
		line = strings.TrimRight(line, "\r")
		if strings.ContainsRune(line, '\t') {
			line = strings.ReplaceAll(line, "\t", "    ")
		}
		raw = append(raw, line)
		if !found {
			break
		}
		rem = rest
	}
	var styled []string
	key := ext
	if key == "" {
		key = strings.ToLower(e.Name)
	}
	if ext == "md" || ext == "markdown" {
		styled = markdown(m.p, raw)
	} else if l, ok := langByExt[key]; ok || bytes.HasPrefix(data, []byte("#!")) {
		if !ok {
			l = hash
		}
		hl := newHL(m.p, l)
		for _, line := range raw {
			styled = append(styled, hl.line(line))
		}
	} else {
		for _, line := range raw {
			styled = append(styled, m.p.Fg(theme.Text).Render(line))
		}
	}
	gutter := len(fmt.Sprint(len(raw)))
	num := m.p.Fg(theme.Faint)
	for i := range styled {
		styled[i] = num.Render(fmt.Sprintf("%*d ", gutter, i+1)) + styled[i]
	}
	return styled
}

func hexdump(p *theme.Painter, data []byte, h int) []string {
	off, hx, asc := p.Fg(theme.Faint), p.Fg(theme.Blue), p.Fg(theme.Subtle)
	var out []string
	for i := 0; i < len(data) && len(out) < h; i += 16 {
		chunk := data[i:min(i+16, len(data))]
		var hs, as strings.Builder
		for j, c := range chunk {
			if j == 8 {
				hs.WriteByte(' ')
			}
			fmt.Fprintf(&hs, "%02x ", c)
			if c >= 32 && c < 127 {
				as.WriteByte(c)
			} else {
				as.WriteByte('.')
			}
		}
		out = append(out, off.Render(fmt.Sprintf("%06x  ", i))+hx.Render(fmt.Sprintf("%-49s", hs.String()))+asc.Render(as.String()))
	}
	return out
}

func zipList(path string, h int) []string {
	f, err := regfile.Open(path)
	if err != nil {
		return []string{err.Error()}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return []string{err.Error()}
	}
	r, err := zip.NewReader(f, st.Size())
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for i, f := range r.File {
		if i >= h {
			out = append(out, fmt.Sprintf("… %d more", len(r.File)-i))
			break
		}
		out = append(out, fmt.Sprintf("%8s  %s", humanBytes(int64(f.UncompressedSize64)), f.Name))
	}
	return out
}

func tarList(path string, gz bool, h int) []string {
	f, err := regfile.Open(path)
	if err != nil {
		return []string{err.Error()}
	}
	defer f.Close()
	var rd io.Reader = f
	if gz {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return []string{err.Error()}
		}
		defer zr.Close()
		rd = zr
	}
	var hdr [512]byte
	var out []string
	var nextName string
	for len(out) < h {
		if _, err := io.ReadFull(rd, hdr[:]); err != nil {
			break
		}
		allZero := true
		for _, b := range hdr {
			if b != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			break
		}
		size, ok := parseTarSize(hdr[124:136])
		if !ok || size < 0 {
			break
		}
		typeflag := hdr[156]
		pad := (size + 511) &^ 511
		if typeflag == 'L' && size > 0 && size <= 64<<10 { // GNU longname
			buf := make([]byte, size)
			if _, err := io.ReadFull(rd, buf); err != nil {
				break
			}
			nextName = strings.TrimRight(string(buf), "\x00")
			if rem := pad - size; rem > 0 {
				if _, err := io.CopyN(io.Discard, rd, rem); err != nil {
					break
				}
			}
			continue
		}
		if typeflag == 'x' || typeflag == 'g' { // PAX extended header
			if typeflag == 'x' && size > 0 && size <= 64<<10 {
				buf := make([]byte, size)
				if _, err := io.ReadFull(rd, buf); err != nil {
					break
				}
				if p := parsePAXPath(buf); p != "" {
					nextName = p
				}
				if rem := pad - size; rem > 0 {
					if _, err := io.CopyN(io.Discard, rd, rem); err != nil {
						break
					}
				}
				continue
			}
			if _, err := io.CopyN(io.Discard, rd, pad); err != nil {
				break
			}
			continue
		}
		name := nextName
		nextName = ""
		if name == "" {
			name = cstring(hdr[0:100])
			if prefix := cstring(hdr[345:500]); prefix != "" {
				name = prefix + "/" + name
			}
		}
		out = append(out, fmt.Sprintf("%8s  %s", humanBytes(size), name))
		if pad > 0 {
			if _, err := io.CopyN(io.Discard, rd, pad); err != nil {
				break
			}
		}
	}
	return out
}

func cstring(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func parseTarSize(b []byte) (int64, bool) {
	if len(b) > 0 && b[0]&0x80 != 0 { // GNU base-256
		var n int64
		for _, c := range b[1:] {
			n = (n << 8) | int64(c)
		}
		return n, true
	}
	s := strings.Trim(cstring(b), " \x00")
	if s == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(s, 8, 64)
	return n, err == nil
}

func parsePAXPath(b []byte) string {
	for len(b) > 0 {
		sp := bytes.IndexByte(b, ' ')
		if sp <= 0 {
			break
		}
		n, err := strconv.Atoi(string(b[:sp]))
		if err != nil || n <= sp+1 || n > len(b) {
			break
		}
		rec := string(b[sp+1 : n])
		rec = strings.TrimSuffix(rec, "\n")
		if p, ok := strings.CutPrefix(rec, "path="); ok {
			return p
		}
		b = b[n:]
	}
	return ""
}
