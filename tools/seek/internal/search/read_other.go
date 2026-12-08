//go:build !unix

package search

import (
	"bytes"
	"io"
	"os"
)

// readInto reads path reusing buf's backing array when large enough.
func readInto(path string, buf []byte) ([]byte, string, []byte) {
	if isBinaryExt(path) {
		return nil, "binary", buf
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "unreadable", buf
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, "unreadable", buf
	}
	sz := st.Size()
	if sz > MaxSize {
		return nil, "too big", buf
	}
	need := int(sz) + 1
	if cap(buf) < need {
		buf = make([]byte, need)
	} else {
		buf = buf[:need]
	}
	headLen := min(need, 8000)
	n, err := io.ReadFull(f, buf[:headLen])
	if bytes.IndexByte(buf[:n], 0) >= 0 {
		return nil, "binary", buf
	}
	if err == nil && n < need {
		var m int
		m, err = io.ReadFull(f, buf[n:])
		n += m
	}
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, "unreadable", buf
	}
	return buf[:n], "", buf
}
