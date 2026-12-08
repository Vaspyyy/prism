package splice

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpliceCheckPassAndAtomicRollback(t *testing.T) {
	dir := t.TempDir()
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
	mustWrite("go.mod", "module example.com/chk\n\ngo 1.24\n")
	origSrc := `package chk

func Add(a, b int) int {
	return a + b
}
`
	mustWrite("calc.go", origSrc)
	mustWrite("calc_test.go", `package chk

import "testing"

func TestAdd(t *testing.T) {
	if Add(2, 3) != 5 {
		t.Fatalf("got %d, want 5", Add(2, 3))
	}
}
`)

	oldWd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	runSplice := func(stdin string, args ...string) (int, string) {
		var buf bytes.Buffer
		w := bufio.NewWriter(&buf)
		code := run(args, strings.NewReader(stdin), false, w, false)
		w.Flush()
		return code, buf.String()
	}

	// 1. Failing edit scoped by ref `calc.go:Add`: must report crux failure + `in` ref AND atomically roll back calc.go!
	badBlock := "calc.go:Add\n<<<<<<< SEARCH\n\treturn a + b\n=======\n\treturn a - b\n>>>>>>> REPLACE\n"
	code, out := runSplice(badBlock, "--check", "go test ./...")
	if code == 0 {
		t.Fatalf("expected non-zero exit for failing check, got 0:\n%s", out)
	}
	if !strings.Contains(out, "rolled back 1 file") {
		t.Errorf("expected rollback notice in output:\n%s", out)
	}
	if !strings.Contains(out, "TestAdd") {
		t.Errorf("expected crux failing test report:\n%s", out)
	}
	gotAfterFail, err := os.ReadFile(filepath.Join(dir, "calc.go"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotAfterFail) != origSrc {
		t.Fatalf("calc.go was not rolled back!\ngot:\n%s\nwant:\n%s", gotAfterFail, origSrc)
	}

	// 2. Passing edit scoped by ref `calc.go:Add`: must keep edit and exit 0.
	goodBlock := "calc.go:Add\n<<<<<<< SEARCH\n\treturn a + b\n=======\n\tsum := a + b\n\treturn sum\n>>>>>>> REPLACE\n"
	code, out = runSplice(goodBlock, "--check", "go test ./...")
	if code != 0 {
		t.Fatalf("expected exit 0 for passing check, got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "ok") {
		t.Errorf("expected crux ok verdict:\n%s", out)
	}
	gotAfterPass, _ := os.ReadFile(filepath.Join(dir, "calc.go"))
	if !strings.Contains(string(gotAfterPass), "sum := a + b") {
		t.Fatalf("calc.go edit was not preserved:\n%s", gotAfterPass)
	}
}
