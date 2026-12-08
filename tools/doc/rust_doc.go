package doc

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reRustDecl = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?(?:default\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?(fn|struct|enum|trait|type|const|static)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reRustImpl = regexp.MustCompile(`^impl(?:<[^>]*>)?\s+(?:[A-Za-z0-9_:<>]+\s+for\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
	reRustMod  = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_][A-Za-z0-9_]*)\s*;`)
)

func resolveRust(cwd, pkg string, includePrivate bool) (*PackageDoc, error) {
	// Support `crate::submod` syntax.
	crateQuery := pkg
	var subMod string
	if c, rest, ok := strings.Cut(pkg, "::"); ok {
		crateQuery, subMod = c, rest
	}

	// 1. Resolve exact version from Cargo.lock or path dependency from Cargo.toml.
	var version string
	var crateDir string

	if tomlPath := findUp(cwd, "Cargo.toml"); tomlPath != "" {
		if pathDep := parseCargoPathDep(tomlPath, crateQuery); pathDep != "" {
			if !filepath.IsAbs(pathDep) {
				pathDep = filepath.Join(filepath.Dir(tomlPath), pathDep)
			}
			if isDir(pathDep) {
				crateDir = pathDep
				version = "path"
			}
		}
	}

	if crateDir == "" {
		if lockPath := findUp(cwd, "Cargo.lock"); lockPath != "" {
			if v, actualName := parseCargoLockVersion(lockPath, crateQuery); v != "" {
				version = v
				crateDir = findCargoRegistryCrate(actualName, v)
				if crateDir != "" {
					crateQuery = actualName
				}
			}
		}
	}

	// Fallback: search registry for newest matching crate if no lockfile matched.
	if crateDir == "" {
		if dir, v := findCargoRegistryLatest(crateQuery); dir != "" {
			crateDir = dir
			version = v
		}
	}

	if crateDir == "" {
		return nil, fmt.Errorf("crate %q not found in Cargo.lock / Cargo registry", pkg)
	}

	srcDir := filepath.Join(crateDir, "src")
	if !isDir(srcDir) {
		srcDir = crateDir
	}

	var files []string
	if subMod != "" {
		rel := strings.ReplaceAll(subMod, "::", string(filepath.Separator))
		for _, cand := range []string{
			filepath.Join(srcDir, rel+".rs"),
			filepath.Join(srcDir, rel, "mod.rs"),
		} {
			if _, err := os.Stat(cand); err == nil {
				files = append(files, cand)
				break
			}
		}
	}
	if len(files) == 0 {
		files = collectRustFiles(srcDir, 36)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no Rust source files in %s", srcDir)
	}

	pdoc := &PackageDoc{
		Name:      pkg,
		Version:   version,
		Ecosystem: "rust",
		SourceDir: crateDir,
	}

	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		fileDoc, syms := parseRustFile(f, string(data), includePrivate)
		if pdoc.Doc == "" && fileDoc != "" && (filepath.Base(f) == "lib.rs" || len(files) == 1) {
			pdoc.Doc = fileDoc
		}
		pdoc.Symbols = append(pdoc.Symbols, syms...)
	}

	return pdoc, nil
}

func parseCargoLockVersion(lockPath, crate string) (ver, actualName string) {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return "", ""
	}
	wantNorm := normCrate(crate)
	var curName, curVer string
	flush := func() bool {
		if curName != "" && curVer != "" && normCrate(curName) == wantNorm {
			ver = curVer
			actualName = curName
			return true
		}
		return false
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "[[package]]" {
			if flush() {
				return ver, actualName
			}
			curName, curVer = "", ""
			continue
		}
		if strings.HasPrefix(line, "name = ") {
			curName = strings.Trim(strings.TrimPrefix(line, "name = "), `"`)
		} else if strings.HasPrefix(line, "version = ") {
			curVer = strings.Trim(strings.TrimPrefix(line, "version = "), `"`)
		}
	}
	flush()
	return ver, actualName
}

func parseCargoPathDep(tomlPath, crate string) string {
	data, err := os.ReadFile(tomlPath)
	if err != nil {
		return ""
	}
	wantNorm := normCrate(crate)
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#") || !strings.Contains(line, "path") {
			continue
		}
		lhs, rhs, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if normCrate(strings.TrimSpace(lhs)) != wantNorm {
			continue
		}
		if idx := strings.Index(rhs, "path"); idx >= 0 {
			rest := rhs[idx+4:]
			if _, after, ok := strings.Cut(rest, `"`); ok {
				if p, _, ok := strings.Cut(after, `"`); ok {
					return p
				}
			}
		}
	}
	return ""
}

func cargoRegistrySrcDirs() []string {
	cargoHome := os.Getenv("CARGO_HOME")
	if cargoHome == "" {
		home, _ := os.UserHomeDir()
		cargoHome = filepath.Join(home, ".cargo")
	}
	srcRoot := filepath.Join(cargoHome, "registry", "src")
	entries, err := os.ReadDir(srcRoot)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(srcRoot, e.Name()))
		}
	}
	return dirs
}

func findCargoRegistryCrate(name, ver string) string {
	for _, regDir := range cargoRegistrySrcDirs() {
		for _, candName := range []string{name, strings.ReplaceAll(name, "_", "-"), strings.ReplaceAll(name, "-", "_")} {
			cand := filepath.Join(regDir, candName+"-"+ver)
			if isDir(cand) {
				return cand
			}
		}
	}
	return ""
}

func findCargoRegistryLatest(name string) (string, string) {
	wantNorm := normCrate(name)
	var bestDir, bestVer string
	for _, regDir := range cargoRegistrySrcDirs() {
		entries, err := os.ReadDir(regDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			en := e.Name()
			// Split at last '-' followed by a digit.
			idx := strings.LastIndex(en, "-")
			for idx > 0 && (idx+1 >= len(en) || en[idx+1] < '0' || en[idx+1] > '9') {
				idx = strings.LastIndex(en[:idx], "-")
			}
			if idx <= 0 {
				continue
			}
			cn, cv := en[:idx], en[idx+1:]
			if normCrate(cn) == wantNorm {
				if bestDir == "" || cv > bestVer {
					bestDir = filepath.Join(regDir, en)
					bestVer = cv
				}
			}
		}
	}
	return bestDir, bestVer
}

func collectRustFiles(srcDir string, maxFiles int) []string {
	var out []string
	seen := make(map[string]bool)
	queue := []string{}
	for _, root := range []string{filepath.Join(srcDir, "lib.rs"), filepath.Join(srcDir, "main.rs")} {
		if _, err := os.Stat(root); err == nil {
			queue = append(queue, root)
			seen[root] = true
		}
	}
	for len(queue) > 0 && len(out) < maxFiles {
		cur := queue[0]
		queue = queue[1:]
		out = append(out, cur)
		data, err := os.ReadFile(cur)
		if err != nil {
			continue
		}
		dir := filepath.Dir(cur)
		stem := strings.TrimSuffix(filepath.Base(cur), ".rs")
		subBase := dir
		if stem != "lib" && stem != "main" && stem != "mod" {
			subBase = filepath.Join(dir, stem)
		}
		for _, line := range strings.Split(string(data), "\n") {
			m := reRustMod.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil {
				continue
			}
			modName := m[1]
			for _, cand := range []string{
				filepath.Join(subBase, modName+".rs"),
				filepath.Join(subBase, modName, "mod.rs"),
			} {
				if !seen[cand] {
					if _, err := os.Stat(cand); err == nil {
						seen[cand] = true
						queue = append(queue, cand)
						break
					}
				}
			}
		}
	}
	return out
}

func parseRustFile(filePath, content string, includePrivate bool) (string, []Symbol) {
	lines := strings.Split(content, "\n")
	var fileDocLines []string
	var docBuf []string
	var syms []Symbol
	typeIdx := make(map[string]int)

	depth := 0
	implType := ""
	implDepth := -1

	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "//!") {
			fileDocLines = append(fileDocLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "//!")))
			continue
		}
		if strings.HasPrefix(trimmed, "///") {
			docBuf = append(docBuf, strings.TrimSpace(strings.TrimPrefix(trimmed, "///")))
			continue
		}
		if strings.HasPrefix(trimmed, "#[") || trimmed == "" {
			if trimmed == "" {
				docBuf = nil
			}
			continue
		}

		// Track enclosing impl block.
		if depth == 0 {
			if m := reRustImpl.FindStringSubmatch(trimmed); m != nil && strings.Contains(trimmed, "{") {
				implType = m[1]
				implDepth = 1
			}
		}

		if m := reRustDecl.FindStringSubmatch(trimmed); m != nil {
			isPub := strings.HasPrefix(strings.TrimSpace(m[1]), "pub")
			inImpl := implType != "" && depth == implDepth
			if (depth == 0 || inImpl) && (includePrivate || isPub) {
				kind := m[2]
				name := m[3]
				if kind == "fn" {
					if inImpl {
						kind = "method"
						name = implType + "." + name
					} else {
						kind = "func"
					}
				}
				sig := collectSignature(lines, i, "{", ";")
				sym := Symbol{
					Name: name,
					Kind: kind,
					Sig:  sig,
					Doc:  strings.Join(docBuf, "\n"),
					File: filePath,
					Line: i + 1,
				}
				if kind == "struct" || kind == "enum" || kind == "trait" {
					typeIdx[name] = len(syms)
				}
				if inImpl {
					if idx, ok := typeIdx[implType]; ok {
						syms[idx].Members = append(syms[idx].Members, sig)
					}
				}
				syms = append(syms, sym)
			}
			docBuf = nil
		} else if !strings.HasPrefix(trimmed, "//") {
			docBuf = nil
		}

		depth += strings.Count(trimmed, "{") - strings.Count(trimmed, "}")
		if depth < 0 {
			depth = 0
		}
		if implDepth >= 0 && depth < implDepth {
			implType = ""
			implDepth = -1
		}
	}
	return strings.Join(fileDocLines, "\n"), syms
}

func collectSignature(lines []string, start int, stopTokens ...string) string {
	var parts []string
	for i := start; i < len(lines) && i < start+8; i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			break
		}
		parts = append(parts, t)
		for _, tok := range stopTokens {
			if idx := strings.Index(t, tok); idx >= 0 {
				joined := strings.Join(parts, " ")
				if cut := strings.Index(joined, "{"); cut >= 0 {
					joined = strings.TrimSpace(joined[:cut])
				}
				return strings.TrimSuffix(strings.Join(strings.Fields(joined), " "), ";")
			}
		}
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

func normCrate(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "-", "_"))
}
