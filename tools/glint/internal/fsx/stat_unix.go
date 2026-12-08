//go:build unix

package fsx

import (
	"bufio"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

var (
	passwdOnce sync.Once
	groupOnce  sync.Once
	uidNames   map[uint32]string
	gidNames   map[uint32]string
)

// parseIDFile parses /etc/passwd or /etc/group in pure Go (no CGO / nsswitch).
func parseIDFile(path string) map[uint32]string {
	m := make(map[uint32]string, 64)
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		// name:passwd:id:...
		i1 := strings.IndexByte(line, ':')
		if i1 <= 0 {
			continue
		}
		rest := line[i1+1:]
		i2 := strings.IndexByte(rest, ':')
		if i2 < 0 {
			continue
		}
		rest = rest[i2+1:]
		i3 := strings.IndexByte(rest, ':')
		if i3 <= 0 {
			continue
		}
		id, err := strconv.ParseUint(rest[:i3], 10, 32)
		if err != nil {
			continue
		}
		if _, exists := m[uint32(id)]; !exists {
			m[uint32(id)] = line[:i1]
		}
	}
	return m
}

func ownerName(uid uint32) string {
	passwdOnce.Do(func() { uidNames = parseIDFile("/etc/passwd") })
	if n, ok := uidNames[uid]; ok {
		return n
	}
	return strconv.FormatUint(uint64(uid), 10)
}

func groupName(gid uint32) string {
	groupOnce.Do(func() { gidNames = parseIDFile("/etc/group") })
	if n, ok := gidNames[gid]; ok {
		return n
	}
	return strconv.FormatUint(uint64(gid), 10)
}

func fillSys(e *Entry, info fs.FileInfo, owners bool, needGroup bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	e.Sys.UID = st.Uid
	e.Sys.GID = st.Gid
	e.Sys.Nlink = uint64(st.Nlink)
	e.Sys.Inode = uint64(st.Ino)
	e.Sys.Blocks = int64(st.Blocks)
	if owners {
		e.Sys.Owner = ownerName(st.Uid)
		if needGroup {
			e.Sys.Group = groupName(st.Gid)
		}
	}
}

// OnDisk is the space a file really occupies (allocated blocks, like du),
// plus an identity so hardlinked files can be counted once.
func OnDisk(info fs.FileInfo) (bytes int64, key [2]uint64, linked bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return info.Size(), key, false
	}
	return int64(st.Blocks) * 512, [2]uint64{uint64(st.Dev), uint64(st.Ino)}, st.Nlink > 1
}
