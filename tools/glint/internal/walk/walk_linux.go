//go:build linux

// Package walk provides a fast, low-allocation Linux directory walker using
// raw getdents64 + fstatat(dirfd) + work-stealing concurrency.
package walk

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Fstatat calls fstatat(dirfd, name, st, flags) using a stack C-string buffer
// (zero heap allocation for names < 512 bytes).
func Fstatat(dirfd int, name []byte, st *unix.Stat_t, flags int) error {
	var stack [512]byte
	var ptr *byte
	if len(name) < len(stack) {
		copy(stack[:], name)
		stack[len(name)] = 0
		ptr = &stack[0]
	} else {
		buf := make([]byte, len(name)+1)
		copy(buf, name)
		ptr = &buf[0]
	}
	for {
		_, _, e1 := syscall.Syscall6(unix.SYS_NEWFSTATAT, uintptr(dirfd), uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(st)), uintptr(flags), 0, 0)
		if e1 == 0 {
			return nil
		}
		if e1 != unix.EINTR {
			return e1
		}
	}
}

// OpenDirAt opens a subdirectory relative to dirfd with O_DIRECTORY|O_CLOEXEC|O_NOFOLLOW.
func OpenDirAt(dirfd int, name []byte) (int, error) {
	var stack [512]byte
	var ptr *byte
	if len(name) < len(stack) {
		copy(stack[:], name)
		stack[len(name)] = 0
		ptr = &stack[0]
	} else {
		buf := make([]byte, len(name)+1)
		copy(buf, name)
		ptr = &buf[0]
	}
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	for {
		r1, _, e1 := syscall.Syscall6(unix.SYS_OPENAT, uintptr(dirfd), uintptr(unsafe.Pointer(ptr)), uintptr(flags), 0, 0, 0)
		if e1 == 0 {
			return int(r1), nil
		}
		if e1 != unix.EINTR {
			return -1, e1
		}
	}
}

// OpenDir opens a directory path with O_DIRECTORY|O_CLOEXEC|O_NONBLOCK.
func OpenDir(path string) (int, error) {
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NONBLOCK
	for {
		fd, err := unix.Open(path, flags, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

// ReadDirFD reads all directory entries from an open dirfd using getdents64
// into caller-provided buf (at least 4096 bytes, 32-64 KiB recommended).
// Skips "." and "..". The name slice passed to fn is only valid for the call.
func ReadDirFD(dirfd int, buf []byte, fn func(name []byte, dType uint8, ino uint64)) error {
	for {
		n, err := unix.Getdents(dirfd, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		for pos := 0; pos < n; {
			d := (*unix.Dirent)(unsafe.Pointer(&buf[pos]))
			reclen := int(d.Reclen)
			if reclen <= 0 || pos+reclen > n {
				break
			}
			// Name starts at offsetof(Dirent.Name) = 19 on linux/amd64 & arm64.
			const nameOff = int(unsafe.Offsetof(unix.Dirent{}.Name))
			nameBytes := buf[pos+nameOff : pos+reclen]
			// Find NUL terminator.
			nlen := 0
			for nlen < len(nameBytes) && nameBytes[nlen] != 0 {
				nlen++
			}
			name := nameBytes[:nlen]
			if !(nlen == 1 && name[0] == '.') && !(nlen == 2 && name[0] == '.' && name[1] == '.') {
				fn(name, d.Type, d.Ino)
			}
			pos += reclen
		}
	}
}

// StatToFileMode converts a Linux stat st_mode to Go's fs.FileMode.
func StatToFileMode(mode uint32) fs.FileMode {
	fm := fs.FileMode(mode & 0o777)
	switch mode & unix.S_IFMT {
	case unix.S_IFBLK:
		fm |= fs.ModeDevice
	case unix.S_IFCHR:
		fm |= fs.ModeDevice | fs.ModeCharDevice
	case unix.S_IFDIR:
		fm |= fs.ModeDir
	case unix.S_IFIFO:
		fm |= fs.ModeNamedPipe
	case unix.S_IFLNK:
		fm |= fs.ModeSymlink
	case unix.S_IFSOCK:
		fm |= fs.ModeSocket
	}
	if mode&unix.S_ISGID != 0 {
		fm |= fs.ModeSetgid
	}
	if mode&unix.S_ISUID != 0 {
		fm |= fs.ModeSetuid
	}
	if mode&unix.S_ISVTX != 0 {
		fm |= fs.ModeSticky
	}
	return fm
}

// ----------------------------------------------------------------- hardlinks

// inodeSet is a 64-shard hardlink deduplicator (zero interface boxing).
type inodeSet struct {
	shards [64]struct {
		mu sync.Mutex
		m  map[[2]uint64]struct{}
	}
}

func (s *inodeSet) seen(dev, ino uint64) bool {
	sh := &s.shards[(ino^(ino>>7)^dev)&63]
	sh.mu.Lock()
	if sh.m == nil {
		sh.m = make(map[[2]uint64]struct{}, 16)
	}
	key := [2]uint64{dev, ino}
	_, dup := sh.m[key]
	if !dup {
		sh.m[key] = struct{}{}
	}
	sh.mu.Unlock()
	return dup
}

// ----------------------------------------------------------------- DiskUsage

// DUOptions controls what DiskUsage collects.
type DUOptions struct {
	RegenDirs  map[string]bool // folder names counted as regenerable
	SnapMin    int64           // if > 0, record dirs & files >= SnapMin in Top.Big
	TrackKids  bool            // record direct children totals per top-level dir
	TrackRegen bool            // record per-regenerable-root sizes (for fsx.Regen)
	Ignore     func(name string) bool
}

// DUTop holds aggregated usage for one direct child of root.
type DUTop struct {
	Name   string
	IsDir  bool
	Size   int64
	Regen  int64
	Files  int
	Kids   map[string]int64 // direct child name (dirs end with "/") -> bytes
	Big    map[string]int64 // snapshot key (rel to root, dirs end with "/") -> bytes
	Regens map[string]int64 // regenerable root path (rel to root, no trailing "/") -> bytes
}

type dirNode struct {
	path      string
	rel       string // relative to root, no trailing "/"
	topIdx    int
	topChild  string // direct child under top-level dir ("" if depth 0)
	regenRoot string // nearest regenerable ancestor rel path ("" if none)
	parent    *dirNode
	selfBytes int64
	selfFiles int
	totalSize int64
}

// DiskUsage measures disk usage under root like `du` (allocated 512B blocks,
// hardlinks counted once) using getdents64 + fstatat + work-stealing workers.
func DiskUsage(root string, opt DUOptions) ([]*DUTop, error) {
	rootFD, err := OpenDir(root)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: root, Err: err}
	}

	var tops []*DUTop
	var initialDirs []*dirNode
	var inodes inodeSet

	buf := make([]byte, 32<<10)
	var st unix.Stat_t
	err = ReadDirFD(rootFD, buf, func(nameB []byte, dType uint8, _ uint64) {
		name := string(nameB)
		if opt.Ignore != nil && opt.Ignore(name) {
			return
		}
		isDir := dType == unix.DT_DIR
		if dType == unix.DT_UNKNOWN {
			if Fstatat(rootFD, nameB, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
				return
			}
			isDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
		}
		idx := len(tops)
		top := &DUTop{Name: name, IsDir: isDir}
		if isDir {
			if opt.TrackKids {
				top.Kids = map[string]int64{}
			}
			if opt.SnapMin > 0 {
				top.Big = map[string]int64{}
			}
			if opt.TrackRegen {
				top.Regens = map[string]int64{}
			}
			regenRoot := ""
			if opt.RegenDirs[name] {
				regenRoot = name
			}
			initialDirs = append(initialDirs, &dirNode{
				path:      filepath.Join(root, name),
				rel:       name,
				topIdx:    idx,
				regenRoot: regenRoot,
			})
		} else {
			if dType != unix.DT_UNKNOWN {
				if Fstatat(rootFD, nameB, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
					return
				}
			}
			var b int64
			if st.Nlink <= 1 || !inodes.seen(uint64(st.Dev), uint64(st.Ino)) {
				b = st.Blocks * 512
			}
			top.Size = b
			top.Files = 1
		}
		tops = append(tops, top)
	})
	unix.Close(rootFD)
	if err != nil && len(tops) == 0 {
		return nil, err
	}
	if len(initialDirs) == 0 {
		return tops, nil
	}

	// Shared work queue with condvar so workers steal subdirectories from
	// arbitrarily deep or skewed trees (e.g. one huge target/ or .local/).
	var (
		qMu      sync.Mutex
		qCond    = sync.NewCond(&qMu)
		queue    = make([]*dirNode, 0, len(initialDirs)*4)
		allDirs  = make([]*dirNode, 0, len(initialDirs)*4)
		inflight = len(initialDirs)
	)
	queue = append(queue, initialDirs...)
	allDirs = append(allDirs, initialDirs...)

	type bigFile struct {
		topIdx int
		key    string
		size   int64
	}
	var (
		bigMu    sync.Mutex
		bigFiles []bigFile
	)

	workers := min(runtime.GOMAXPROCS(0), 16)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wbuf := make([]byte, 32<<10)
			var wst unix.Stat_t
			var localDirs []*dirNode
			var localBig []bigFile
			for {
				qMu.Lock()
				for len(queue) == 0 && inflight > 0 {
					qCond.Wait()
				}
				if len(queue) == 0 {
					qMu.Unlock()
					break
				}
				// Pop from back (DFS-like locality, keeps queue small)
				dn := queue[len(queue)-1]
				queue = queue[:len(queue)-1]
				qMu.Unlock()

				fd, oerr := OpenDir(dn.path)
				if oerr == nil {
					var selfBytes int64
					var selfFiles int
					localDirs = localDirs[:0]

					_ = ReadDirFD(fd, wbuf, func(nameB []byte, dType uint8, _ uint64) {
						isDir := dType == unix.DT_DIR
						if dType == unix.DT_UNKNOWN {
							if Fstatat(fd, nameB, &wst, unix.AT_SYMLINK_NOFOLLOW) != nil {
								return
							}
							isDir = wst.Mode&unix.S_IFMT == unix.S_IFDIR
						}
						if isDir {
							name := string(nameB)
							tc := dn.topChild
							if tc == "" {
								tc = name + "/"
							}
							rel := dn.rel + "/" + name
							rr := dn.regenRoot
							if rr == "" && opt.RegenDirs[name] {
								rr = rel
							}
							child := &dirNode{
								path:      dn.path + "/" + name,
								rel:       rel,
								topIdx:    dn.topIdx,
								topChild:  tc,
								regenRoot: rr,
								parent:    dn,
							}
							localDirs = append(localDirs, child)
							return
						}
						if dType != unix.DT_UNKNOWN {
							if Fstatat(fd, nameB, &wst, unix.AT_SYMLINK_NOFOLLOW) != nil {
								return
							}
						}
						if wst.Nlink > 1 && inodes.seen(uint64(wst.Dev), uint64(wst.Ino)) {
							return
						}
						b := wst.Blocks * 512
						selfBytes += b
						selfFiles++
						if opt.SnapMin > 0 && b >= opt.SnapMin {
							localBig = append(localBig, bigFile{dn.topIdx, dn.rel + "/" + string(nameB), b})
						}
						if opt.TrackKids && dn.topChild == "" {
							// Direct file inside top-level dir
							localBig = append(localBig, bigFile{-1 - dn.topIdx, string(nameB), b})
						}
					})
					unix.Close(fd)
					dn.selfBytes = selfBytes
					dn.selfFiles = selfFiles
				}

				qMu.Lock()
				if len(localDirs) > 0 {
					queue = append(queue, localDirs...)
					allDirs = append(allDirs, localDirs...)
					inflight += len(localDirs)
				}
				inflight--
				if inflight == 0 {
					qCond.Broadcast()
				} else if len(localDirs) > 0 {
					qCond.Signal()
				}
				qMu.Unlock()
			}
			if len(localBig) > 0 {
				bigMu.Lock()
				bigFiles = append(bigFiles, localBig...)
				bigMu.Unlock()
			}
		}()
	}
	wg.Wait()

	// Bottom-up sum over allDirs. Because parents are always appended before
	// children in allDirs, iterating in reverse is a guaranteed post-order!
	for i := len(allDirs) - 1; i >= 0; i-- {
		dn := allDirs[i]
		dn.totalSize += dn.selfBytes
		if dn.parent != nil {
			dn.parent.totalSize += dn.totalSize
		}
		top := tops[dn.topIdx]
		top.Files += dn.selfFiles
		if dn.parent == nil {
			top.Size = dn.totalSize
		}
		if dn.regenRoot != "" {
			top.Regen += dn.selfBytes
			if opt.TrackRegen && dn.selfBytes > 0 {
				top.Regens[dn.regenRoot] += dn.selfBytes
			}
		}
		if opt.TrackKids && dn.parent != nil && dn.parent.parent == nil {
			// Direct subdir of top-level dir
			top.Kids[dn.topChild] += dn.totalSize
		}
		if opt.SnapMin > 0 && (dn.totalSize >= opt.SnapMin || dn.parent == nil) {
			top.Big[dn.rel+"/"] = dn.totalSize
		}
	}
	for _, bf := range bigFiles {
		if bf.topIdx < 0 {
			top := tops[-1-bf.topIdx]
			top.Kids[bf.key] += bf.size
		} else {
			tops[bf.topIdx].Big[bf.key] = bf.size
		}
	}
	return tops, nil
}

// DirApparentSize computes the sum of st.Size for all non-dir files under root
// using getdents64 + fstatat + work-stealing.
func DirApparentSize(root string) int64 {
	var (
		qMu      sync.Mutex
		qCond    = sync.NewCond(&qMu)
		queue    = []string{root}
		inflight = 1
		total    atomic.Int64
	)
	workers := min(runtime.GOMAXPROCS(0), 16)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wbuf := make([]byte, 32<<10)
			var wst unix.Stat_t
			var subdirs []string
			for {
				qMu.Lock()
				for len(queue) == 0 && inflight > 0 {
					qCond.Wait()
				}
				if len(queue) == 0 {
					qMu.Unlock()
					break
				}
				dir := queue[len(queue)-1]
				queue = queue[:len(queue)-1]
				qMu.Unlock()

				subdirs = subdirs[:0]
				var localSum int64
				if fd, err := OpenDir(dir); err == nil {
					_ = ReadDirFD(fd, wbuf, func(nameB []byte, dType uint8, _ uint64) {
						isDir := dType == unix.DT_DIR
						if dType == unix.DT_UNKNOWN {
							if Fstatat(fd, nameB, &wst, unix.AT_SYMLINK_NOFOLLOW) != nil {
								return
							}
							isDir = wst.Mode&unix.S_IFMT == unix.S_IFDIR
						}
						if isDir {
							subdirs = append(subdirs, dir+"/"+string(nameB))
							return
						}
						if dType != unix.DT_UNKNOWN {
							if Fstatat(fd, nameB, &wst, unix.AT_SYMLINK_NOFOLLOW) != nil {
								return
							}
						}
						localSum += wst.Size
					})
					unix.Close(fd)
				}
				if localSum > 0 {
					total.Add(localSum)
				}
				qMu.Lock()
				if len(subdirs) > 0 {
					queue = append(queue, subdirs...)
					inflight += len(subdirs)
				}
				inflight--
				if inflight == 0 {
					qCond.Broadcast()
				} else if len(subdirs) > 0 {
					qCond.Signal()
				}
				qMu.Unlock()
			}
		}()
	}
	wg.Wait()
	return total.Load()
}

// SortTops sorts DUTop slices descending by size (tie-break by name).
func SortTops(tops []*DUTop) {
	sort.Slice(tops, func(i, j int) bool {
		if tops[i].Size != tops[j].Size {
			return tops[i].Size > tops[j].Size
		}
		return tops[i].Name < tops[j].Name
	})
}
