//go:build !linux && unix

package probe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNoListenersAndLsofErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tt := range []struct {
		script    string
		wantError bool
	}{
		{"exit 1", false},
		{"echo 'inspection denied' >&2; exit 1", true},
		{"exit 2", true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "lsof"), []byte("#!/bin/sh\n"+tt.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := listListeningPorts(false)
		if len(got) != 0 || (err != nil) != tt.wantError {
			t.Fatalf("%s: entries=%v, error=%v", tt.script, got, err)
		}
	}
}
