//go:build !linux

package walk

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

type DUOptions struct {
	RegenDirs  map[string]bool
	SnapMin    int64
	TrackKids  bool
	TrackRegen bool
	Ignore     func(name string) bool
}

type DUTop struct {
	Name   string
	IsDir  bool
	Size   int64
	Regen  int64
	Files  int
	Kids   map[string]int64
	Big    map[string]int64
	Regens map[string]int64
}

func DiskUsage(root string, opt DUOptions) ([]*DUTop, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var seen sync.Map
	tops := make([]*DUTop, 0, len(ents))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.GOMAXPROCS(0)*2)
	for _, e := range ents {
		if opt.Ignore != nil && opt.Ignore(e.Name()) {
			continue
		}
		t := &DUTop{Name: e.Name(), IsDir: e.IsDir(), Kids: map[string]int64{}, Big: map[string]int64{}, Regens: map[string]int64{}}
		tops = append(tops, t)
		if !e.IsDir() {
			if info, err := e.Info(); err == nil {
				b, key, linked := onDisk(info)
				if !linked {
					t.Size = b
				} else if _, dup := seen.LoadOrStore(key, struct{}{}); !dup {
					t.Size = b
				}
				t.Files = 1
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			base := filepath.Join(root, t.Name)
			type open struct {
				key  string
				size int64
			}
			var stack []open
			closeTo := func(p string) {
				for len(stack) > 0 {
					top := stack[len(stack)-1]
					if p != "" && strings.HasPrefix(p, top.key) {
						return
					}
					stack = stack[:len(stack)-1]
					if opt.SnapMin > 0 && (top.size >= opt.SnapMin || len(stack) == 0) {
						t.Big[top.key] = top.size
					}
					if len(stack) > 0 {
						stack[len(stack)-1].size += top.size
					}
				}
			}
			defer closeTo("")
			filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				sk, _ := filepath.Rel(root, p)
				sk = filepath.ToSlash(sk)
				if d.IsDir() {
					sk += "/"
					closeTo(sk)
					stack = append(stack, open{key: sk})
					return nil
				}
				closeTo(sk)
				info, err := d.Info()
				if err != nil {
					return nil
				}
				b, key, linked := onDisk(info)
				if linked {
					if _, dup := seen.LoadOrStore(key, struct{}{}); dup {
						return nil
					}
				}
				t.Size += b
				t.Files++
				if len(stack) > 0 {
					stack[len(stack)-1].size += b
				}
				if opt.SnapMin > 0 && b >= opt.SnapMin {
					t.Big[sk] = b
				}
				parts := strings.Split(sk, "/")
				for i, part := range parts[:len(parts)-1] {
					if opt.RegenDirs[part] {
						t.Regen += b
						if opt.TrackRegen {
							t.Regens[strings.Join(parts[:i+1], "/")] += b
						}
						break
					}
				}
				if opt.TrackKids && len(parts) > 1 {
					k := parts[1]
					if len(parts) > 2 {
						k += "/"
					}
					t.Kids[k] += b
				}
				return nil
			})
		}()
	}
	wg.Wait()
	return tops, nil
}

func DirApparentSize(root string) int64 {
	var total int64
	filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func SortTops(tops []*DUTop) {
	sort.Slice(tops, func(i, j int) bool {
		if tops[i].Size != tops[j].Size {
			return tops[i].Size > tops[j].Size
		}
		return tops[i].Name < tops[j].Name
	})
}
