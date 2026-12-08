//go:build linux

package fsx

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Vaspyyy/prism/tools/glint/internal/walk"
)

func readDirNative(dir string, opt Options) ([]*Entry, error) {
	fd, err := walk.OpenDir(dir)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer unix.Close(fd)

	abs, aerr := filepath.Abs(dir)
	if aerr != nil {
		abs = dir
	}
	dirPrefix := dir
	if dirPrefix != "" && dirPrefix[len(dirPrefix)-1] != '/' {
		dirPrefix += "/"
	}
	absPrefix := abs
	if absPrefix != "" && absPrefix[len(absPrefix)-1] != '/' {
		absPrefix += "/"
	}

	type rawEnt struct {
		name  string
		dType uint8
		ino   uint64
	}
	var raw []rawEnt
	buf := make([]byte, 32<<10)
	err = walk.ReadDirFD(fd, buf, func(nameB []byte, dType uint8, ino uint64) {
		if opt.Hidden == 0 && len(nameB) > 0 && nameB[0] == '.' {
			return
		}
		name := string(nameB)
		if len(opt.Ignore) > 0 && opt.ignored(name) {
			return
		}
		raw = append(raw, rawEnt{name: name, dType: dType, ino: ino})
	})
	if err != nil && len(raw) == 0 {
		return nil, &os.PathError{Op: "readdirent", Path: dir, Err: err}
	}

	// Fast path: no stat metadata required (e.g., plain `glint -1` without
	// color/classify/time/size). Uses getdents64 d_type with ZERO lstats!
	if opt.NoStat {
		res := make([]*Entry, 0, len(raw)+2)
		if opt.Hidden >= 2 && !opt.OnlyFiles {
			res = append(res,
				&Entry{Name: ".", Path: dirPrefix + ".", Abs: abs, IsDir: true, Mode: fs.ModeDir},
				&Entry{Name: "..", Path: dirPrefix + "..", Abs: filepath.Dir(abs), IsDir: true, Mode: fs.ModeDir},
			)
		}
		var st unix.Stat_t
		for _, r := range raw {
			isDir := r.dType == unix.DT_DIR
			isLink := r.dType == unix.DT_LNK
			if r.dType == unix.DT_UNKNOWN {
				if walk.Fstatat(fd, []byte(r.name), &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
					continue
				}
				isDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
				isLink = st.Mode&unix.S_IFMT == unix.S_IFLNK
			}
			if isLink && (opt.OnlyDirs || opt.OnlyFiles) {
				if walk.Fstatat(fd, []byte(r.name), &st, 0) == nil {
					isDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
				}
			}
			if (opt.OnlyDirs && !isDir) || (opt.OnlyFiles && isDir) {
				continue
			}
			var mode fs.FileMode
			switch {
			case isLink:
				mode = fs.ModeSymlink
			case isDir:
				mode = fs.ModeDir
			}
			p := dirPrefix + r.name
			if dir == "." {
				p = r.name
			}
			var target string
			var broken bool
			if isLink {
				target, _ = os.Readlink(p)
				if walk.Fstatat(fd, []byte(r.name), &st, 0) != nil {
					broken = true
				} else {
					isDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
				}
			}
			res = append(res, &Entry{
				Name: r.name, Path: p, Abs: absPrefix + r.name,
				Mode: mode, IsDir: isDir, IsLink: isLink, Target: target, Broken: broken,
				Sys: SysInfo{Inode: r.ino},
			})
		}
		return res, nil
	}

	// Full metadata path: fstatat(dirfd, name, AT_SYMLINK_NOFOLLOW) in parallel
	// while dirfd stays open — zero full-path kernel re-walks, zero os.Lstat allocs.
	// Preload /etc/passwd and /etc/group once before fanning out.
	needGroup := opt.Owners && (opt.NeedGroup || !opt.OwnerOnly)
	if opt.Owners {
		_ = ownerName(0)
		if needGroup {
			_ = groupName(0)
		}
	}

	// Batch-allocate Entry structs in a single contiguous backing slice to cut
	// heap object count from N to 1!
	slab := make([]Entry, len(raw))
	okFlag := make([]bool, len(raw))

	ParallelMin(len(raw), 128, func(i int) {
		r := raw[i]
		var st unix.Stat_t
		if walk.Fstatat(fd, []byte(r.name), &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return
		}
		m := walk.StatToFileMode(st.Mode)
		p := dirPrefix + r.name
		if dir == "." {
			p = r.name
		}
		e := &slab[i]
		e.Name = r.name
		e.Path = p
		e.Abs = absPrefix + r.name
		e.Mode = m
		e.Size = st.Size
		e.ModTime = time.Unix(st.Mtim.Sec, st.Mtim.Nsec)
		e.IsDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
		e.Exec = st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&0o111 != 0
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			e.IsLink = true
			e.Target, _ = os.Readlink(p)
			var tst unix.Stat_t
			if walk.Fstatat(fd, []byte(r.name), &tst, 0) != nil {
				e.Broken = true
			} else {
				e.IsDir = tst.Mode&unix.S_IFMT == unix.S_IFDIR
			}
		}
		e.Sys.UID = st.Uid
		e.Sys.GID = st.Gid
		e.Sys.Nlink = uint64(st.Nlink)
		e.Sys.Inode = st.Ino
		e.Sys.Blocks = st.Blocks
		if opt.Owners {
			e.Sys.Owner = ownerName(st.Uid)
			if needGroup {
				e.Sys.Group = groupName(st.Gid)
			}
		}
		okFlag[i] = true
	})

	res := make([]*Entry, 0, len(raw)+2)
	if opt.Hidden >= 2 && !opt.OnlyFiles {
		for _, n := range []string{".", ".."} {
			p := filepath.Join(dir, n)
			if info, lerr := os.Lstat(p); lerr == nil {
				res = append(res, newEntry(p, filepath.Join(abs, n), n, info, opt.Owners, needGroup))
			}
		}
	}
	for i := range raw {
		if !okFlag[i] {
			continue
		}
		e := &slab[i]
		if (opt.OnlyDirs && !e.IsDir) || (opt.OnlyFiles && e.IsDir) {
			continue
		}
		res = append(res, e)
	}
	return res, nil
}

// Keep unused strings import check clean if needed
var _ = strings.HasPrefix
