package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sliceRepo(t *testing.T) func(...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	isolate(t)
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.invalid")
	return git
}

func TestSliceGitChoosesOneVersion(t *testing.T) {
	git := sliceRepo(t)
	const path = "dir here/[a].go"
	const ref = "[a].go:Value"
	body := func(n int) string {
		return fmt.Sprintf("package v\nfunc Value() int {\n\treturn %d\n}\n", n)
	}
	write(t, path, body(1))
	write(t, "dir here/a.go", body(99))
	write(t, "dir here/-note", "first\nsecond\n")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	write(t, path, body(2))
	git("add", ".")
	write(t, path, body(3))
	t.Chdir("dir here")
	for _, tc := range []struct {
		flags  []string
		prefix string
		value  int
	}{
		{nil, "", 3},
		{[]string{"--staged"}, "index\n", 2},
		{[]string{"--rev", "HEAD"}, "commit " + base[:12] + "\n", 1},
		{[]string{"--rev=" + base}, "commit " + base[:12] + "\n", 1},
	} {
		out, diag, status := runSlice(t, append(tc.flags, "--", ref, "./[a].go:3-3", "-note:2-2")...)
		if status != 0 || diag != "" || !strings.HasPrefix(out, tc.prefix+"[a].go:2-4 Value\n") ||
			strings.Count(out, fmt.Sprintf("3 \treturn %d\n", tc.value)) != 1 ||
			strings.Count(out, "return") != 1 || !strings.HasSuffix(out, "2 second\n") {
			t.Errorf("%v: %d %q %q", tc.flags, status, out, diag)
		}
	}
	// A file absent from disk is still available in both Git sources.
	if err := os.Remove("[a].go"); err != nil {
		t.Fatal(err)
	}
	out, diag, status := runSlice(t, "--staged", ref)
	if status != 0 || diag != "" || !strings.Contains(out, "return 2") {
		t.Fatalf("deleted on disk: %d %q %q", status, out, diag)
	}
}

func TestSliceGitTagsFollowContent(t *testing.T) {
	git := sliceRepo(t)
	const body = "func Value() int {\n\treturn 7\n}\n"
	write(t, "v.go", "package v\n"+body)
	git("add", ".")
	git("commit", "-qm", "base")
	write(t, "v.go", "package v\n// moved\n"+body)
	git("add", ".")
	write(t, "v.go", "package v\n"+strings.Replace(body, "7", "9", 1))
	out, diag, status := runSlice(t, "--rev", "HEAD", "--stamp", "v.go:Value", "--budget=1")
	lines := strings.Split(out, "\n")
	if status != 0 || diag != "" || len(lines) < 3 || !strings.Contains(lines[1], "v.go:Value~") {
		t.Fatalf("%d %q %q", status, out, diag)
	}
	fields := strings.Fields(lines[1])
	tag := fields[len(fields)-1]
	out, diag, status = runSlice(t, "--staged", "--stamp", tag)
	if status != 0 || diag != "" || out != "index\nunchanged v.go:3-5 Value\n" {
		t.Fatalf("moved: %d %q %q", status, out, diag)
	}
	out, diag, status = runSlice(t, "--stamp", tag)
	if status != 0 || diag != "" || !strings.Contains(out, "changed v.go:Value~") || !strings.Contains(out, "return 9") {
		t.Fatalf("edited: %d %q %q", status, out, diag)
	}
}

func TestSliceGitNeverFallsBack(t *testing.T) {
	git := sliceRepo(t)
	for path, content := range map[string]string{
		"x": "committed\n", "a/y": "nested\n", "empty": "", "binary": "ab\x00c", "bad": "\xff",
		"big": strings.Repeat("a", 4<<20+1),
	} {
		write(t, path, content)
	}
	link := os.Symlink("x", "link") == nil
	git("add", ".")
	git("commit", "-qm", "base")
	git("branch", "collision")
	git("tag", "collision")
	git("rm", "--cached", "-q", "x")
	write(t, "new", "only on disk\n")
	for _, flags := range [][]string{{"--staged"}, {"--rev", "HEAD"}} {
		refs := []string{"new:1", "a:1", "empty:1", "binary:1", "bad:1", "big:1", "../other:1", filepath.Join(t.TempDir(), "abs:1")}
		if link {
			refs = append(refs, "link:1")
		}
		for _, ref := range refs {
			out, diag, status := runSlice(t, append(flags, ref)...)
			if status != 2 || diag == "" || out != "" {
				t.Errorf("%v %s: %d %q %q", flags, ref, status, out, diag)
			}
		}
	}
	for _, flags := range [][]string{
		{"--staged"}, {"--staged", "--rev=HEAD"}, {"--rev="}, {"--staged", "--no-git"}, {"--rev=HEAD", "--no-git"},
		{"--rev=missing"}, {"--rev=--help"}, {"--rev=HEAD:x"}, {"--rev=collision"}, {"--rev=bad\nname"},
	} {
		out, diag, status := runSlice(t, append(flags, "x:1")...)
		if status != 2 || diag == "" || out != "" {
			t.Errorf("%v: %d %q %q", flags, status, out, diag)
		}
	}
	for _, flag := range []string{"--staged", "--rev=HEAD"} {
		if env, status := runJSON(t, flag, "--json", "x"); status != 2 || env.Error == nil || env.Error.Code != "usage" {
			t.Fatalf("%s without --slice: %d %+v", flag, status, env.Error)
		}
	}
}

func TestSliceGitConflictsAndLiteralPaths(t *testing.T) {
	git := sliceRepo(t)
	write(t, "x", "working\n")
	write(t, "good", "regular\n")
	git("add", ".")
	oid := git("rev-parse", ":x")
	git("rm", "-q", "--cached", "x")
	c := exec.Command("git", "update-index", "--index-info")
	c.Stdin = strings.NewReader("100644 " + oid + " 2\tx\n100644 " + oid + " 3\tx\n")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v %s", err, out)
	}
	out, diag, status := runSlice(t, "--staged", "x:1", "good:1-1")
	if status != 2 || !strings.Contains(diag, "index") || out != "index\ngood:1-1\n1 regular\n" {
		t.Fatalf("conflict: %d %q %q", status, out, diag)
	}
	if err := os.Remove("good"); err != nil {
		t.Fatal(err)
	}
	out, diag, status = runSlice(t, "--staged", "*:1")
	if status != 2 || diag == "" || out != "" {
		t.Fatalf("glob: %d %q %q", status, out, diag)
	}
	t.Setenv("PATH", t.TempDir())
	out, diag, status = runSlice(t, "x:1-1")
	if status != 0 || diag != "" || !strings.Contains(out, "1 working") {
		t.Fatalf("no git: %d %q %q", status, out, diag)
	}
	out, diag, status = runSlice(t, "--staged", "x:1")
	if status != 2 || diag == "" || out != "" {
		t.Fatalf("no git, staged: %d %q %q", status, out, diag)
	}
}
