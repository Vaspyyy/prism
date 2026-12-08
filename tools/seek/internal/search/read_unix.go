//go:build unix

package search

import (
	"bytes"
	"syscall"
)

// readInto reads path using raw open/read/close syscalls directly into buf,
// avoiding os.File + poll.FD + finalizer heap allocations and skipping fstat
// completely for files that fit in the worker's 256 KiB scratch buffer.
func readInto(path string, buf []byte) ([]byte, string, []byte) {
	if isBinaryExt(path) {
		return nil, "binary", buf
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "unreadable", buf
	}
	defer syscall.Close(fd)

	const initCap = 256 << 10
	if cap(buf) < initCap {
		buf = make([]byte, initCap)
	} else {
		buf = buf[:cap(buf)]
	}

	// Fast single-read path: most source files are <256 KiB, so one read returns
	// the entire file without ever calling fstat.
	n, err := readNoEINTR(fd, buf)
	if err != nil {
		return nil, "unreadable", buf
	}
	if n == 0 {
		return buf[:0], "", buf
	}
	if bytes.IndexByte(buf[:min(n, 8000)], 0) >= 0 {
		return nil, "binary", buf
	}
	if n < len(buf) {
		// Check whether EOF was reached or read returned short (e.g. >128 KiB pipe/chunk).
		m, err2 := readNoEINTR(fd, buf[n:])
		if err2 != nil {
			return nil, "unreadable", buf
		}
		if m == 0 {
			return buf[:n], "", buf
		}
		n += m
		if n < len(buf) {
			// Finish draining if still small.
			for n < len(buf) {
				k, err3 := readNoEINTR(fd, buf[n:])
				if err3 != nil {
					return nil, "unreadable", buf
				}
				if k == 0 {
					return buf[:n], "", buf
				}
				n += k
			}
		}
	}

	// File is larger than current buf: fstat once to check MaxSize and size buf exactly.
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, "unreadable", buf
	}
	if st.Size > MaxSize {
		return nil, "too big", buf
	}
	need := int(st.Size) + 1
	if need > len(buf) {
		grown := make([]byte, need)
		copy(grown, buf[:n])
		buf = grown
	}
	for {
		if n == len(buf) {
			if len(buf) > MaxSize {
				return nil, "too big", buf
			}
			grown := make([]byte, min(len(buf)*2, MaxSize+1))
			copy(grown, buf[:n])
			buf = grown
		}
		k, err := readNoEINTR(fd, buf[n:])
		if err != nil {
			return nil, "unreadable", buf
		}
		if k == 0 {
			break
		}
		n += k
		if n > MaxSize {
			return nil, "too big", buf
		}
	}
	return buf[:n], "", buf
}

func readNoEINTR(fd int, p []byte) (int, error) {
	for {
		n, err := syscall.Read(fd, p)
		if err == syscall.EINTR {
			continue
		}
		return n, err
	}
}
