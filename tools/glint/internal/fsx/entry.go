// Package fsx loads directory entries with everything the renderers need.
package fsx

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Vaspyyy/prism/tools/glint/internal/git"
	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
	"github.com/Vaspyyy/prism/tools/glint/internal/walk"
)

type SysInfo struct {
	Owner, Group string
	UID, GID     uint32
	Nlink        uint64
	Inode        uint64
	Blocks       int64
}

type Entry struct {
	Name    string
	Path    string // path as it should be opened (relative to cwd if the user gave one)
	Abs     string
	Mode    fs.FileMode // from lstat
	Size    int64
	ModTime time.Time

	IsDir  bool // a directory, or a symlink pointing at one
	IsLink bool
	Target string
	Broken bool
	Exec   bool

	Sys SysInfo
	Git git.Status

	DirSize    int64
	HasDirSize bool

	DiskSize int64 // like du: allocated blocks, hardlinks counted once
	Regen    int64 // of which regenerable build output / caches
	HasDisk  bool

	Peek   *Peek
	Commit *git.Commit

	Children []*Entry
	ChildErr error
}

// Peek is a short, human description of what's inside an entry.
type Peek struct {
	Glyph string
	Text  string
	Color theme.Slot
}

type Options struct {
	Hidden    int // 0: skip dotfiles, 1: show them, 2: also show . and ..
	Owners    bool
	OwnerOnly bool // when Owners is true, skip group lookup unless NeedGroup is set
	NeedGroup bool
	NoStat    bool // skip lstat when only names & d_type are needed (e.g. plain -1)
	OnlyDirs  bool
	OnlyFiles bool
	Ignore    []string
}

func (o Options) ignored(name string) bool {
	for _, pat := range o.Ignore {
		if ok, _ := filepath.Match(pat, name); ok {
			return true
		}
	}
	return false
}

func newEntry(path, abs, name string, info fs.FileInfo, owners, needGroup bool) *Entry {
	m := info.Mode()
	e := &Entry{
		Name: name, Path: path, Abs: abs,
		Mode: m, Size: info.Size(), ModTime: info.ModTime(),
		IsDir: info.IsDir(),
		Exec:  m.IsRegular() && m.Perm()&0o111 != 0,
	}
	if m&fs.ModeSymlink != 0 {
		e.IsLink = true
		e.Target, _ = os.Readlink(path)
		if st, err := os.Stat(path); err != nil {
			e.Broken = true
		} else {
			e.IsDir = st.IsDir()
		}
	}
	fillSys(e, info, owners, needGroup)
	return e
}

// Stat builds an entry for a path given on the command line.
func Stat(path string, opt Options) (*Entry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	needGroup := opt.Owners && (opt.NeedGroup || !opt.OwnerOnly)
	return newEntry(path, abs, path, info, opt.Owners, needGroup), nil
}

func ReadDir(dir string, opt Options) ([]*Entry, error) {
	return readDirNative(dir, opt)
}

// Parallel runs fn(0..n-1) on a small worker pool; tiny inputs stay sequential.
func Parallel(n int, fn func(int)) { ParallelMin(n, 48, fn) }

func ParallelMin(n, threshold int, fn func(int)) {
	if n < threshold {
		for i := range n {
			fn(i)
		}
		return
	}
	workers := min(runtime.GOMAXPROCS(0), n)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
}

// BuildTree fills Children recursively in parallel. prepare runs on every
// level so the caller can attach git status, filter and sort.
func BuildTree(root *Entry, opt Options, maxDepth int, prepare func([]*Entry) []*Entry) {
	if opt.Hidden > 1 {
		opt.Hidden = 1
	}
	type task struct {
		e     *Entry
		depth int
	}
	var (
		mu       sync.Mutex
		cond     = sync.NewCond(&mu)
		queue    = []task{{root, 1}}
		inflight = 1
	)
	workers := min(runtime.GOMAXPROCS(0), 12)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var next []task
			for {
				mu.Lock()
				for len(queue) == 0 && inflight > 0 {
					cond.Wait()
				}
				if len(queue) == 0 {
					mu.Unlock()
					return
				}
				t := queue[len(queue)-1]
				queue = queue[:len(queue)-1]
				mu.Unlock()

				next = next[:0]
				if maxDepth <= 0 || t.depth <= maxDepth {
					kids, err := ReadDir(t.e.Path, opt)
					if err != nil {
						t.e.ChildErr = err
					} else {
						if prepare != nil {
							kids = prepare(kids)
						}
						t.e.Children = kids
						if maxDepth <= 0 || t.depth < maxDepth {
							for _, k := range kids {
								if k.IsDir && !k.IsLink { // never follow symlinked dirs: no cycles
									next = append(next, task{k, t.depth + 1})
								}
							}
						}
					}
				}

				mu.Lock()
				if len(next) > 0 {
					queue = append(queue, next...)
					inflight += len(next)
				}
				inflight--
				if inflight == 0 {
					cond.Broadcast()
				} else if len(next) > 0 {
					cond.Signal()
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

// ComputeTreeDirSizes computes DirSize for every directory in an already-built
// tree bottom-up in O(N). Only leaf directories cut off by maxDepth run a
// walk to measure their unexpanded contents.
func ComputeTreeDirSizes(root *Entry, maxDepth int) {
	var leafDirs []*Entry
	var collect func(e *Entry, depth int)
	collect = func(e *Entry, depth int) {
		for _, k := range e.Children {
			if !k.IsDir || k.IsLink || k.Name == ".." {
				continue
			}
			if maxDepth > 0 && depth >= maxDepth && k.Children == nil && k.ChildErr == nil {
				leafDirs = append(leafDirs, k)
			} else {
				collect(k, depth+1)
			}
		}
	}
	collect(root, 1)
	if len(leafDirs) > 0 {
		ComputeDirSizes(leafDirs)
	}
	var sum func(e *Entry) int64
	sum = func(e *Entry) int64 {
		var total int64
		for _, k := range e.Children {
			if k.IsDir && !k.IsLink {
				if k.HasDirSize {
					total += k.DirSize
				} else {
					sz := sum(k)
					k.DirSize = sz
					k.HasDirSize = true
					total += sz
				}
			} else {
				total += k.Size
			}
		}
		return total
	}
	sum(root)
}

// ComputeDirSizes sets DirSize (apparent size of all contained files).
func ComputeDirSizes(es []*Entry) {
	var dirs []*Entry
	for _, e := range es {
		if !e.IsDir || e.IsLink || e.HasDirSize || e.Name == ".." {
			continue
		}
		dirs = append(dirs, e)
	}
	if len(dirs) == 1 {
		dirs[0].DirSize = walk.DirApparentSize(dirs[0].Path)
		dirs[0].HasDirSize = true
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, min(runtime.GOMAXPROCS(0), 8))
	for _, e := range dirs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			e.DirSize = walk.DirApparentSize(e.Path)
			e.HasDirSize = true
		}()
	}
	wg.Wait()
}

// Prune drops directories whose subtree ended up empty after filtering
// (used by --since and --changed in tree mode).
func Prune(es []*Entry, keep func(*Entry) bool) []*Entry {
	out := es[:0]
	for _, e := range es {
		if e.IsDir && e.Children != nil {
			e.Children = Prune(e.Children, keep)
			if len(e.Children) == 0 && !keep(e) {
				continue
			}
		} else if !keep(e) {
			continue
		}
		out = append(out, e)
	}
	return out
}
