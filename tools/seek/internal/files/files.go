// Package files lists the files seek searches: what git sees in a
// repository (tracked and untracked, not ignored), and a walk that skips
// caches and dot-folders elsewhere.
package files

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Options select the files.
type Options struct {
	Globs      []string // "*.js", "src/**/*.go", "!*_test.go"
	Unrestrict bool     // also ignored files, caches and dot-folders
}

// skipDirs are never descended into outside a git repository (and with
// -u only .git is).
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "target": true, "__pycache__": true, ".venv": true, "venv": true,
	".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true, ".tox": true, ".gradle": true,
	".idea": true, ".cache": true, "dist": true, "build": true, ".next": true, ".godot": true,
}

// Nested lists the repositories inside the searched ones that List left
// out (git doesn't list their files); set by List.
var Nested []string

var (
	skipped  []string // folders the walk left out (caches, dot-folders)
	gitRoots []string // roots whose files came from git
)

// Skipped lists what List left out by default: files and folders git
// ignores, and caches and dot-folders outside a repository (at most max).
func Skipped(max int) []string {
	out := append([]string(nil), skipped...)
	for _, root := range gitRoots {
		if len(out) >= max {
			break
		}
		cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
		b, err := cmd.Output()
		if err != nil {
			continue
		}
		for _, f := range bytes.Split(b, []byte{0}) {
			if len(f) > 0 && len(out) < max {
				name := filepath.Join(root, string(f))
				if bytes.HasSuffix(f, []byte("/")) {
					name += "/" // a folder
				}
				out = append(out, name)
			}
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// List returns the files below roots (files or directories), as paths
// joined to the root they were found under, sorted. Roots that are files
// are always included.
func List(roots []string, o Options) ([]string, error) {
	Nested, skipped, gitRoots = nil, nil, nil
	if len(roots) == 0 {
		roots = []string{"."}
	}
	globs, err := compile(o.Globs)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string, explicit bool) {
		p = filepath.Clean(p)
		if seen[p] || !explicit && !globs.match(filepath.ToSlash(p)) {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, root := range roots {
		st, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			add(root, true)
			continue
		}
		if err := walk(root, o, add); err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}

func walk(root string, o Options, add func(string, bool)) error {
	if !o.Unrestrict {
		// a folder git ignores, named on the command line, is searched
		// anyway (as rg does): then git lists nothing and the walk below runs
		if ps, ok := gitFiles(root); ok && len(ps) > 0 {
			gitRoots = append(gitRoots, root)
			filterGitFiles(root, ps, add)
			return nil
		}
	}
	return walkParallel(root, o, add)
}

func filterGitFiles(root string, ps []string, add func(string, bool)) {
	n := len(ps)
	if n < 64 {
		for _, p := range ps {
			full := joinFast(root, p)
			st, err := os.Lstat(full)
			switch {
			case err == nil && st.Mode().IsRegular():
				add(full, false)
			case err == nil && st.IsDir() && strings.HasSuffix(p, "/"):
				Nested = append(Nested, strings.TrimSuffix(full, "/")+"/")
			}
		}
		return
	}
	// Parallel Lstat across workers keeps large git repos fast while preserving exact order.
	const (
		kindSkip uint8 = 0
		kindFile uint8 = 1
		kindNest uint8 = 2
	)
	kinds := make([]uint8, n)
	fulls := make([]string, n)
	var next atomic.Int64
	workers := min(runtime.GOMAXPROCS(0), (n+63)/64)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			const batch = 64
			for {
				start := int(next.Add(batch) - batch)
				if start >= n {
					return
				}
				end := min(start+batch, n)
				for i := start; i < end; i++ {
					p := ps[i]
					full := joinFast(root, p)
					fulls[i] = full
					st, err := os.Lstat(full)
					if err != nil {
						continue
					}
					if st.Mode().IsRegular() {
						kinds[i] = kindFile
					} else if st.IsDir() && strings.HasSuffix(p, "/") {
						kinds[i] = kindNest
					}
				}
			}
		}()
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		switch kinds[i] {
		case kindFile:
			add(fulls[i], false)
		case kindNest:
			Nested = append(Nested, strings.TrimSuffix(fulls[i], "/")+"/")
		}
	}
}

func joinFast(root, rel string) string {
	if root == "." || root == "" {
		return rel
	}
	if strings.HasSuffix(root, string(filepath.Separator)) {
		return root + rel
	}
	return root + string(filepath.Separator) + rel
}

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

// gitFiles lists what git sees below dir (relative to dir), or false if
// dir isn't in a git work tree.
func gitFiles(dir string) ([]string, bool) {
	cmd := exec.Command("git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	b, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	var out []string
	for _, f := range bytes.Split(b, []byte{0}) {
		if len(f) > 0 {
			out = append(out, string(f))
		}
	}
	return out, true
}

type globSet struct{ include, exclude []*regexp.Regexp }

func (g globSet) match(p string) bool {
	p = strings.TrimPrefix(p, "./")
	hit := func(res []*regexp.Regexp) bool {
		for _, re := range res {
			if re.MatchString(p) {
				return true
			}
		}
		return false
	}
	if hit(g.exclude) {
		return false
	}
	return len(g.include) == 0 || hit(g.include)
}

func compile(globs []string) (globSet, error) {
	var g globSet
	for _, s := range globs {
		neg := strings.HasPrefix(s, "!")
		re, err := globRe(strings.TrimPrefix(s, "!"))
		if err != nil {
			return g, err
		}
		if neg {
			g.exclude = append(g.exclude, re)
		} else {
			g.include = append(g.include, re)
		}
	}
	return g, nil
}

// globRe turns a glob into a regexp: * and ? stay within a path element,
// ** crosses them, {a,b} picks one. It matches a path from any folder on
// ("*.js", "testdata/**"), or from the root if it starts with a slash; a
// folder matches everything in it.
func globRe(g string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	if !strings.HasPrefix(g, "/") && !strings.HasPrefix(g, "**/") {
		b.WriteString("(?:.*/)?")
	}
	g = strings.TrimPrefix(g, "/")
	depth := 0
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			i++
			if i+1 < len(g) && g[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '[':
			end := strings.IndexByte(g[i+1:], ']')
			if end < 0 {
				return nil, fmt.Errorf("glob %q: [ without a closing ]", g)
			}
			class := g[i+1 : i+1+end]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		case c == '{':
			depth++
			b.WriteString("(?:")
		case c == '}' && depth > 0:
			depth--
			b.WriteString(")")
		case c == ',' && depth > 0:
			b.WriteString("|")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("(?:/.*)?$") // a directory matches what's in it
	return regexp.Compile(b.String())
}
