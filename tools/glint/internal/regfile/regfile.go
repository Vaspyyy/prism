// Package regfile reads regular files, and nothing else.
//
// glint reads files it didn't choose: the README, a manifest, the largest
// source file, whatever a folder holds. Any of them can be a named pipe,
// which blocks whoever opens it until something writes to it, or a device
// that never ends, so a file called go.mod that is one of them would hang
// a listing. Every such read goes through this package, and so do the
// folders glint opens (OpenDir) and the one file it writes in place
// (Write).
package regfile

import (
	"errors"
	"io"
	"io/fs"
	"os"
)

var errNotRegular = errors.New("not a regular file")

// Open opens a regular file, also through a symlink, to read it. On Linux
// O_PATH + /proc/self/fd checks and pins the inode without waking pipes or
// needing a pre-stat; elsewhere the path is checked before and after open.
func Open(path string) (*os.File, error) {
	f, _, err := open(path)
	return f, err
}

func open(path string) (*os.File, int64, error) {
	if f, sz, err, ok := openPinned(path); ok {
		return f, sz, err
	}
	if st, err := os.Stat(path); err != nil {
		if pe, ok := err.(*fs.PathError); ok {
			pe.Op = "open" // as os.Open would have said
		}
		return nil, 0, err
	} else if !st.Mode().IsRegular() {
		return nil, 0, &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	}
	f, err := openNoWait(path)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// Write writes data to path as os.WriteFile does, unless what is there
// isn't a regular file: opening a pipe to write to it waits for a reader.
// The check is made on the open file, and the open doesn't wait.
func Write(path string, data []byte, perm os.FileMode) error {
	// looked at first, like Open: opening a pipe wakes its reader
	if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		return &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	}
	f, err := createNoWait(path, perm)
	if err != nil {
		return err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
		}
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Is reports whether path, followed through links, is a regular file.
func Is(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// Read reads a regular file (see Open), at most limit bytes of it when
// limit is positive.
func Read(path string, limit int64) ([]byte, error) {
	return ReadInto(path, nil, limit)
}

// ReadInto reads a regular file reusing dst's backing array when possible,
// at most limit bytes when limit > 0.
func ReadInto(path string, dst []byte, limit int64) ([]byte, error) {
	if data, err, ok := readPinned(path, dst, limit); ok {
		return data, err
	}
	f, size, err := open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if limit > 0 {
		r, size = io.LimitReader(f, limit), min(size, limit)
	}
	needCap := int(min(size, 1<<30)) + 512
	if cap(dst) < needCap {
		dst = make([]byte, 0, needCap)
	} else {
		dst = dst[:0]
	}
	for {
		n, err := r.Read(dst[len(dst):cap(dst)])
		dst = dst[:len(dst)+n]
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			return dst, err
		}
		if len(dst) == cap(dst) {
			dst = append(dst, 0)[:len(dst)]
		}
	}
}

// Stream reads a regular file in chunks using caller-provided buf, stopping
// early if fn returns false. Returns the file's reported size (may be 0 for /proc).
func Stream(path string, buf []byte, fn func(chunk []byte) bool) (int64, error) {
	if sz, err, ok := streamPinned(path, buf, fn); ok {
		return sz, err
	}
	f, sz, err := open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	for {
		n, rerr := f.Read(buf)
		if n > 0 && !fn(buf[:n]) {
			return sz, nil
		}
		if rerr == io.EOF {
			return sz, nil
		}
		if rerr != nil {
			return sz, rerr
		}
	}
}
