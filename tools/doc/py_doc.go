package doc

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	rePyClass = regexp.MustCompile(`^class\s+([A-Za-z_][A-Za-z0-9_]*)(?:\(([^)]*)\))?\s*:`)
	rePyDef   = regexp.MustCompile(`^(async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
)

func resolvePython(cwd, pkg string, includePrivate bool) (*PackageDoc, error) {
	spDirs := findPythonSitePackages(cwd)
	if len(spDirs) == 0 {
		return nil, fmt.Errorf("no Python .venv or site-packages found")
	}

	parts := strings.Split(pkg, ".")
	topPkg := parts[0]
	relPath := filepath.Join(parts...)

	var srcDir string
	var files []string
	var version string

	for _, sp := range spDirs {
		// Try PEP 561 stubs first (`<pkg>-stubs`), then normal package dir or .py file.
		var candidates []string
		if len(parts) == 1 {
			candidates = []string{
				filepath.Join(sp, topPkg+"-stubs", "__init__.pyi"),
				filepath.Join(sp, topPkg, "__init__.pyi"),
				filepath.Join(sp, topPkg, "__init__.py"),
				filepath.Join(sp, topPkg+".pyi"),
				filepath.Join(sp, topPkg+".py"),
			}
		} else {
			candidates = []string{
				filepath.Join(sp, topPkg+"-stubs", filepath.Join(parts[1:]...)+".pyi"),
				filepath.Join(sp, relPath+".pyi"),
				filepath.Join(sp, relPath, "__init__.pyi"),
				filepath.Join(sp, relPath+".py"),
				filepath.Join(sp, relPath, "__init__.py"),
			}
		}
		for _, cand := range candidates {
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				files = append(files, cand)
				srcDir = filepath.Dir(cand)
				version = readPyDistVersion(sp, topPkg)
				break
			}
		}
		if len(files) > 0 {
			break
		}
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("package %q not found in site-packages", pkg)
	}

	pdoc := &PackageDoc{
		Name:      pkg,
		Version:   version,
		Ecosystem: "py",
		SourceDir: srcDir,
	}

	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		modDoc, syms := parsePythonFile(f, string(data), includePrivate)
		if pdoc.Doc == "" {
			pdoc.Doc = modDoc
		}
		pdoc.Symbols = append(pdoc.Symbols, syms...)
	}

	return pdoc, nil
}

func findVenv(cwd string) string {
	if v := os.Getenv("VIRTUAL_ENV"); v != "" && isDir(v) {
		return v
	}
	for _, name := range []string{".venv", "venv", ".env"} {
		if p := findUp(cwd, name); p != "" && isDir(p) {
			return p
		}
	}
	if v := os.Getenv("CONDA_PREFIX"); v != "" && isDir(v) {
		return v
	}
	return ""
}

func findPythonSitePackages(cwd string) []string {
	var roots []string
	if v := os.Getenv("VIRTUAL_ENV"); v != "" {
		roots = append(roots, v)
	}
	for _, name := range []string{".venv", "venv"} {
		if p := findUp(cwd, name); p != "" {
			roots = append(roots, p)
		}
	}
	if v := os.Getenv("CONDA_PREFIX"); v != "" {
		roots = append(roots, v)
	}

	var out []string
	seen := make(map[string]bool)
	for _, root := range roots {
		for _, pattern := range []string{
			filepath.Join(root, "lib", "python*", "site-packages"),
			filepath.Join(root, "Lib", "site-packages"),
		} {
			matches, _ := filepath.Glob(pattern)
			for _, m := range matches {
				if isDir(m) && !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func readPyDistVersion(sitePackages, pkg string) string {
	norm := strings.ToLower(strings.ReplaceAll(pkg, "-", "_"))
	entries, err := os.ReadDir(sitePackages)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasSuffix(e.Name(), ".dist-info") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".dist-info")
		namePart, verPart, ok := strings.Cut(base, "-")
		if !ok {
			continue
		}
		if strings.ToLower(strings.ReplaceAll(namePart, "-", "_")) != norm {
			continue
		}
		// Prefer Version: header from METADATA if readable.
		if data, err := os.ReadFile(filepath.Join(sitePackages, e.Name(), "METADATA")); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "Version:") {
					return strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
				}
			}
		}
		return verPart
	}
	return ""
}

func parsePythonFile(filePath, content string, includePrivate bool) (string, []Symbol) {
	lines := strings.Split(content, "\n")
	var syms []Symbol
	var modDoc string

	// Module docstring at top of file.
	for i := 0; i < len(lines) && i < 10; i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, `"""`) || strings.HasPrefix(t, `'''`) {
			modDoc, _ = readPyDocstring(lines, i)
		}
		break
	}

	curClass := ""
	curClassIdx := -1
	curClassIndent := -1

	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
		if curClass != "" && indent <= curClassIndent {
			curClass = ""
			curClassIdx = -1
			curClassIndent = -1
		}

		if indent == 0 {
			if m := rePyClass.FindStringSubmatch(trimmed); m != nil {
				name := m[1]
				if includePrivate || !strings.HasPrefix(name, "_") {
					sig := strings.TrimSuffix(trimmed, ":")
					docStr := peekNextPyDocstring(lines, i+1)
					curClass = name
					curClassIndent = indent
					curClassIdx = len(syms)
					syms = append(syms, Symbol{
						Name: name,
						Kind: "class",
						Sig:  sig,
						Doc:  docStr,
						File: filePath,
						Line: i + 1,
					})
				}
				continue
			}
		}

		if m := rePyDef.FindStringSubmatch(trimmed); m != nil {
			name := m[2]
			isPublic := !strings.HasPrefix(name, "_") || name == "__init__"
			if indent == 0 && (includePrivate || !strings.HasPrefix(name, "_")) {
				sig, endLine := collectPyDefSig(lines, i)
				docStr := peekNextPyDocstring(lines, endLine+1)
				syms = append(syms, Symbol{
					Name: name,
					Kind: "func",
					Sig:  sig,
					Doc:  docStr,
					File: filePath,
					Line: i + 1,
				})
			} else if curClass != "" && indent > curClassIndent && indent <= curClassIndent+4 && (includePrivate || isPublic) {
				sig, endLine := collectPyDefSig(lines, i)
				docStr := peekNextPyDocstring(lines, endLine+1)
				if curClassIdx >= 0 {
					syms[curClassIdx].Members = append(syms[curClassIdx].Members, sig)
				}
				syms = append(syms, Symbol{
					Name: curClass + "." + name,
					Kind: "method",
					Sig:  sig,
					Doc:  docStr,
					File: filePath,
					Line: i + 1,
				})
			}
		}
	}

	return modDoc, syms
}

func collectPyDefSig(lines []string, start int) (string, int) {
	var parts []string
	end := start
	for i := start; i < len(lines) && i < start+10; i++ {
		t := strings.TrimSpace(lines[i])
		parts = append(parts, t)
		end = i
		if strings.HasSuffix(t, ":") || strings.HasSuffix(t, "...") {
			break
		}
	}
	sig := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	sig = strings.TrimSuffix(sig, " ...")
	sig = strings.TrimSuffix(sig, ":")
	return sig, end
}

func peekNextPyDocstring(lines []string, start int) string {
	for i := start; i < len(lines) && i < start+4; i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, `"""`) || strings.HasPrefix(t, `'''`) || strings.HasPrefix(t, `r"""`) || strings.HasPrefix(t, `r'''`) {
			doc, _ := readPyDocstring(lines, i)
			return doc
		}
		return ""
	}
	return ""
}

func readPyDocstring(lines []string, start int) (string, int) {
	t := strings.TrimSpace(lines[start])
	t = strings.TrimPrefix(t, "r")
	quote := `"""`
	if strings.HasPrefix(t, `'''`) {
		quote = `'''`
	}
	rest := strings.TrimPrefix(t, quote)
	if idx := strings.Index(rest, quote); idx >= 0 {
		return strings.TrimSpace(rest[:idx]), start
	}
	var out []string
	if s := strings.TrimSpace(rest); s != "" {
		out = append(out, s)
	}
	for i := start + 1; i < len(lines) && i < start+20; i++ {
		line := strings.TrimSpace(lines[i])
		if idx := strings.Index(line, quote); idx >= 0 {
			if s := strings.TrimSpace(line[:idx]); s != "" {
				out = append(out, s)
			}
			return strings.Join(out, "\n"), i
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n"), start
}
