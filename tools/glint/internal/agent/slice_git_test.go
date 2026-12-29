package agent

import (
	"os"
	"os/exec"
	"testing"
)

func TestSlicePinsIndexBeforeReadingBlobs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	paths := []string{"a", "b"}
	stage := func(value string) {
		t.Helper()
		for _, name := range paths {
			if err := os.WriteFile(name, []byte(name+value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		git("add", ".")
	}
	stage("1")
	before, err := openGitSource(paths, "")
	if err != nil {
		t.Fatal(err)
	}
	for i, path := range paths {
		if i == 1 {
			stage("2")
		}
		got, err := before.read(path)
		if err != nil || string(got) != path+"1" {
			t.Fatalf("snapshot %s: %q, %v", path, got, err)
		}
	}
	after, err := openGitSource(paths, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := after.read("b")
	if err != nil || string(got) != "b2" {
		t.Fatalf("next invocation: %q, %v", got, err)
	}
}
