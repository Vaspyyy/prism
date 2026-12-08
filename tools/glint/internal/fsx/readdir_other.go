//go:build !linux

package fsx

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
)

func readDirNative(dir string, opt Options) ([]*Entry, error) {
	f, err := regfile.OpenDir(dir)
	if err != nil {
		return nil, err
	}
	des, err := f.ReadDir(-1)
	f.Close()
	if err != nil && len(des) == 0 {
		return nil, err
	}
	abs, aerr := filepath.Abs(dir)
	if aerr != nil {
		abs = dir
	}

	kept := des[:0]
	for _, de := range des {
		name := de.Name()
		if opt.Hidden == 0 && strings.HasPrefix(name, ".") {
			continue
		}
		if opt.ignored(name) {
			continue
		}
		kept = append(kept, de)
	}

	needGroup := opt.Owners && (opt.NeedGroup || !opt.OwnerOnly)
	out := make([]*Entry, len(kept))
	Parallel(len(kept), func(i int) {
		de := kept[i]
		info, err := de.Info()
		if err != nil {
			return
		}
		name := de.Name()
		out[i] = newEntry(filepath.Join(dir, name), filepath.Join(abs, name), name, info, opt.Owners, needGroup)
	})

	res := out[:0]
	for _, e := range out {
		if e == nil || (opt.OnlyDirs && !e.IsDir) || (opt.OnlyFiles && e.IsDir) {
			continue
		}
		res = append(res, e)
	}

	if opt.Hidden >= 2 && !opt.OnlyFiles {
		var dots []*Entry
		for _, n := range []string{".", ".."} {
			p := filepath.Join(dir, n)
			if info, err := os.Lstat(p); err == nil {
				dots = append(dots, newEntry(p, filepath.Join(abs, n), n, info, opt.Owners, needGroup))
			}
		}
		res = append(dots, res...)
	}
	return res, nil
}
