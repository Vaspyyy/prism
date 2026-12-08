//go:build !unix

package fsx

import "io/fs"

func fillSys(*Entry, fs.FileInfo, bool, bool) {}

func OnDisk(info fs.FileInfo) (int64, [2]uint64, bool) { return info.Size(), [2]uint64{}, false }
