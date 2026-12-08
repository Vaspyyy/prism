package crux

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCruxBisectFindsOffendingCommitAndSymbol(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	mustWrite := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init", "-q")
	mustWrite("go.mod", "module example.com/bis\n\ngo 1.24\n")
	mustWrite("calc.go", "package bis\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n")
	mustWrite("calc_test.go", "package bis\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "c1: working Add")
	goodHash := runGit("rev-parse", "HEAD")

	mustWrite("notes.txt", "unrelated change\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "c2: add notes")

	mustWrite("calc.go", "package bis\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "c3: break Add")
	badCulprit := runGit("rev-parse", "--short", "HEAD")

	mustWrite("notes.txt", "another unrelated change\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "c4: update notes")
	endHead := runGit("rev-parse", "HEAD")

	oldWd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	var outBuf, errBuf bytes.Buffer
	code := runBisect([]string{goodHash, "HEAD", "--", "go", "test", "./..."}, &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("crux bisect exit %d: stderr=%q\nstdout=%s", code, errBuf.String(), outBuf.String())
	}
	out := outBuf.String()
	for _, want := range []string{
		"crux bisect: first bad commit " + badCulprit,
		"c3: break Add",
		"calc.go:Add",
		"next: recap show " + badCulprit,
		"next: seek calc.go:Add",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("crux bisect output missing %q:\n%s", want, out)
		}
	}
	// Verify repo was cleanly restored to original HEAD.
	if afterHead := runGit("rev-parse", "HEAD"); afterHead != endHead {
		t.Errorf("HEAD not restored after bisect: got %s, want %s", afterHead, endHead)
	}
}
