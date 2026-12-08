// Package dash scans a folder of projects: one row per project with its
// stack, git state, recent activity and source size.
package dash

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Vaspyyy/prism/tools/glint/internal/fsx"
	"github.com/Vaspyyy/prism/tools/glint/internal/git"
	"github.com/Vaspyyy/prism/tools/glint/internal/project"
)

const Weeks = 12

type Row struct {
	Name, Abs string
	Info      *project.Info
	Repo      *git.Repo
	Changes   int
	Last      *git.Commit
	Weekly    []int
	Files     int
	Size      int64 // what git sees (or, outside git, without build output and caches)
	Newest    time.Time
	Empty     bool
}

// Active is the most recent sign of life: last commit or newest file.
func (r *Row) Active() time.Time {
	t := r.Newest
	if r.Last != nil && r.Last.Time.After(t) {
		t = r.Last.Time
	}
	return t
}

var skip = map[string]bool{"node_modules": true, "target": true, "__pycache__": true, ".venv": true, "venv": true,
	"dist": true, "build": true, ".next": true, ".gradle": true, ".cache": true, ".godot": true, ".git": true}

// Scan builds a row for every directory directly inside dir.
func Scan(dir string, hidden bool) ([]*Row, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var rows []*Row
	for _, e := range ents {
		if !e.IsDir() || (!hidden && strings.HasPrefix(e.Name(), ".")) {
			continue
		}
		rows = append(rows, &Row{Name: e.Name(), Abs: filepath.Join(dir, e.Name())})
	}
	var wg sync.WaitGroup
	// Bound concurrency to GOMAXPROCS so nested repos don't thrash the scheduler.
	sem := make(chan struct{}, min(runtime.GOMAXPROCS(0), 12))
	for _, r := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fill(r)
		}()
	}
	wg.Wait()
	return rows, nil
}

func fill(r *Row) {
	names, _ := project.Names(r.Abs)
	r.Empty = len(names) == 0
	r.Info = project.Detect(r.Abs, names)
	if r.Info != nil && r.Info.Stack == "git repo" {
		r.Info = nil // the state column already says it's a repo
	}
	hasGit := false
	for _, n := range names {
		if n == ".git" {
			hasGit = true
			break
		}
	}
	if hasGit {
		if repo, err := git.Open(r.Abs); err == nil && repo != nil && repo.Root == r.Abs {
			r.Repo = repo
			r.Changes = len(repo.Changes(r.Abs))
			// Run DashActivity (1 git log for BOTH Last + Weekly) concurrently
			// with reading .git/index directly in Go (0 git ls-files, ~0 lstats!).
			var actWG sync.WaitGroup
			actWG.Add(1)
			go func() {
				defer actWG.Done()
				r.Last, r.Weekly = repo.DashActivity(Weeks)
			}()
			if entries, ok := repo.TrackedEntries(r.Abs); ok {
				for i := range entries {
					e := &entries[i]
					if e.IsDir {
						continue
					}
					r.Files++
					r.Size += e.Size
					if e.Mtime.After(r.Newest) {
						r.Newest = e.Mtime
					}
				}
			} else {
				sizeOfSeq(r, repo.TrackedFiles(r.Abs))
			}
			actWG.Wait()
			return
		}
	}
	// Non-git folder: walk once and read info from DirEntry directly (no 2nd lstat!).
	deadline := time.Now().Add(time.Second)
	filepath.WalkDir(r.Abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != r.Abs && (skip[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if r.Files >= 50_000 || time.Now().After(deadline) {
			return filepath.SkipAll
		}
		if info, err := d.Info(); err == nil && !info.IsDir() {
			r.Files++
			r.Size += info.Size()
			if mt := info.ModTime(); mt.After(r.Newest) {
				r.Newest = mt
			}
		}
		return nil
	})
}

func sizeOfSeq(r *Row, files []string) {
	for _, p := range files {
		if info, err := os.Lstat(p); err == nil && !info.IsDir() {
			r.Files++
			r.Size += info.Size()
			if mt := info.ModTime(); mt.After(r.Newest) {
				r.Newest = mt
			}
		}
	}
}

// Sort orders rows: "time" (most recently active first, the default), "size" or "name".
func Sort(rows []*Row, key string, reverse bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		var less bool
		switch key {
		case "size":
			less = a.Size > b.Size
		case "name":
			less = fsx.NaturalCompare(a.Name, b.Name) < 0
		default:
			less = a.Active().After(b.Active())
		}
		if reverse {
			return !less
		}
		return less
	})
}
