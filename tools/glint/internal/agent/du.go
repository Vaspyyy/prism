package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/tools/glint/internal/walk"
)

// folders whose contents a build or package manager can recreate
var regenerable = map[string]bool{"target": true, "node_modules": true, ".godot": true, "build": true, "dist": true,
	"__pycache__": true, ".gradle": true, ".next": true, ".nuxt": true, ".cache": true, "cargo-target": true,
	".venv": true, "venv": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true, ".tox": true,
	".parcel-cache": true, ".turbo": true, "out": false, ".kotlin": true, "obj": true, ".import": true}

// DiskUsage prints where the space goes under each path: every top-level
// entry with its share, and for the biggest ones their biggest children.
// Unlike the tree view this counts everything, ignored files included,
// because that's what's actually on disk.
func DiskUsage(w io.Writer, paths []string, opt Options) int {
	status := 0
	for i, p := range paths {
		if i > 0 {
			fmt.Fprintln(w)
		}
		if err := diskUsage(w, p, opt); err != nil {
			fmt.Fprintf(w, "error: %s: %s\n", p, errMsg(err))
			status = 2
		}
	}
	return status
}

func diskUsage(w io.Writer, dir string, opt Options) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(abs); err == nil && !st.IsDir() {
		b, _, _ := onDisk(st)
		fmt.Fprintf(w, "%s — %s on disk (%s apparent)\n", abs, human(b), human(st.Size()))
		return nil
	}

	var ignoreFn func(string) bool
	if len(opt.Ignore) > 0 {
		ignoreFn = func(name string) bool {
			return ignoredByGlob([]string{name}, opt.Ignore)
		}
	}
	list, err := walk.DiskUsage(abs, walk.DUOptions{
		RegenDirs: regenerable,
		SnapMin:   snapMin,
		TrackKids: true,
		Ignore:    ignoreFn,
	})
	if err != nil {
		return err
	}
	walk.SortTops(list)

	var total, regen int64
	files := 0
	for _, u := range list {
		total += u.Size
		regen += u.Regen
		files += u.Files
	}
	pct := func(part, whole int64) string {
		if whole == 0 {
			return "0%"
		}
		v := float64(part) / float64(whole) * 100
		if v < 1 {
			return "<1%"
		}
		return fmt.Sprintf("%.0f%%", v)
	}

	fmt.Fprintf(w, "%s — %s on disk in %s %s (like du: allocated blocks, hardlinks counted once, ignored files included)\n", abs, human(total), count(files), plural(files, "file"))
	if regen > 0 {
		fmt.Fprintf(w, "regenerable build output and caches (target/, node_modules/, .godot/, build/, dist/, __pycache__/, ...): %s = %s of the total\n", human(regen), pct(regen, total))
	}
	// what changed since the last run; -I measures something else, so it
	// neither compares nor saves
	if len(opt.Ignore) == 0 {
		cur := &snapshot{Version: 1, Root: abs, Time: time.Now(), Total: total, Sizes: map[string]int64{}}
		for _, u := range list {
			for k, v := range u.Big {
				cur.Sizes[k] = v
			}
			key := u.Name
			if u.IsDir {
				key += "/"
			}
			cur.Sizes[key] = u.Size
		}
		prev, tooYoung := pickSnap(abs, opt.Since, cur.Time)
		printDiff(w, prev, tooYoung, cur, opt.SinceRaw)
		saveSnap(cur)
	}
	fmt.Fprintln(w)
	shownN := min(len(list), 25)
	for i, u := range list[:shownN] {
		name := quote(u.Name)
		if u.IsDir {
			name += "/"
		}
		line := fmt.Sprintf("%s %s %s", human(u.Size), pct(u.Size, total), name)
		if u.IsDir {
			line += fmt.Sprintf(" (%s %s", count(u.Files), plural(u.Files, "file"))
			if u.Regen > 0 && u.Regen*10 >= u.Size {
				line += fmt.Sprintf("; %s regenerable", human(u.Regen))
			}
			line += ")"
		}
		if u.IsDir && i < 10 && len(u.Kids) > 1 && u.Size > total/50 {
			type kv struct {
				k string
				v int64
			}
			var ks []kv
			for k, v := range u.Kids {
				ks = append(ks, kv{k, v})
			}
			sort.Slice(ks, func(a, b int) bool { return ks[a].v > ks[b].v })
			var parts []string
			for j, k := range ks {
				if j == 4 || k.v < u.Size/50 {
					break
				}
				label := fmt.Sprintf("%s %s", quote(k.k), human(k.v))
				if regenerable[strings.TrimSuffix(k.k, "/")] {
					label += " [regenerable]"
				}
				parts = append(parts, label)
			}
			if len(parts) > 0 {
				line += " → " + strings.Join(parts, ", ")
			}
		}
		fmt.Fprintln(w, line)
	}
	if rest := list[shownN:]; len(rest) > 0 {
		var sz int64
		for _, u := range rest {
			sz += u.Size
		}
		fmt.Fprintf(w, "… +%d smaller entries, %s total\n", len(rest), human(sz))
	}
	return nil
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
