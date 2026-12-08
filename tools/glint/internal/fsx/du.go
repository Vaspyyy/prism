package fsx

import (
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/Vaspyyy/prism/tools/glint/internal/walk"
)

// Regen describes a folder of regenerable build output or caches.
type Regen struct {
	Path string // relative to the listed directory
	Size int64
	Hint string // how it comes back, e.g. "cargo clean"
}

var regenerable = map[string]string{
	"target": "cargo clean", "cargo-target": "cargo clean",
	"node_modules": "npm install restores it", ".next": "next build recreates it", ".nuxt": "nuxt build recreates it",
	".godot": "Godot reimports it", ".import": "Godot reimports it",
	"__pycache__": "safe to delete", ".mypy_cache": "safe to delete", ".pytest_cache": "safe to delete",
	".ruff_cache": "safe to delete", ".tox": "tox recreates it", ".venv": "pip install restores it", "venv": "pip install restores it",
	".gradle": "gradle recreates it", ".kotlin": "gradle recreates it", "build": "a rebuild recreates it",
	"dist": "a rebuild recreates it", ".cache": "safe to delete", ".parcel-cache": "safe to delete", ".turbo": "safe to delete",
}

var (
	regenSetOnce sync.Once
	regenSet     map[string]bool
)

func getRegenerableSet() map[string]bool {
	regenSetOnce.Do(func() {
		m := make(map[string]bool, len(regenerable))
		for k := range regenerable {
			m[k] = true
		}
		regenSet = m
	})
	return regenSet
}

// RegenHint reports whether a folder name is regenerable and how.
func RegenHint(name string) (string, bool) {
	h, ok := regenerable[name]
	return h, ok
}

// DiskUsage measures every entry like du (allocated blocks, hardlinks counted
// once) and finds the regenerable folders inside them. Sets DiskSize/Regen.
func DiskUsage(es []*Entry) []Regen {
	if len(es) == 0 {
		return nil
	}
	var rootDir string
	byName := make(map[string]*Entry, len(es))
	for _, e := range es {
		if e.Name == "." || e.Name == ".." {
			continue
		}
		if rootDir == "" {
			rootDir = filepath.Dir(e.Abs)
		}
		byName[e.Name] = e
	}
	if len(byName) == 0 {
		return nil
	}
	tops, err := walk.DiskUsage(rootDir, walk.DUOptions{
		RegenDirs:  getRegenerableSet(),
		TrackRegen: true,
		Ignore: func(name string) bool {
			return byName[name] == nil
		},
	})
	if err != nil {
		return nil
	}
	var regens []Regen
	for _, t := range tops {
		e := byName[t.Name]
		if e == nil {
			continue
		}
		e.DiskSize, e.Regen, e.HasDisk = t.Size, t.Regen, true
		for path, size := range t.Regens {
			base := filepath.Base(path)
			hint := regenerable[base]
			if base == "target" {
				if _, err := os.Stat(filepath.Join(rootDir, filepath.Dir(path), "Cargo.toml")); err != nil {
					hint = "build output"
				}
			}
			regens = append(regens, Regen{Path: path, Size: size, Hint: hint})
		}
	}
	sort.Slice(regens, func(i, j int) bool { return regens[i].Size > regens[j].Size })
	return regens
}
