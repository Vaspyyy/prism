//go:build unix && !linux

package walk

import (
	"io/fs"
	"syscall"
)

func onDisk(info fs.FileInfo) (int64, [2]uint64, bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Blocks) * 512, [2]uint64{uint64(st.Dev), uint64(st.Ino)}, st.Nlink > 1
	}
	return info.Size(), [2]uint64{}, false
}
