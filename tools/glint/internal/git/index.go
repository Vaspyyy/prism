package git

import (
	"bytes"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TrackedEntry is a file tracked by git (or untracked & non-ignored), with
// metadata populated directly from .git/index when clean, avoiding os.Lstat.
type TrackedEntry struct {
	Rel     string // repo-relative forward-slash path
	Abs     string
	Mode    fs.FileMode
	Size    int64
	Mtime   time.Time
	Git     Status
	IsDir   bool // true for submodules / gitlinks
	Gitlink bool
}

// ResolveGitDir locates the git directory (handling linked worktrees and
// submodules where .git is a file containing "gitdir: ...").
func ResolveGitDir(root string) (gitDir, commonDir string) {
	dotGit := filepath.Join(root, ".git")
	st, err := os.Lstat(dotGit)
	if err != nil {
		return "", ""
	}
	if st.IsDir() {
		return dotGit, dotGit
	}
	b, err := os.ReadFile(dotGit)
	if err != nil {
		return "", ""
	}
	line := strings.TrimSpace(string(b))
	rest, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", ""
	}
	gd := strings.TrimSpace(rest)
	if !filepath.IsAbs(gd) {
		gd = filepath.Clean(filepath.Join(root, gd))
	}
	cd := gd
	if cb, err := os.ReadFile(filepath.Join(gd, "commondir")); err == nil {
		rel := strings.TrimSpace(string(cb))
		if rel != "" {
			if filepath.IsAbs(rel) {
				cd = rel
			} else {
				cd = filepath.Clean(filepath.Join(gd, rel))
			}
		}
	}
	return gd, cd
}

// readIndex parses .git/index (format versions 2, 3, 4; SHA-1 repos).
// Returns (entries, true) on success, or (nil, false) to trigger git ls-files fallback.
func readIndex(root string) ([]TrackedEntry, bool) {
	gitDir, commonDir := ResolveGitDir(root)
	if gitDir == "" {
		return nil, false
	}
	// Bail out on SHA-256 object format (rare) — fallback to git ls-files.
	if cfg, err := os.ReadFile(filepath.Join(commonDir, "config")); err == nil {
		if bytes.Contains(cfg, []byte("objectformat")) && bytes.Contains(cfg, []byte("sha256")) {
			return nil, false
		}
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil || len(data) < 12 {
		return nil, false
	}
	if data[0] != 'D' || data[1] != 'I' || data[2] != 'R' || data[3] != 'C' {
		return nil, false
	}
	ver := binary.BigEndian.Uint32(data[4:8])
	if ver < 2 || ver > 4 {
		return nil, false
	}
	count := int(binary.BigEndian.Uint32(data[8:12]))
	if count < 0 || count > 2_000_000 {
		return nil, false
	}

	rootSlash := root
	if rootSlash != "" && rootSlash[len(rootSlash)-1] != '/' {
		rootSlash += "/"
	}

	entries := make([]TrackedEntry, 0, count)
	off := 12
	var prevPath []byte
	var lastRel string

	for range count {
		entryStart := off
		// Fixed header: 40B stat/size + 20B SHA1 + 2B flags = 62 bytes.
		if off+62 > len(data) {
			return nil, false
		}
		mtimeSec := int64(binary.BigEndian.Uint32(data[off+8 : off+12]))
		mtimeNsec := int64(binary.BigEndian.Uint32(data[off+12 : off+16]))
		rawMode := binary.BigEndian.Uint32(data[off+24 : off+28])
		fileSize := int64(binary.BigEndian.Uint32(data[off+36 : off+40]))
		flags := binary.BigEndian.Uint16(data[off+60 : off+62])
		off += 62

		stage := (flags >> 12) & 3
		extended := ver >= 3 && (flags&0x4000) != 0
		skipWorktree := false
		if extended {
			if off+2 > len(data) {
				return nil, false
			}
			extFlags := binary.BigEndian.Uint16(data[off : off+2])
			off += 2
			skipWorktree = (extFlags & 0x4000) != 0
		}

		var pathStr string
		if ver == 4 {
			// Prefix-compressed path: varint strip count + NUL-terminated suffix.
			var strip uint64
			if off >= len(data) {
				return nil, false
			}
			b := data[off]
			off++
			strip = uint64(b & 0x7f)
			for b&0x80 != 0 {
				if off >= len(data) {
					return nil, false
				}
				b = data[off]
				off++
				strip = ((strip + 1) << 7) | uint64(b&0x7f)
			}
			nul := bytes.IndexByte(data[off:], 0)
			if nul < 0 || int(strip) > len(prevPath) {
				return nil, false
			}
			keep := len(prevPath) - int(strip)
			nextPath := make([]byte, keep+nul)
			copy(nextPath, prevPath[:keep])
			copy(nextPath[keep:], data[off:off+nul])
			prevPath = nextPath
			pathStr = string(nextPath)
			off += nul + 1
		} else {
			nul := bytes.IndexByte(data[off:], 0)
			if nul < 0 {
				return nil, false
			}
			pathStr = string(data[off : off+nul])
			off += nul + 1
			// Pad to 8-byte boundary from entryStart.
			if rem := (off - entryStart) & 7; rem != 0 {
				off += 8 - rem
			}
		}

		if skipWorktree {
			// Sparse checkout: fallback to git ls-files to match exact git view.
			return nil, false
		}
		if strings.HasSuffix(pathStr, "/") {
			// Sparse directory entry in index v4 — fallback to git ls-files.
			return nil, false
		}
		// Merge conflict entries have stages 1, 2, 3 for the same path; emit once.
		if stage != 0 && pathStr == lastRel {
			continue
		}
		lastRel = pathStr

		var mode fs.FileMode
		isDir, gitlink := false, false
		switch rawMode & 0o170000 {
		case 0o120000:
			mode = fs.ModeSymlink | 0o777
		case 0o160000:
			mode = fs.ModeDir | 0o755
			isDir, gitlink = true, true
		default:
			mode = fs.FileMode(rawMode & 0o777)
		}

		entries = append(entries, TrackedEntry{
			Rel:     pathStr,
			Abs:     rootSlash + pathStr,
			Mode:    mode,
			Size:    fileSize,
			Mtime:   time.Unix(mtimeSec, mtimeNsec),
			IsDir:   isDir,
			Gitlink: gitlink,
		})
	}
	return entries, true
}

// TrackedEntries returns all tracked + untracked (non-ignored) files under dir
// with Mode, Size, Mtime, and Git status already populated. For clean tracked
// files it reads .git/index directly (ZERO os.Lstat syscalls and ZERO git
// ls-files subprocesses!), only stat'ing the handful of dirty/untracked paths.
func (r *Repo) TrackedEntries(dir string) ([]TrackedEntry, bool) {
	idx, ok := readIndex(r.Root)
	if !ok {
		return nil, false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, false
	}
	prefix := ""
	if abs != r.Root {
		rel, ok := r.relPath(abs)
		if !ok {
			return nil, false
		}
		if rel != "." {
			prefix = rel + "/"
		}
	}

	rootSlash := r.Root
	if rootSlash != "" && rootSlash[len(rootSlash)-1] != '/' {
		rootSlash += "/"
	}

	// Small repos (<=256 entries) or repos where a sampled file's mtime on disk
	// disagrees with .git/index (e.g. after `touch`/Chtimes without index refresh)
	// stat their entries directly so mtimes are 100% exact. Large clean repos
	// trust .git/index directly and skip thousands of lstat syscalls.
	needStatAll := len(idx) <= 256
	if !needStatAll && len(idx) > 0 {
		for _, probe := range []int{0, len(idx) / 2, len(idx) - 1} {
			e := &idx[probe]
			if _, dirty := r.files[e.Rel]; dirty || e.IsDir {
				continue
			}
			if info, lerr := os.Lstat(e.Abs); lerr == nil {
				if info.ModTime().Unix() != e.Mtime.Unix() || info.Size() != e.Size {
					needStatAll = true
					break
				}
			}
		}
	}

	out := make([]TrackedEntry, 0, len(idx))
	inIndex := make(map[string]struct{}, len(r.files))
	for i := range idx {
		e := &idx[i]
		if prefix != "" && !strings.HasPrefix(e.Rel, prefix) {
			continue
		}
		st, hasStatus := r.files[e.Rel]
		if hasStatus {
			inIndex[e.Rel] = struct{}{}
			if st.Y == 'D' || (st.X == 'D' && st.Y != '?') {
				if _, lerr := os.Lstat(e.Abs); lerr != nil {
					continue
				}
			}
			if info, lerr := os.Lstat(e.Abs); lerr == nil {
				e.Mode = info.Mode()
				e.Size = info.Size()
				e.Mtime = info.ModTime()
				e.IsDir = info.IsDir()
			} else {
				continue
			}
			e.Git = st
		} else if needStatAll || e.Mtime.IsZero() {
			if info, lerr := os.Lstat(e.Abs); lerr == nil {
				e.Mode = info.Mode()
				e.Size = info.Size()
				e.Mtime = info.ModTime()
				e.IsDir = info.IsDir()
			} else {
				continue
			}
		}
		out = append(out, *e)
	}

	// Add untracked files (and walk untracked directories that --untracked-files=normal
	// collapsed to a single "dir/" status entry).
	for p, st := range r.files {
		if st.Ignored() || st.Clean() {
			continue
		}
		if _, already := inIndex[p]; already {
			continue
		}
		if !st.Untracked() {
			continue
		}
		full := rootSlash + p
		if prefix != "" && !strings.HasPrefix(p, prefix) && !strings.HasPrefix(prefix, p+"/") {
			continue
		}
		info, lerr := os.Lstat(full)
		if lerr != nil {
			continue
		}
		if info.IsDir() {
			// Check if nested git repo (gitlink) vs plain untracked directory.
			if _, gerr := os.Lstat(filepath.Join(full, ".git")); gerr == nil {
				if prefix == "" || strings.HasPrefix(p, prefix) {
					out = append(out, TrackedEntry{
						Rel: p, Abs: full, Mode: info.Mode(), Size: info.Size(),
						Mtime: info.ModTime(), Git: st, IsDir: true, Gitlink: true,
					})
				}
				continue
			}
			// Untracked dir: walk its non-ignored files (note: untracked dirs in
			// normal repos are small; if nested .gitignore exists, git status
			// already filtered ignored entries at top level, walk skips .git).
			_ = filepath.WalkDir(full, func(wp string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return nil
				}
				if d.IsDir() {
					if wp != full && d.Name() == ".git" {
						return filepath.SkipDir
					}
					return nil
				}
				wrel := strings.TrimPrefix(wp, rootSlash)
				if prefix != "" && !strings.HasPrefix(wrel, prefix) {
					return nil
				}
				if wi, err := d.Info(); err == nil {
					out = append(out, TrackedEntry{
						Rel: wrel, Abs: wp, Mode: wi.Mode(), Size: wi.Size(),
						Mtime: wi.ModTime(), Git: st,
					})
				}
				return nil
			})
			continue
		}
		if prefix != "" && !strings.HasPrefix(p, prefix) {
			continue
		}
		out = append(out, TrackedEntry{
			Rel: p, Abs: full, Mode: info.Mode(), Size: info.Size(),
			Mtime: info.ModTime(), Git: st,
		})
	}
	return out, true
}
