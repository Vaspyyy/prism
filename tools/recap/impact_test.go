package recap

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestRecapImpactReportsSigChangeCallersAndTests(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	mustWrite := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init", "-q")
	mustWrite("go.mod", "module example.com/imp\n\ngo 1.24\n")
	mustWrite("calc.go", "package imp\n\nfunc Compute(x int) int {\n\treturn x + 1\n}\n")
	mustWrite("caller.go", "package imp\n\nfunc Use() int {\n\treturn Compute(5)\n}\n")
	mustWrite("calc_test.go", "package imp\n\nimport \"testing\"\n\nfunc TestCompute(t *testing.T) {\n\tif Compute(2) != 3 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "initial")

	// Modify Compute's signature without updating caller.go!
	mustWrite("calc.go", "package imp\n\nfunc Compute(x, y int) int {\n\treturn x + y\n}\n")

	oldWd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	// Capture stdout from run()
	capture := func(args ...string) (int, string) {
		oldOut := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		code := run(args)
		w.Close()
		os.Stdout = oldOut
		var buf strings.Builder
		b := make([]byte, 4096)
		for {
			n, err := r.Read(b)
			if n > 0 {
				buf.Write(b[:n])
			}
			if err != nil {
				break
			}
		}
		r.Close()
		return code, buf.String()
	}

	code, out := capture("--no-context", "--impact")
	if code != 0 {
		t.Fatalf("recap --impact exit %d:\n%s", code, out)
	}
	for _, want := range []string{"calc.go:Compute", "[signature changed]", "un-updated callers", "caller.go:Use", "calc_test.go:TestCompute", "next: crux go test"} {
		if !strings.Contains(out, want) {
			t.Errorf("recap --impact missing %q:\n%s", want, out)
		}
	}

	code, jsonOut := capture("--no-context", "--json", "--impact")
	if code != 0 {
		t.Fatalf("recap --json --impact exit %d:\n%s", code, jsonOut)
	}
	if _, err := report.Check([]byte(jsonOut)); err != nil {
		t.Errorf("recap --json --impact failed report.Check: %v\n%s", err, jsonOut)
	}
	if !strings.Contains(jsonOut, `"sig_changed": true`) || !strings.Contains(jsonOut, "caller.go:Use") {
		t.Errorf("recap --json --impact missing fields:\n%s", jsonOut)
	}
}
