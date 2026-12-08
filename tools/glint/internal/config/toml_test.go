package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
)

func TestParseTOMLFeatures(t *testing.T) {
	src := `
# comment
theme = "nord"
classify = true
no-git = false
budget = 150
ignore = ["*.pyc", "__pycache__",]

[themes.midnight]
extends = "catppuccin"
blue = "#7aa2f7"
purple = '#bb9af7'
`
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var got [][2]string
	setter := funcSetter(func(k, v string) error {
		got = append(got, [2]string{k, v})
		return nil
	})
	if err := Load(p, false, setter); err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := [][2]string{
		{"budget", "150"},
		{"classify", "true"},
		{"ignore", "*.pyc"},
		{"ignore", "__pycache__"},
		{"theme", "nord"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	pal, err := theme.Lookup("midnight")
	if err != nil {
		t.Fatalf("theme.Lookup(midnight): %v", err)
	}
	if pal[theme.Blue] != "#7aa2f7" || pal[theme.Purple] != "#bb9af7" {
		t.Errorf("midnight palette: blue=%q purple=%q", pal[theme.Blue], pal[theme.Purple])
	}
	if _, err := theme.Lookup("terminal"); err != nil {
		t.Errorf("built-in terminal theme missing: %v", err)
	}
}

type funcSetter func(name, value string) error

func (f funcSetter) Set(name, value string) error { return f(name, value) }
