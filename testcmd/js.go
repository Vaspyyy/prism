package testcmd

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// jsRerun builds precise rerun commands for vitest, jest, and bun test:
//
//   - vitest / npx vitest / pnpm vitest / yarn vitest -> <head> run <files...> -t '<pattern>'
//   - jest / npx jest / pnpm jest / yarn jest         -> <head> <files...> -t '<pattern>'
//   - bun test                                        -> bun test <files...> -t '<pattern>'
func jsRerun(root, cwd string, argv []string, failed []Failed) (Cmd, bool) {
	runner, head, rest, ok := parseJSRunner(argv)
	if !ok {
		return Cmd{}, false
	}
	var keptFlags []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			break
		}
		// Drop previous filter flags; replace them with the failing tests.
		if a == "-t" || a == "--testNamePattern" || a == "--test-name-pattern" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-t=") || strings.HasPrefix(a, "--testNamePattern=") || strings.HasPrefix(a, "--test-name-pattern=") {
			continue
		}
		if a == "run" && runner == "vitest" {
			continue // we add "run" explicitly so vitest exits instead of watching
		}
		if a == "--watch" || a == "-w" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			keptFlags = append(keptFlags, a)
			// Preserve values of common single-value flags.
			if a == "--config" || a == "-c" || a == "--project" || a == "--reporter" || a == "--timeout" {
				if i+1 < len(rest) {
					i++
					keptFlags = append(keptFlags, rest[i])
				}
			}
		}
	}

	var files []string
	var names []string
	for _, f := range failed {
		if f.Path != "" {
			rel := relPath(root, cwd, f.Path)
			if !slices.Contains(files, rel) {
				files = append(files, rel)
			}
		}
		name := strings.TrimSpace(f.Printed)
		if name == "" {
			name = f.Name
		}
		if name == "" {
			return Cmd{}, false
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return Cmd{}, false
	}

	args := append([]string(nil), head...)
	if runner == "vitest" {
		args = append(args, "run")
	}
	args = append(args, keptFlags...)
	args = append(args, files...)

	var escaped []string
	for _, n := range names {
		escaped = append(escaped, regexp.QuoteMeta(n))
	}
	pat := strings.Join(escaped, "|")
	args = append(args, "-t", pat)

	return Cmd{Args: args, Tests: len(failed)}, true
}

func parseJSRunner(argv []string) (runner string, head, rest []string, ok bool) {
	if len(argv) == 0 {
		return "", nil, nil, false
	}
	base := filepath.Base(argv[0])
	switch base {
	case "vitest":
		return "vitest", argv[:1], argv[1:], true
	case "jest":
		return "jest", argv[:1], argv[1:], true
	case "bun":
		if len(argv) >= 2 && argv[1] == "test" {
			return "bun test", argv[:2], argv[2:], true
		}
		return "", nil, nil, false
	case "npx", "pnpx", "bunx":
		if len(argv) >= 2 {
			sub := filepath.Base(argv[1])
			if sub == "vitest" || sub == "jest" {
				return sub, argv[:2], argv[2:], true
			}
		}
	case "pnpm", "yarn":
		if len(argv) >= 2 {
			sub := argv[1]
			if sub == "vitest" || sub == "jest" {
				return sub, argv[:2], argv[2:], true
			}
			if sub == "exec" && len(argv) >= 3 && (argv[2] == "vitest" || argv[2] == "jest") {
				return argv[2], argv[:3], argv[3:], true
			}
		}
	}
	return "", nil, nil, false
}

func relPath(root, cwd, repoRel string) string {
	if root == "" || cwd == "" {
		return repoRel
	}
	abs := filepath.Join(root, filepath.FromSlash(repoRel))
	if r, err := filepath.Rel(cwd, abs); err == nil {
		return filepath.ToSlash(r)
	}
	return repoRel
}
