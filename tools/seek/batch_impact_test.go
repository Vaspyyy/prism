package seek

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestBatchRefReadingAndImpact(t *testing.T) {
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
	mustWrite("go.mod", "module example.com/demo\n\ngo 1.24\n")
	mustWrite("pkg/store.go", `package pkg

// Store holds records.
type Store struct {
	items []string
}

// Add appends an item to Store.
func (s *Store) Add(v string) {
	s.items = append(s.items, v)
}

// Count returns item count.
func Count(s *Store) int {
	return len(s.items)
}
`)
	mustWrite("cmd/app.go", `package main

import "example.com/demo/pkg"

func main() {
	var st pkg.Store
	st.Add("hello")
	_ = pkg.Count(&st)
}
`)
	mustWrite("pkg/store_test.go", `package pkg

import "testing"

func TestStoreAdd(t *testing.T) {
	var s Store
	s.Add("x")
	if Count(&s) != 1 {
		t.Fatal("expected 1")
	}
}
`)

	oldWd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	runSeek := func(args ...string) (int, string, string) {
		var outBuf, errBuf bytes.Buffer
		w := bufio.NewWriter(&outBuf)
		code := run(args, w, &errBuf, false)
		w.Flush()
		return code, outBuf.String(), errBuf.String()
	}

	// 1. Multi-ref batch read (text)
	code, out, errOut := runSeek("--no-context", "pkg/store.go:Store.Add", "pkg/store.go:Count")
	if code != 0 {
		t.Fatalf("batch read exit %d: err=%q\nout=%s", code, errOut, out)
	}
	if !strings.Contains(out, "2 refs") || !strings.Contains(out, "s.items = append") || !strings.Contains(out, "return len(s.items)") {
		t.Errorf("batch read missing expected bodies:\n%s", out)
	}

	// 2. Multi-ref batch read (--json)
	code, out, errOut = runSeek("--no-context", "--json", "pkg/store.go:Store.Add", "pkg/store.go:Count")
	if code != 0 {
		t.Fatalf("batch read --json exit %d: err=%q\nout=%s", code, errOut, out)
	}
	if _, err := report.Check([]byte(out)); err != nil {
		t.Errorf("batch read --json failed report.Check: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pkg/store.go:Store.Add") || !strings.Contains(out, "pkg/store.go:Count") {
		t.Errorf("batch read --json missing refs:\n%s", out)
	}

	// 3. --impact on type Store (should list impl Store.Add, caller main, test TestStoreAdd, and next: crux)
	code, out, errOut = runSeek("--no-context", "--impact", "pkg/store.go:Store")
	if code != 0 {
		t.Fatalf("--impact Store exit %d: err=%q\nout=%s", code, errOut, out)
	}
	for _, want := range []string{"implementations", "pkg/store.go:Store.Add", "callers", "cmd/app.go:main", "tests mentioning Store", "pkg/store_test.go:TestStoreAdd", "next: crux go test"} {
		if !strings.Contains(out, want) {
			t.Errorf("--impact Store missing %q:\n%s", want, out)
		}
	}

	// 4. --impact --json validates against prism/1 envelope
	code, out, errOut = runSeek("--no-context", "--json", "--impact", "pkg/store.go:Count")
	if code != 0 {
		t.Fatalf("--impact Count --json exit %d: err=%q\nout=%s", code, errOut, out)
	}
	if _, err := report.Check([]byte(out)); err != nil {
		t.Errorf("--impact --json failed report.Check: %v\n%s", err, out)
	}
	if !strings.Contains(out, "cmd/app.go:main") || !strings.Contains(out, "pkg/store_test.go:TestStoreAdd") {
		t.Errorf("--impact Count --json missing caller/test:\n%s", out)
	}
}
