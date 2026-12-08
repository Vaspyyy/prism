package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte(".PHONY: test build\nVAR := 1\nbuild:\n\tgo build .\ntest:\n\tgo test ./...\nlint:\n\tgolangci-lint run\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"prebuild":"echo pre","dev":"vite","build":"vite build","test":"vitest"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, "pnpm-lock.yaml"), []byte("lockfileVersion: 9\n"), 0o644)

	got := Commands(dir, []string{"Makefile", "package.json", "pnpm-lock.yaml"})
	for _, want := range []string{"make test, build, lint", "pnpm test, build, dev"} {
		if !strings.Contains(got, want) {
			t.Errorf("Commands() = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "prebuild") || strings.Contains(got, "VAR") {
		t.Errorf("Commands() leaked private/var entry: %q", got)
	}
}

func TestCommandsJustfileAndTaskfile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "justfile"), []byte("set dotenv-load\n_helper:\n\techo hi\ntest:\n\tcargo test\nbuild target:\n\tcargo build\n"), 0o644)
	got := Commands(dir, []string{"justfile"})
	if got != "just test, build" {
		t.Errorf("justfile Commands() = %q, want %q", got, "just test, build")
	}

	dir2 := t.TempDir()
	os.WriteFile(filepath.Join(dir2, "Taskfile.yml"), []byte("version: '3'\ntasks:\n  lint:\n    cmds: [echo]\n  test:\n    cmds: [echo]\n  _internal:\n    cmds: [echo]\n"), 0o644)
	got2 := Commands(dir2, []string{"Taskfile.yml"})
	if got2 != "task test, lint" {
		t.Errorf("Taskfile Commands() = %q, want %q", got2, "task test, lint")
	}
}
