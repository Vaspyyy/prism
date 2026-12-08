package doc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reTSExport   = regexp.MustCompile(`^(?:export\s+)?(?:declare\s+)?(?:default\s+)?(?:abstract\s+)?(?:async\s+)?(function|class|interface|type|enum|const|let|var|namespace)\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	reTSReExport = regexp.MustCompile(`^export\s+(?:\*|\{[^}]*\})\s+from\s+['"]([^'"]+)['"]`)
)

func resolveJS(cwd, pkg string, includePrivate bool) (*PackageDoc, error) {
	nmDir := findNodeModule(cwd, pkg)
	typesDir := ""
	if nmDir == "" {
		// Try @types/<pkg> directly.
		typesName := "@types/" + strings.TrimPrefix(strings.ReplaceAll(pkg, "/", "__"), "@")
		nmDir = findNodeModule(cwd, typesName)
	} else {
		typesName := "@types/" + strings.TrimPrefix(strings.ReplaceAll(pkg, "/", "__"), "@")
		typesDir = findNodeModule(cwd, typesName)
	}
	if nmDir == "" {
		return nil, fmt.Errorf("package %q not found in node_modules", pkg)
	}

	version, entryFiles := resolveJSEntries(nmDir, typesDir)
	if len(entryFiles) == 0 {
		return nil, fmt.Errorf("no .d.ts or JS entry files found in %s", nmDir)
	}

	// Follow single-level local relative re-exports from entry .d.ts files.
	files := expandTSReExports(entryFiles, 24)

	pdoc := &PackageDoc{
		Name:      pkg,
		Version:   version,
		Ecosystem: "js",
		SourceDir: nmDir,
	}

	seen := make(map[string]bool)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, sym := range parseTSFile(f, string(data), includePrivate) {
			key := sym.Kind + ":" + sym.Name
			if seen[key] {
				continue
			}
			seen[key] = true
			pdoc.Symbols = append(pdoc.Symbols, sym)
		}
	}

	return pdoc, nil
}

func findNodeModule(start, pkg string) string {
	dir := start
	for {
		cand := filepath.Join(dir, "node_modules", filepath.FromSlash(pkg))
		if isDir(cand) {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func resolveJSEntries(pkgDir, typesDir string) (string, []string) {
	var ver string
	var candidates []string

	readPkgJSON := func(dir string) {
		data, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err != nil {
			return
		}
		var meta struct {
			Version string `json:"version"`
			Types   string `json:"types"`
			Typings string `json:"typings"`
			Main    string `json:"main"`
			Module  string `json:"module"`
			Exports any    `json:"exports"`
		}
		if json.Unmarshal(data, &meta) != nil {
			return
		}
		if ver == "" && meta.Version != "" {
			ver = meta.Version
		}
		addRel := func(rel string) {
			if rel == "" {
				return
			}
			full := filepath.Join(dir, filepath.FromSlash(rel))
			if fi, err := os.Stat(full); err == nil && !fi.IsDir() {
				candidates = append(candidates, full)
			}
		}
		addRel(meta.Types)
		addRel(meta.Typings)
		if expMap, ok := meta.Exports.(map[string]any); ok {
			if dot, ok := expMap["."].(map[string]any); ok {
				if t, ok := dot["types"].(string); ok {
					addRel(t)
				}
				if imp, ok := dot["import"].(map[string]any); ok {
					if t, ok := imp["types"].(string); ok {
						addRel(t)
					}
				}
			}
			if t, ok := expMap["types"].(string); ok {
				addRel(t)
			}
		}
		for _, fallback := range []string{"index.d.ts", "index.d.mts", "dist/index.d.ts"} {
			addRel(fallback)
		}
		if len(candidates) == 0 {
			addRel(meta.Module)
			addRel(meta.Main)
			addRel("index.ts")
			addRel("index.js")
		}
	}

	readPkgJSON(pkgDir)
	if len(candidates) == 0 && typesDir != "" {
		readPkgJSON(typesDir)
	}

	// Deduplicate preserving priority order.
	var out []string
	seen := make(map[string]bool)
	for _, c := range candidates {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return ver, out
}

func expandTSReExports(entries []string, maxFiles int) []string {
	var out []string
	seen := make(map[string]bool)
	queue := append([]string(nil), entries...)
	for _, e := range entries {
		seen[e] = true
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
		for _, line := range strings.Split(string(data), "\n") {
			m := reTSReExport.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil {
				continue
			}
			target := m[1]
			if !strings.HasPrefix(target, ".") {
				continue
			}
			base := filepath.Join(dir, filepath.FromSlash(target))
			for _, cand := range []string{
				base,
				base + ".d.ts",
				base + ".d.mts",
				base + ".ts",
				strings.TrimSuffix(base, ".js") + ".d.ts",
				filepath.Join(base, "index.d.ts"),
			} {
				if !seen[cand] {
					if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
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

func parseTSFile(filePath, content string, includePrivate bool) []Symbol {
	lines := strings.Split(content, "\n")
	isDTS := strings.HasSuffix(filePath, ".d.ts") || strings.HasSuffix(filePath, ".d.mts")
	var syms []Symbol
	var docBuf []string
	inJSDoc := false
	depth := 0

	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "/**") {
			inJSDoc = true
			docBuf = nil
			rest := strings.TrimPrefix(trimmed, "/**")
			if idx := strings.Index(rest, "*/"); idx >= 0 {
				if s := cleanJSDocLine(rest[:idx]); s != "" {
					docBuf = append(docBuf, s)
				}
				inJSDoc = false
			} else if s := cleanJSDocLine(rest); s != "" {
				docBuf = append(docBuf, s)
			}
			continue
		}
		if inJSDoc {
			if idx := strings.Index(trimmed, "*/"); idx >= 0 {
				if s := cleanJSDocLine(trimmed[:idx]); s != "" {
					docBuf = append(docBuf, s)
				}
				inJSDoc = false
			} else if s := cleanJSDocLine(trimmed); s != "" {
				docBuf = append(docBuf, s)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "//") {
			docBuf = append(docBuf, strings.TrimSpace(strings.TrimPrefix(trimmed, "//")))
			continue
		}
		if trimmed == "" {
			docBuf = nil
			continue
		}

		if depth <= 1 {
			if m := reTSExport.FindStringSubmatch(trimmed); m != nil {
				exported := strings.HasPrefix(trimmed, "export ") || (isDTS && depth == 0)
				if includePrivate || exported {
					rawKind := m[1]
					name := m[2]
					kind := rawKind
					switch rawKind {
					case "function":
						kind = "func"
					case "let", "var":
						kind = "var"
					case "namespace":
						kind = "type"
					}
					sig := collectSignature(lines, i, "{", ";")
					var members []string
					if (kind == "interface" || kind == "class" || kind == "enum") && strings.Contains(trimmed, "{") {
						members = extractTSMembers(lines, i)
					}
					syms = append(syms, Symbol{
						Name:    name,
						Kind:    kind,
						Sig:     sig,
						Doc:     strings.Join(docBuf, "\n"),
						File:    filePath,
						Line:    i + 1,
						Members: members,
					})
				}
				docBuf = nil
			} else {
				docBuf = nil
			}
		} else {
			docBuf = nil
		}

		depth += strings.Count(trimmed, "{") - strings.Count(trimmed, "}")
		if depth < 0 {
			depth = 0
		}
	}
	return syms
}

func extractTSMembers(lines []string, start int) []string {
	var members []string
	depth := 0
	for i := start; i < len(lines) && i < start+80; i++ {
		t := strings.TrimSpace(lines[i])
		if i == start {
			depth += strings.Count(t, "{") - strings.Count(t, "}")
			if depth <= 0 {
				break
			}
			continue
		}
		if depth == 1 && t != "" && !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "/*") && !strings.HasPrefix(t, "*") && !strings.HasPrefix(t, "}") {
			clean := strings.TrimSuffix(t, ";")
			clean = strings.TrimSuffix(clean, ",")
			if len(clean) > 0 {
				members = append(members, clean)
				if len(members) >= 25 {
					break
				}
			}
		}
		depth += strings.Count(t, "{") - strings.Count(t, "}")
		if depth <= 0 {
			break
		}
	}
	return members
}

func cleanJSDocLine(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "*")
	return strings.TrimSpace(s)
}
