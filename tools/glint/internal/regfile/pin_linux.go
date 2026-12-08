//go:build linux

package regfile

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPinnedFD opens path for reading without the TOCTOU window between
// checking for a pipe and opening it: O_PATH never wakes a waiting FIFO
// writer, Fstat verifies S_IFREG on the pinned inode, and opening through
// /proc/self/fd/<fd> opens that exact inode.
//
// Because S_IFREG is already proven on the pinned inode, O_NONBLOCK is NOT
// needed on the /proc/self/fd open: it can never block on a pipe, it waits
// cleanly for Samba/NFS leases on the first open, and Go's os.NewFile will
// NOT issue a failing fcntl+epoll_ctl(EPERM) on every regular file.
func openPinnedFD(path string) (fd int, size int64, err error, ok bool) {
	pfd, err := openRetry(path, unix.O_PATH|unix.O_CLOEXEC)
	if err != nil {
		return -1, 0, &fs.PathError{Op: "open", Path: path, Err: err}, true
	}
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil {
		unix.Close(pfd)
		return -1, 0, &fs.PathError{Op: "open", Path: path, Err: err}, true
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(pfd)
		return -1, 0, &fs.PathError{Op: "open", Path: path, Err: errNotRegular}, true
	}
	// Format "/proc/self/fd/<pfd>\x00" on the stack — zero heap allocation.
	var buf [32]byte
	const prefix = "/proc/self/fd/"
	n := copy(buf[:], prefix)
	var digits [12]byte
	di := len(digits)
	v := pfd
	if v == 0 {
		di--
		digits[di] = '0'
	} else {
		for v > 0 {
			di--
			digits[di] = byte('0' + v%10)
			v /= 10
		}
	}
	n += copy(buf[n:], digits[di:])
	buf[n] = 0

	file, oerr := openAtCstr(unix.AT_FDCWD, &buf[0], unix.O_RDONLY|unix.O_CLOEXEC)
	unix.Close(pfd)
	if errors.Is(oerr, unix.ENOENT) {
		return -1, 0, nil, false // no /proc: fall back to openNoWait
	}
	if oerr != nil {
		return -1, 0, &fs.PathError{Op: "open", Path: path, Err: oerr}, true
	}
	return file, st.Size, nil, true
}

func openPinned(path string) (f *os.File, size int64, err error, ok bool) {
	fd, sz, err, ok := openPinnedFD(path)
	if !ok || err != nil {
		return nil, 0, err, ok
	}
	return os.NewFile(uintptr(fd), path), sz, nil, true
}

// readPinned reads directly from the raw Linux fd without allocating an *os.File.
func readPinned(path string, dst []byte, limit int64) (data []byte, err error, ok bool) {
	fd, size, err, ok := openPinnedFD(path)
	if !ok || err != nil {
		return nil, err, ok
	}
	defer unix.Close(fd)

	want := size
	if limit > 0 && (want == 0 || limit < want) {
		want = limit
	}
	needCap := int(min(want, 1<<30))
	if limit <= 0 {
		needCap += 512
	} else if size == 0 || limit < size {
		needCap = int(limit)
	} else {
		needCap = int(min(size+1, limit))
	}
	if cap(dst) < needCap {
		dst = make([]byte, 0, max(needCap, 512))
	} else {
		dst = dst[:0]
	}

	for {
		rem := cap(dst) - len(dst)
		if limit > 0 {
			left := int(limit) - len(dst)
			if left <= 0 {
				return dst, nil, true
			}
			if rem > left {
				rem = left
			}
		}
		if rem == 0 {
			newCap := cap(dst) * 2
			if limit > 0 && newCap > int(limit) {
				newCap = int(limit)
			}
			next := make([]byte, len(dst), newCap)
			copy(next, dst)
			dst = next
			rem = cap(dst) - len(dst)
		}
		n, rerr := readRetry(fd, dst[len(dst):len(dst)+rem])
		if n > 0 {
			dst = dst[:len(dst)+n]
		}
		if rerr != nil {
			return dst, &fs.PathError{Op: "read", Path: path, Err: rerr}, true
		}
		if n == 0 {
			return dst, nil, true
		}
		if limit > 0 && int64(len(dst)) >= limit {
			return dst, nil, true
		}
		// Fast path: if st.Size > 0 and we asked for more than size (or hit limit)
		// and read stopped short of rem, regular local files hit EOF on first read.
		if size > 0 && int64(len(dst)) == size && n < rem {
			return dst, nil, true
		}
	}
}

// streamPinned streams chunks of path directly into buf via raw unix.Read.
func streamPinned(path string, buf []byte, fn func([]byte) bool) (size int64, err error, ok bool) {
	fd, size, err, ok := openPinnedFD(path)
	if !ok || err != nil {
		return 0, err, ok
	}
	defer unix.Close(fd)
	var total int64
	for {
		n, rerr := readRetry(fd, buf)
		if n > 0 {
			total += int64(n)
			if !fn(buf[:n]) {
				return size, nil, true
			}
		}
		if rerr != nil {
			return size, &fs.PathError{Op: "read", Path: path, Err: rerr}, true
		}
		if n == 0 || (size > 0 && total == size && n < len(buf)) {
			return size, nil, true
		}
	}
}

func openRetry(path string, flags int) (int, error) {
	for {
		fd, err := unix.Open(path, flags, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

func openAtCstr(dirfd int, cpath *byte, flags int) (int, error) {
	for {
		r1, _, e1 := syscall.Syscall6(unix.SYS_OPENAT, uintptr(dirfd), uintptr(unsafe.Pointer(cpath)), uintptr(flags), 0, 0, 0)
		if e1 == 0 {
			return int(r1), nil
		}
		if e1 != unix.EINTR {
			return -1, e1
		}
	}
}

func readRetry(fd int, p []byte) (int, error) {
	for {
		n, err := unix.Read(fd, p)
		if err != unix.EINTR {
			return n, err
		}
	}
}
