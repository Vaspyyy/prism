//go:build !linux

package files

import (
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// walkParallel traverses a directory tree concurrently with os.ReadDir,
// matching filepath.WalkDir's skipDirs, hidden-file, and nested-git rules.
func walkParallel(root string, o Options, add func(string, bool)) error {
	var (
		mu       sync.Mutex
		found    []string
		localSkp []string
		rootErr  error
	)
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(runtime.GOMAXPROCS(0)*2, 4))

	var scanDir func(dir string, isRoot bool)
	scanDir = func(dir string, isRoot bool) {
		defer wg.Done()
		entries, err := os.ReadDir(dir)
		if err != nil {
			if isRoot {
				mu.Lock()
				rootErr = err
				mu.Unlock()
			}
			return
		}
		var filesHere []string
		var skipHere []string
		for _, d := range entries {
			name := d.Name()
			p := joinFast(dir, name)
			typ := d.Type()
			if typ.IsDir() {
				if name == ".git" || !o.Unrestrict && (skipDirs[name] || strings.HasPrefix(name, ".")) {
					if name != ".git" {
						skipHere = append(skipHere, p+"/")
					}
					continue
				}
				if !o.Unrestrict {
					if _, err := os.Stat(joinFast(p, ".git")); err == nil {
						if ps, ok := gitFiles(p); ok {
							for _, f := range ps {
								full := joinFast(p, f)
								if st, err := os.Lstat(full); err == nil && st.Mode().IsRegular() {
									filesHere = append(filesHere, full)
								}
							}
							continue
						}
					}
				}
				wg.Add(1)
				select {
				case sem <- struct{}{}:
					go func(sub string) {
						defer func() { <-sem }()
						scanDir(sub, false)
					}(p)
				default:
					scanDir(p, false)
				}
				continue
			}
			if typ.IsRegular() && (o.Unrestrict || !strings.HasPrefix(name, ".") || name == ".env.example") {
				filesHere = append(filesHere, p)
			}
		}
		if len(filesHere) > 0 || len(skipHere) > 0 {
			mu.Lock()
			found = append(found, filesHere...)
			if len(localSkp) < 50 {
				for _, s := range skipHere {
					if len(localSkp) < 50 {
						localSkp = append(localSkp, s)
					}
				}
			}
			mu.Unlock()
		}
	}

	wg.Add(1)
	scanDir(root, true)
	wg.Wait()
	if rootErr != nil {
		return rootErr
	}
	sort.Strings(localSkp)
	for _, s := range localSkp {
		if len(skipped) < 50 {
			skipped = append(skipped, s)
		}
	}
	for _, f := range found {
		add(f, false)
	}
	return nil
}
