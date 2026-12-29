package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/outline"
)

// Resolve all paths at once. In particular, a concurrent git add must not
// switch the index halfway through a batch. Read raw blobs by the resulting
// object IDs, never through a checkout, textconv or a working-file fallback.
type gitSource struct {
	label string
	blobs map[string]string
}

func sliceGitPath(path string) string {
	return filepath.ToSlash(filepath.Clean(path))
}

func openGitSource(paths []string, rev string) (gitSource, error) {
	s := gitSource{label: "index", blobs: make(map[string]string)}
	args := []string{"ls-files", "--stage", "-z", "--"}
	if rev != "" {
		if strings.HasPrefix(rev, "-") || strings.ContainsAny(rev, ":\x00 \t\r\n") {
			return s, fmt.Errorf("expected a commit name for --rev")
		}
		id, err := sliceGit(128, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
		oid := strings.TrimSpace(string(id))
		if err != nil || !sliceOID(oid) {
			return s, fmt.Errorf("cannot resolve --rev %q to one local commit", rev)
		}
		s.label = "commit " + oid[:12]
		args = []string{"ls-tree", "-z", oid, "--"}
	}
	for _, path := range paths {
		name := sliceGitPath(path)
		if !filepath.IsLocal(path) || name == "." {
			return s, fmt.Errorf("Git excerpts need paths below the current directory, got %q", path)
		}
		args = append(args, name)
	}
	// A directory passed as a filename can expand to an entire index.
	data, err := sliceGit(4<<20, args...)
	if err != nil {
		return s, fmt.Errorf("cannot list %s: %w", s.label, err)
	}
	for record := range bytes.SplitSeq(data, []byte{0}) {
		info, name, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			continue
		}
		f := strings.Fields(string(info))
		if len(f) != 3 || (f[0] != "100644" && f[0] != "100755") {
			continue // tree, symlink or submodule
		}
		if rev == "" && f[2] == "0" && sliceOID(f[1]) {
			s.blobs[string(name)] = f[1] // no conflict stages
		} else if rev != "" && f[1] == "blob" && sliceOID(f[2]) {
			s.blobs[string(name)] = f[2]
		}
	}
	return s, nil
}

func sliceOID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s gitSource) read(path string) ([]byte, error) {
	id := s.blobs[sliceGitPath(path)]
	if id == "" {
		return nil, fmt.Errorf("no regular, resolved file at this path in %s", s.label)
	}
	data, err := sliceGit(outline.MaxSize, "cat-file", "blob", id)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", s.label, err)
	}
	return sliceText(data)
}

// Bound both streams. A warning (e.g. ambiguous branch and tag names) is
// reason to stop, and Git diagnostics can contain untrusted path bytes.
type gitCapture struct {
	data  []byte
	limit int
}

func (c *gitCapture) Write(p []byte) (int, error) {
	if len(p) > c.limit-len(c.data) {
		return 0, fmt.Errorf("Git output exceeds %d bytes", c.limit)
	}
	c.data = append(c.data, p...)
	return len(p), nil
}

func sliceGit(limit int, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	flags := []string{"--no-pager", "--no-replace-objects", "--literal-pathspecs",
		"-c", "core.fsmonitor=false", "-c", "core.warnAmbiguousRefs=true"}
	cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	out, diag := gitCapture{limit: limit}, gitCapture{limit: 4096}
	cmd.Stdout, cmd.Stderr = &out, &diag
	if err := cmd.Run(); err != nil || len(diag.data) != 0 {
		return nil, fmt.Errorf("local git %s failed, warned or exceeded %d bytes", args[0], limit)
	}
	return out.data, nil
}
