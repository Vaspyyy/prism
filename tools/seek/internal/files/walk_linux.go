//go:build linux

package files

import (
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// walkParallel traverses a directory tree concurrently using raw Linux
// getdents64 syscalls, avoiding fs.DirEntry allocations and per-dir sorting.
func walkParallel(root string, o Options, add func(string, bool)) error {
	var (
		mu       sync.Mutex
		found    []string
		localSkp []string
		rootErr  error
	)
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(runtime.GOMAXPROCS(0)*2, 4))
	bufPool := sync.Pool{New: func() any {
		b := make([]byte, 64<<10)
		return &b
	}}

	var scanDir func(dir string, isRoot bool)
	scanDir = func(dir string, isRoot bool) {
		defer wg.Done()
		fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			if isRoot {
				mu.Lock()
				rootErr = err
				mu.Unlock()
			}
			return
		}
		bp := bufPool.Get().(*[]byte)
		buf := *bp

		var filesHere []string
		var skipHere []string
		var subDirs []string
		hasGit := false

		for {
			n, err := unix.Getdents(fd, buf)
			if err == syscall.EINTR {
				continue
			}
			if err != nil || n <= 0 {
				break
			}
			for off := 0; off < n; {
				dirent := (*unix.Dirent)(unsafe.Pointer(&buf[off]))
				reclen := int(dirent.Reclen)
				if reclen <= 0 || off+reclen > n {
					break
				}
				nameBytes := buf[off+int(unsafe.Offsetof(dirent.Name)) : off+reclen]
				nameLen := 0
				for nameLen < len(nameBytes) && nameBytes[nameLen] != 0 {
					nameLen++
				}
				name := string(nameBytes[:nameLen])
				typ := dirent.Type
				off += reclen

				if name == "." || name == ".." {
					continue
				}
				if name == ".git" {
					hasGit = true
					continue
				}
				p := joinFast(dir, name)
				if typ == unix.DT_UNKNOWN {
					if st, err := os.Lstat(p); err == nil {
						switch {
						case st.IsDir():
							typ = unix.DT_DIR
						case st.Mode().IsRegular():
							typ = unix.DT_REG
						}
					}
				}
				switch typ {
				case unix.DT_DIR:
					if !o.Unrestrict && (skipDirs[name] || name[0] == '.') {
						skipHere = append(skipHere, p+"/")
						continue
					}
					subDirs = append(subDirs, p)
				case unix.DT_REG:
					if o.Unrestrict || name[0] != '.' || name == ".env.example" {
						filesHere = append(filesHere, p)
					}
				}
			}
		}
		unix.Close(fd)
		bufPool.Put(bp)

		if !isRoot && hasGit && !o.Unrestrict {
			if ps, ok := gitFiles(dir); ok {
				filesHere = filesHere[:0]
				for _, f := range ps {
					full := joinFast(dir, f)
					if st, err := os.Lstat(full); err == nil && st.Mode().IsRegular() {
						filesHere = append(filesHere, full)
					}
				}
				subDirs = nil
				skipHere = nil
			}
		}

		for _, sub := range subDirs {
			wg.Add(1)
			select {
			case sem <- struct{}{}:
				go func(s string) {
					defer func() { <-sem }()
					scanDir(s, false)
				}(sub)
			default:
				scanDir(sub, false)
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

// Keep strings referenced for symmetry if needed.
var _ = strings.HasPrefix
