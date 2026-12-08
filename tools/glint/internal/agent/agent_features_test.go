package agent

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodeAndExtFiltering(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	write(t, filepath.Join(dir, "src", "app.go"), "package src\n\nfunc Run() {}\n")
	write(t, filepath.Join(dir, "src", "lib.rs"), "pub fn run() {}\n")
	write(t, filepath.Join(dir, "assets", "hero.png"), "\x89PNG\r\n\x1a\n")
	write(t, filepath.Join(dir, "data", "dump.jsonl"), "{\"a\":1}\n")

	var codeBuf bytes.Buffer
	Run(&codeBuf, []string{dir}, Options{NoGit: true, OnlyCode: true})
	codeOut := codeBuf.String()
	for _, want := range []string{"code files only", "app.go", "lib.rs"} {
		if !strings.Contains(codeOut, want) {
			t.Errorf("--code missing %q in:\n%s", want, codeOut)
		}
	}
	for _, banned := range []string{"hero.png", "dump.jsonl", "assets/", "data/"} {
		if strings.Contains(codeOut, banned) {
			t.Errorf("--code should omit %q in:\n%s", banned, codeOut)
		}
	}

	var extBuf bytes.Buffer
	Run(&extBuf, []string{dir}, Options{NoGit: true, Exts: []string{".rs"}})
	extOut := extBuf.String()
	if !strings.Contains(extOut, "ext: rs") || !strings.Contains(extOut, "lib.rs") || strings.Contains(extOut, "app.go") {
		t.Errorf("--ext .rs unexpected output:\n%s", extOut)
	}
}

func TestCommandsHeaderAndNextHints(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module example.com/demo\n\ngo 1.26\n")
	write(t, filepath.Join(dir, "Makefile"), "test:\n\tgo test ./...\nbuild:\n\tgo build .\n")
	var big strings.Builder
	big.WriteString("package main\n\n")
	for i := range 260 {
		fmt.Fprintf(&big, "func f%d() {}\n", i)
	}
	write(t, filepath.Join(dir, "big.go"), big.String())

	var buf bytes.Buffer
	Run(&buf, []string{dir}, Options{NoGit: true})
	out := buf.String()
	if !strings.Contains(out, "commands: make test, build\n") {
		t.Errorf("missing commands line in:\n%s", out)
	}
	if !strings.Contains(out, "next: glint -A ") || !strings.Contains(out, "outline largest file (262L)") {
		t.Errorf("missing next outline hint in:\n%s", out)
	}
}
