package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func runInstallLinks(args []string, stdout, stderr io.Writer) int {
	var targetDir string
	dryRun := false
	checkOnly := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprintln(stdout, "usage: prism install-links [dir] [--dir DIR] [--check] [--dry-run]")
			return 0
		case a == "--dry-run" || a == "-n":
			dryRun = true
		case a == "--check":
			checkOnly = true
		case a == "--dir" && i+1 < len(args):
			i++
			targetDir = args[i]
		case strings.HasPrefix(a, "--dir="):
			targetDir = strings.TrimPrefix(a, "--dir=")
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "prism install-links: unknown flag %s\n", a)
			return 2
		default:
			targetDir = a
		}
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "prism install-links: %v\n", err)
		return 1
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	exeDir := filepath.Dir(exe)
	if targetDir == "" {
		targetDir = exeDir
	} else {
		if abs, err := filepath.Abs(targetDir); err == nil {
			targetDir = abs
		}
	}

	if !checkOnly && !dryRun {
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			fmt.Fprintf(stderr, "prism install-links: %v\n", err)
			return 1
		}
	}

	linkTarget := exe
	if sameDir(targetDir, exeDir) {
		linkTarget = filepath.Base(exe)
	}

	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}

	missing := 0
	for _, t := range allTools {
		if !t.symlink {
			continue
		}
		linkPath := filepath.Join(targetDir, t.name+suffix)
		cur, lerr := os.Readlink(linkPath)
		if lerr == nil && (cur == linkTarget || cur == exe) {
			fmt.Fprintf(stdout, "ok      %s -> %s\n", linkPath, cur)
			continue
		}
		if checkOnly {
			missing++
			fmt.Fprintf(stdout, "missing %s (want -> %s)\n", linkPath, linkTarget)
			continue
		}
		if dryRun {
			fmt.Fprintf(stdout, "would   %s -> %s\n", linkPath, linkTarget)
			continue
		}
		// Atomically replace existing file/symlink via temp symlink + rename.
		tmp := fmt.Sprintf("%s.prism-tmp-%d", linkPath, os.Getpid())
		_ = os.Remove(tmp)
		if err := os.Symlink(linkTarget, tmp); err != nil {
			fmt.Fprintf(stderr, "prism install-links: %s: %v\n", linkPath, err)
			return 1
		}
		if err := os.Rename(tmp, linkPath); err != nil {
			_ = os.Remove(tmp)
			fmt.Fprintf(stderr, "prism install-links: %s: %v\n", linkPath, err)
			return 1
		}
		fmt.Fprintf(stdout, "linked  %s -> %s\n", linkPath, linkTarget)
	}

	if checkOnly && missing > 0 {
		return 1
	}
	return 0
}

func sameDir(a, b string) bool {
	ra, ea := filepath.EvalSymlinks(a)
	rb, eb := filepath.EvalSymlinks(b)
	if ea == nil && eb == nil {
		return ra == rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
