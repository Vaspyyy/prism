// Package peek describes what's inside files and folders in a few words.
package peek

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Vaspyyy/prism/tools/glint/internal/fsx"
	"github.com/Vaspyyy/prism/tools/glint/internal/img"
	"github.com/Vaspyyy/prism/tools/glint/internal/project"
	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
)

// Compute fills e.Peek for every entry, in parallel.
func Compute(es []*fsx.Entry) {
	fsx.ParallelMin(len(es), 4, func(i int) {
		if es[i].Peek == nil {
			es[i].Peek = Of(es[i])
		}
	})
}

func plain(text string) *fsx.Peek { return &fsx.Peek{Text: text, Color: theme.Muted} }

func Of(e *fsx.Entry) *fsx.Peek {
	switch {
	case e.Broken:
		return &fsx.Peek{Text: "broken link", Color: theme.Red}
	case e.Name == "." || e.Name == "..":
		return nil
	case e.IsDir:
		return dir(e)
	case !e.Mode.IsRegular() && !e.IsLink:
		return nil
	case e.IsLink && !regfile.Is(e.Path):
		return nil // a link to a pipe or a device: nothing to read, and reading it may never return
	case e.Size == 0:
		return plain("empty")
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(e.Name), "."))
	lower := strings.ToLower(e.Name)
	switch {
	case img.Supported(ext):
		if w, h, err := img.Dimensions(e.Path); err == nil {
			return &fsx.Peek{Text: fmt.Sprintf("%d×%d", w, h), Color: theme.Pink}
		}
	case media[ext]:
		if s := probe(e.Path); s != "" {
			return &fsx.Peek{Text: s, Color: theme.Purple}
		}
	case ext == "zip" || ext == "jar" || ext == "apk" || ext == "whl" || ext == "docx" || ext == "xlsx" || ext == "epub":
		if n, err := zipCount(e.Path); err == nil {
			return &fsx.Peek{Text: plural(n, "file"), Color: theme.Red}
		}
	case ext == "tar" || ext == "tgz" || strings.HasSuffix(lower, ".tar.gz"):
		if n, err := tarCount(e.Path, ext != "tar"); err == nil {
			return &fsx.Peek{Text: plural(n, "file"), Color: theme.Red}
		}
	case ext == "pdf":
		if n := pdfPages(e.Path); n > 0 {
			return &fsx.Peek{Text: plural(n, "page"), Color: theme.Red}
		}
	}
	return content(e)
}

var media = map[string]bool{"mp3": true, "flac": true, "wav": true, "ogg": true, "m4a": true, "opus": true, "aac": true,
	"mp4": true, "mkv": true, "webm": true, "mov": true, "avi": true, "m4v": true, "wmv": true, "flv": true}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func dir(e *fsx.Entry) *fsx.Peek {
	names, err := project.Names(e.Path)
	if err != nil {
		return &fsx.Peek{Text: "no access", Color: theme.Red}
	}
	if p := project.Detect(e.Path, names); p != nil {
		return &fsx.Peek{Glyph: p.Glyph, Text: p.Label(), Color: p.Color}
	}
	if len(names) == 0 {
		return plain("empty")
	}
	return plain(plural(len(names), "item"))
}

const sniffSize = 8 << 10

var readBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 64<<10)
		return &b
	},
}

// content inspects e in a single streaming pass with a pooled 64 KiB buffer:
// no seek, no second read, no per-file buffer allocation.
func content(e *fsx.Entry) *fsx.Peek {
	bp := readBufPool.Get().(*[]byte)
	buf := *bp
	defer readBufPool.Put(bp)

	var (
		first   = true
		isELF   bool
		elfPeek *fsx.Peek
		isBin   bool
		tooBig  bool
		shebang string
		lines   int
		last    byte
		anyByte bool
	)

	_, err := regfile.Stream(e.Path, buf, func(chunk []byte) bool {
		if first {
			first = false
			if bytes.HasPrefix(chunk, []byte("\x7fELF")) {
				isELF = true
				elfPeek = parseELF(chunk, e.Path)
				return false
			}
			head := chunk[:min(len(chunk), sniffSize)]
			if bytes.IndexByte(head, 0) >= 0 {
				isBin = true
				return false
			}
			if e.Size > 64<<20 {
				tooBig = true
				return false
			}
			if bytes.HasPrefix(head, []byte("#!")) {
				sb, _, _ := bytes.Cut(head[2:], []byte("\n"))
				fields := strings.Fields(string(sb))
				if len(fields) > 0 {
					interp := filepath.Base(fields[0])
					if interp == "env" && len(fields) > 1 {
						interp = fields[len(fields)-1]
					}
					shebang = interp
				}
			}
		}
		anyByte = true
		lines += bytes.Count(chunk, []byte{'\n'})
		last = chunk[len(chunk)-1]
		return true
	})
	if err != nil {
		return &fsx.Peek{Text: "no access", Color: theme.Red}
	}
	if isELF {
		return elfPeek
	}
	if isBin {
		return plain("binary")
	}
	if tooBig {
		return plain("text")
	}
	if !anyByte || last != '\n' {
		lines++
	}
	text := plural(lines, "line")
	if shebang != "" {
		text = shebang + " script · " + text
	}
	return plain(text)
}

// zipCount is how many files a zip archive holds.
func zipCount(path string) (int, error) {
	f, err := regfile.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	r, err := zip.NewReader(f, st.Size())
	if err != nil {
		return 0, err
	}
	return len(r.File), nil
}

// elfInfo reads just the ELF header + program headers (no debug/elf or
// debug/dwarf import, avoiding ~515 KiB of startup init allocations).
func elfInfo(path string) *fsx.Peek {
	bp := readBufPool.Get().(*[]byte)
	defer readBufPool.Put(bp)
	data, err := regfile.ReadInto(path, (*bp)[:0], 64<<10)
	if err != nil {
		return plain("ELF binary")
	}
	return parseELF(data, path)
}

func parseELF(data []byte, path string) *fsx.Peek {
	if len(data) < 52 || !bytes.HasPrefix(data, []byte("\x7fELF")) {
		return plain("ELF binary")
	}
	class := data[4] // 1 = 32-bit, 2 = 64-bit
	var bo binary.ByteOrder
	switch data[5] {
	case 1:
		bo = binary.LittleEndian
	case 2:
		bo = binary.BigEndian
	default:
		return plain("ELF binary")
	}

	eType := bo.Uint16(data[16:18])
	eMachine := bo.Uint16(data[18:20])

	var phoff uint64
	var phentsize, phnum uint16
	switch class {
	case 1: // ELF32
		phoff = uint64(bo.Uint32(data[28:32]))
		phentsize = bo.Uint16(data[42:44])
		phnum = bo.Uint16(data[44:46])
	case 2: // ELF64
		if len(data) < 64 {
			return plain("ELF binary")
		}
		phoff = bo.Uint64(data[32:40])
		phentsize = bo.Uint16(data[54:56])
		phnum = bo.Uint16(data[56:58])
	default:
		return plain("ELF binary")
	}

	// PT_INTERP (p_type == 3) tells us whether the binary has a dynamic interpreter.
	hasInterp := false
	if phnum > 0 && phentsize >= 4 {
		phEnd := phoff + uint64(phnum)*uint64(phentsize)
		if phEnd <= uint64(len(data)) {
			for i := range int(phnum) {
				off := int(phoff) + i*int(phentsize)
				if bo.Uint32(data[off:off+4]) == 3 { // PT_INTERP
					hasInterp = true
					break
				}
			}
		} else if path != "" && phEnd < 1<<20 {
			// Rare: program headers past 64 KiB
			if full, err := regfile.Read(path, int64(phEnd)); err == nil && uint64(len(full)) >= phEnd {
				for i := range int(phnum) {
					off := int(phoff) + i*int(phentsize)
					if bo.Uint32(full[off:off+4]) == 3 {
						hasInterp = true
						break
					}
				}
			}
		}
	}

	kind := "binary"
	switch eType {
	case 3: // ET_DYN
		kind = "executable"
		if !hasInterp {
			kind = "shared lib"
		}
	case 2: // ET_EXEC
		kind = "executable"
	case 1: // ET_REL
		kind = "object"
	}
	arch := elfMachineName(eMachine)
	static := ""
	if kind == "executable" && !hasInterp {
		static = " · static"
	}
	return &fsx.Peek{Text: "ELF " + arch + " " + kind + static, Color: theme.Green}
}

func elfMachineName(m uint16) string {
	switch m {
	case 3:
		return "386"
	case 8:
		return "mips"
	case 20:
		return "ppc"
	case 21:
		return "ppc64"
	case 22:
		return "s390"
	case 40:
		return "arm"
	case 62:
		return "x86_64"
	case 183:
		return "aarch64"
	case 243:
		return "riscv"
	case 247:
		return "bpf"
	case 258:
		return "loongarch"
	default:
		return fmt.Sprintf("machine(%d)", m)
	}
}

func tarCount(path string, gz bool) (int, error) {
	f, err := regfile.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if st, _ := f.Stat(); st != nil && st.Size() > 512<<20 {
		return 0, fmt.Errorf("too big")
	}
	var r io.Reader = f
	if gz {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return 0, err
		}
		defer zr.Close()
		r = zr
	}
	var hdr [512]byte
	n := 0
	for {
		_, err := io.ReadFull(r, hdr[:])
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		allZero := true
		for _, b := range hdr {
			if b != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			return n, nil
		}
		size, ok := parseTarSize(hdr[124:136])
		if !ok || size < 0 {
			return n, errors.New("bad tar header")
		}
		tf := hdr[156]
		if tf != '5' && tf != 'x' && tf != 'g' && tf != 'L' && tf != 'K' {
			n++
		}
		if pad := (size + 511) &^ 511; pad > 0 {
			if _, err := io.CopyN(io.Discard, r, pad); err != nil {
				return n, err
			}
		}
	}
}

func parseTarSize(b []byte) (int64, bool) {
	if len(b) > 0 && b[0]&0x80 != 0 {
		var n int64
		for _, c := range b[1:] {
			n = (n << 8) | int64(c)
		}
		return n, true
	}
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(s, 8, 64)
	return n, err == nil
}

var pageRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`/Type\s*/Page[^s]`)
})

func pdfPages(path string) int {
	b, err := regfile.Read(path, 32<<20)
	if err != nil {
		return 0
	}
	return len(pageRe().FindAllIndex(b, -1))
}

var (
	ffprobeOnce sync.Once
	ffprobePath string
	probeLimit  = 3 * time.Second // how long ffprobe gets (a variable for the tests)
)

// probe asks ffprobe (if installed) for duration and video resolution.
func probe(path string) string {
	ffprobeOnce.Do(func() { ffprobePath, _ = exec.LookPath("ffprobe") })
	if ffprobePath == "" {
		return ""
	}
	// ffprobe opens the path itself: it gets a few seconds, not for ever,
	// and neither does what it started (a wrapper script's ffprobe keeps
	// the output open)
	ctx, cancel := context.WithTimeout(context.Background(), probeLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffprobePath, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height:format=duration", "-of", "default=nw=1", path)
	cmd.WaitDelay = probeLimit / 6
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "" // ErrWaitDelay: it ended well and said it all, and something it started is still there
	}
	var w, h string
	var dur float64
	for _, line := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "width":
			w = v
		case "height":
			h = v
		case "duration":
			dur, _ = strconv.ParseFloat(v, 64)
		}
	}
	var parts []string
	if dur > 0 {
		parts = append(parts, Duration(dur))
	}
	if w != "" && h != "" {
		parts = append(parts, w+"×"+h)
	}
	return strings.Join(parts, " · ")
}

func Duration(sec float64) string {
	s := int(sec + 0.5)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
