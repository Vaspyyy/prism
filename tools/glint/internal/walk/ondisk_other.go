//go:build !unix

package walk

import "io/fs"

func onDisk(info fs.FileInfo) (int64, [2]uint64, bool) {
	return info.Size(), [2]uint64{}, false
}
