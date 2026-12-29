package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Vaspyyy/prism/outline"
	"github.com/Vaspyyy/prism/ref"
	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
)

type sliceRequest struct {
	ref.Ref
	prior string
}

// SliceOptions selects a single source for the whole batch. The default
// is the working tree, which needs no Git process.
type SliceOptions struct {
	Budget int
	Stamp  bool
	Staged bool
	Rev    string
}

// Slice prints numbered excerpts. Keep the budget global and read each
// named path once, even for nonadjacent refs.
func Slice(out, errOut io.Writer, args []string, opts SliceOptions) int {
	budget, stamp := opts.Budget, opts.Stamp
	byPath := make(map[string][]sliceRequest)
	var paths []string
	seen := make(map[[2]string]bool)
	spelling := make(map[string]string)
	for _, arg := range args {
		key, prior := arg, ""
		if stamp {
			if i := strings.LastIndexByte(arg, '~'); i >= 0 && len(arg)-i-1 == 16 {
				if _, err := hex.DecodeString(arg[i+1:]); err == nil {
					key, prior = arg[:i], strings.ToLower(arg[i+1:])
				}
			}
		}
		r := sliceRequest{ref.Parse(key, nil), prior}
		if r.Path == "" || (r.Line == 0 && r.Name == "") {
			fmt.Fprintf(errOut, "glint: %q: expected file:Name, file:line or file:start-end\n", arg)
			return 2
		}
		// Share a read across spellings without changing the first ref's
		// output. Only collapse .. in Git paths. On disk it can cross a link.
		path := r.Path
		if opts.Staged || opts.Rev != "" {
			path = sliceGitPath(path)
		} else {
			for strings.HasPrefix(path, "./") && !strings.HasPrefix(path, ".//") {
				path = path[2:]
			}
		}
		if first, ok := spelling[path]; ok {
			r.Path = first
		} else {
			spelling[path] = r.Path
		}
		id := [2]string{r.String(), prior}
		if seen[id] {
			continue
		}
		seen[id] = true
		if byPath[r.Path] == nil {
			paths = append(paths, r.Path)
		}
		byPath[r.Path] = append(byPath[r.Path], r)
	}
	read, source := sliceData, ""
	if opts.Staged || opts.Rev != "" {
		snapshot, err := openGitSource(paths, opts.Rev)
		if err != nil {
			fmt.Fprintf(errOut, "glint: %v\n", err)
			return 2
		}
		read, source = snapshot.read, snapshot.label
	}
	remaining, status := len(seen), 0
	for _, path := range paths {
		if budget == 0 {
			break
		}
		refs := byPath[path]
		data, err := read(path)
		if err != nil {
			fmt.Fprintf(errOut, "glint: %q: %s\n", path, errMsg(err))
			status = 2
			remaining -= len(refs)
			continue
		}
		// offsets[i-1]:offsets[i] includes the line terminator when it
		// exists. Stamps cover exact source bytes, even on CRLF files.
		offsets := []int{0}
		for i, b := range data {
			if b == '\n' && i+1 < len(data) {
				offsets = append(offsets, i+1)
			}
		}
		offsets = append(offsets, len(data))
		// Explicit ranges need no parse. For other refs resolve against the
		// full outline so the 150-symbol display limit never changes ordinals.
		var targets []ref.Target
		var names []ref.Ref
		parsed, tooMany := false, false
		shown := make(map[int]bool)
		for _, r := range refs {
			if budget == 0 {
				break
			}
			if !parsed && r.End == 0 {
				syms := outline.Parse(path, data, wholeFile+1)
				tooMany = len(syms) > wholeFile
				if tooMany {
					syms = nil
				}
				targets = ref.Targets(path, syms)
				names = ref.Refs(targets)
				parsed = true
			}
			share := max(1, budget/remaining)
			remaining--
			if tooMany && r.Line == 0 {
				fmt.Fprintf(errOut, "glint: %q: over %d definitions, use a line range\n", path, wholeFile)
				status = 2
				continue
			}
			lo, hi, label, err := sliceRange(r.Ref, len(offsets)-1, targets, names)
			if err != nil {
				fmt.Fprintf(errOut, "glint: %q: %v\n", r.String(), err)
				status = 2
				continue
			}
			if source != "" {
				fmt.Fprintln(out, source)
				source = ""
			}
			suffix := ""
			if stamp {
				// This short content tag is a change hint, never a proof of
				// authenticity, caller stability, or a passing test.
				sum := sha256.Sum256(data[offsets[lo-1]:offsets[hi]])
				tag := hex.EncodeToString(sum[:8])
				suffix = " " + quote(r.String()+"~"+tag)
				if r.prior == tag {
					// The caller already has this tag. Retain the location when
					// a symbol could have moved or a batch needs disambiguation.
					if len(seen) == 1 && r.End > 0 {
						fmt.Fprintln(out, "unchanged")
					} else {
						where := fmt.Sprintf("unchanged %s:%d-%d", quote(path), lo, hi)
						if label != "" {
							where += " " + label
						}
						fmt.Fprintln(out, printable(where, 1024))
					}
					continue
				}
				if r.prior != "" {
					suffix = " changed" + suffix
				}
			}
			// Center a location on the reported line. Named symbols and
			// explicit ranges start at the requested definition or first line.
			share = min(share, hi-lo+1)
			start := lo
			if r.Line > 0 && r.End == 0 {
				start = max(lo, min(r.Line-share/2, hi-share+1))
			}
			end, count := start+share-1, 0
			for i := start; i <= end; i++ {
				if shown[i] {
					count++
					// Already printed lines do not cost a slot in this excerpt.
					end = min(hi, end+1)
				}
			}
			header := fmt.Sprintf("%s:%d-%d", quote(path), start, end)
			if stamp {
				// The reusable ref already gives the path. Explicit ranges
				// also contain both endpoints unless the budget clipped them.
				header = fmt.Sprintf("L%d-%d", start, end)
				if r.End > 0 && start == lo && end == hi {
					header = ""
				}
			}
			if label != "" && (!stamp || r.Line > 0 || r.Name != label) {
				header += " " + label
			}
			if start != lo || end != hi {
				header += fmt.Sprintf(" (partial %d-%d)", lo, hi)
			}
			if count > 0 {
				header += fmt.Sprintf(" (already shown: %d)", count)
			}
			fmt.Fprintln(out, printable(strings.TrimPrefix(header+suffix, " "), 1024))
			for i := start; i <= end; i++ {
				if !shown[i] {
					line := bytes.TrimSuffix(data[offsets[i-1]:offsets[i]], []byte("\n"))
					fmt.Fprintf(out, "%d %s\n", i, printable(strings.TrimSuffix(string(line), "\r"), 320))
					shown[i] = true
					budget--
				}
			}
		}
	}
	if remaining > 0 {
		fmt.Fprintf(out, "… refs omitted: %d (source line budget)\n", remaining)
	}
	return status
}

func sliceData(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file, no symlinks")
	}
	if info.Size() > outline.MaxSize {
		return nil, fmt.Errorf("file exceeds %d bytes", outline.MaxSize)
	}
	data, err := regfile.Read(path, outline.MaxSize+1)
	if err != nil {
		return nil, err
	}
	return sliceText(data)
}

func sliceText(data []byte) ([]byte, error) {
	if len(data) > outline.MaxSize || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, fmt.Errorf("expected UTF-8 text up to %d bytes without NUL", outline.MaxSize)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("empty file")
	}
	return data, nil
}

func sliceRange(r ref.Ref, n int, targets []ref.Target, names []ref.Ref) (int, int, string, error) {
	if r.Line > n || r.End > n {
		return 0, 0, "", fmt.Errorf("outside file (%d lines)", n)
	}
	if r.End > 0 {
		return r.Line, r.End, "", nil
	}
	matches := ref.Match(r, targets, nil)
	switch len(matches) {
	case 0:
		if r.Line > 0 {
			return max(1, r.Line-3), min(n, r.Line+3), "", nil
		}
		return 0, 0, "", fmt.Errorf("no matching symbol in the selected file")
	case 1:
		i := matches[0]
		t := targets[i]
		r := names[i]
		r.Path = ""
		return t.Line, min(n, max(t.Line, t.End)), r.String(), nil
	default:
		var options []string
		for _, i := range matches[:min(6, len(matches))] {
			options = append(options, strconv.Quote(names[i].String()))
		}
		if len(matches) > len(options) {
			options = append(options, fmt.Sprintf("+%d more", len(matches)-len(options)))
		}
		return 0, 0, "", fmt.Errorf("ambiguous, choose %s", strings.Join(options, ", "))
	}
}

// Source lines are untrusted terminal data. Preserve indentation but never
// replay embedded escapes, bidi controls or very long minified lines.
func printable(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		if limit == 0 {
			b.WriteString("… [clipped]")
			break
		}
		if r == '\t' || unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		}
		limit--
	}
	return b.String()
}
