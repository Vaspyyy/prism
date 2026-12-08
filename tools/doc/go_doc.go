package doc

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type goModInfo struct {
	module   string
	dir      string
	requires map[string]string // module -> version
	replaces map[string]string // old module -> new path or new@ver
}

func resolveGo(cwd, pkg string, includePrivate bool) (*PackageDoc, error) {
	modPath := findUp(cwd, "go.mod")
	var gm *goModInfo
	if modPath != "" {
		gm = parseGoMod(modPath)
	}

	// 1. Check module dependencies (exact, subpackage, replace, or unique short suffix).
	if gm != nil {
		// Self module.
		if gm.module != "" && (pkg == gm.module || strings.HasPrefix(pkg, gm.module+"/")) {
			sub := strings.TrimPrefix(strings.TrimPrefix(pkg, gm.module), "/")
			dir := filepath.Join(gm.dir, filepath.FromSlash(sub))
			if isDir(dir) {
				return parseGoDir(pkg, "local", dir, includePrivate)
			}
		}

		// Match longest module prefix in requires or replaces.
		bestMod, bestVer, bestRep := matchGoMod(gm, pkg)
		if bestMod != "" {
			sub := strings.TrimPrefix(strings.TrimPrefix(pkg, bestMod), "/")
			if bestRep != "" {
				// Local replace path.
				if strings.HasPrefix(bestRep, ".") || filepath.IsAbs(bestRep) {
					base := bestRep
					if !filepath.IsAbs(base) {
						base = filepath.Join(gm.dir, base)
					}
					dir := filepath.Join(base, filepath.FromSlash(sub))
					if isDir(dir) {
						return parseGoDir(pkg, "replace:"+bestRep, dir, includePrivate)
					}
				} else if repMod, repVer, ok := strings.Cut(bestRep, " "); ok {
					bestMod, bestVer = repMod, repVer
				}
			}
			if bestVer != "" {
				cacheDir := goModCacheDir()
				modDir := filepath.Join(cacheDir, filepath.FromSlash(escapeGoModPath(bestMod))+"@"+bestVer)
				dir := filepath.Join(modDir, filepath.FromSlash(sub))
				if isDir(dir) {
					return parseGoDir(pkg, bestVer, dir, includePrivate)
				}
			}
		}
	}

	// 2. Check Go stdlib (GOROOT/src/<pkg>).
	goroot := os.Getenv("GOROOT")
	if goroot == "" {
		goroot = runtime.GOROOT()
	}
	if goroot != "" {
		stdDir := filepath.Join(goroot, "src", filepath.FromSlash(pkg))
		if isDir(stdDir) {
			return parseGoDir(pkg, runtime.Version(), stdDir, includePrivate)
		}
	}

	return nil, fmt.Errorf("not found in go.mod cache or GOROOT")
}

func matchGoMod(gm *goModInfo, pkg string) (mod, ver, rep string) {
	// Longest prefix match against requires and replaces.
	check := func(m, v, r string) {
		if pkg == m || strings.HasPrefix(pkg, m+"/") {
			if len(m) > len(mod) {
				mod, ver, rep = m, v, r
			}
		}
	}
	for m, v := range gm.requires {
		check(m, v, gm.replaces[m])
	}
	for m, r := range gm.replaces {
		check(m, gm.requires[m], r)
	}
	if mod != "" {
		return mod, ver, rep
	}

	// Short-name suffix match (e.g. `prism doc uniseg` -> `github.com/rivo/uniseg`).
	if !strings.Contains(pkg, "/") {
		var cands []string
		for m := range gm.requires {
			if filepath.Base(m) == pkg {
				cands = append(cands, m)
			}
		}
		if len(cands) == 1 {
			m := cands[0]
			return m, gm.requires[m], gm.replaces[m]
		}
	}
	return "", "", ""
}

func parseGoMod(path string) *goModInfo {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	info := &goModInfo{
		dir:      filepath.Dir(path),
		requires: make(map[string]string),
		replaces: make(map[string]string),
	}
	inReq, inRep := false, false
	for _, raw := range strings.Split(string(data), "\n") {
		line := raw
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == ")" {
			inReq, inRep = false, false
			continue
		}
		if strings.HasPrefix(line, "module ") {
			info.module = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "module ")), `"`)
			continue
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inReq = true
			continue
		}
		if strings.HasPrefix(line, "replace (") || line == "replace(" {
			inRep = true
			continue
		}
		if strings.HasPrefix(line, "require ") {
			parseGoReqLine(strings.TrimPrefix(line, "require "), info.requires)
			continue
		}
		if strings.HasPrefix(line, "replace ") {
			parseGoRepLine(strings.TrimPrefix(line, "replace "), info.replaces)
			continue
		}
		if inReq {
			parseGoReqLine(line, info.requires)
		} else if inRep {
			parseGoRepLine(line, info.replaces)
		}
	}
	return info
}

func parseGoReqLine(line string, out map[string]string) {
	fields := strings.Fields(line)
	if len(fields) >= 2 {
		out[strings.Trim(fields[0], `"`)] = fields[1]
	}
}

func parseGoRepLine(line string, out map[string]string) {
	left, right, ok := strings.Cut(line, "=>")
	if !ok {
		return
	}
	lf := strings.Fields(left)
	rf := strings.Fields(right)
	if len(lf) == 0 || len(rf) == 0 {
		return
	}
	oldMod := strings.Trim(lf[0], `"`)
	if len(rf) == 1 {
		out[oldMod] = strings.Trim(rf[0], `"`)
	} else {
		out[oldMod] = strings.Trim(rf[0], `"`) + " " + rf[1]
	}
}

func goModCacheDir() string {
	if v := os.Getenv("GOMODCACHE"); v != "" {
		return v
	}
	if gopath := os.Getenv("GOPATH"); gopath != "" {
		first := filepath.SplitList(gopath)[0]
		if first != "" {
			return filepath.Join(first, "pkg", "mod")
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "go", "pkg", "mod")
}

// escapeGoModPath escapes uppercase letters as `!lower` per Go module cache spec.
func escapeGoModPath(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func parseGoDir(pkgName, ver, dir string, includePrivate bool) (*PackageDoc, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var files []*ast.File
	var pkgDoc string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		// Skip obvious foreign-OS files when reading cross-platform packages.
		if isOtherOSGoFile(name) {
			continue
		}
		full := filepath.Join(dir, name)
		f, perr := parser.ParseFile(fset, full, nil, parser.ParseComments)
		if perr != nil {
			continue
		}
		if strings.HasSuffix(f.Name.Name, "_test") {
			continue
		}
		if pkgDoc == "" && f.Doc != nil {
			pkgDoc = strings.TrimSpace(f.Doc.Text())
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no Go source files in %s", dir)
	}

	pdoc := &PackageDoc{
		Name:      pkgName,
		Version:   ver,
		Ecosystem: "go",
		SourceDir: dir,
		Doc:       pkgDoc,
	}

	typeIndex := make(map[string]int) // type name -> index in pdoc.Symbols
	var methods []Symbol

	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				groupDoc := ""
				if d.Doc != nil {
					groupDoc = strings.TrimSpace(d.Doc.Text())
				}
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if !includePrivate && !ast.IsExported(s.Name.Name) {
							continue
						}
						docText := groupDoc
						if s.Doc != nil {
							docText = strings.TrimSpace(s.Doc.Text())
						}
						kind, sig, members := describeGoType(fset, s, includePrivate)
						pos := fset.Position(s.Pos())
						sym := Symbol{
							Name:    s.Name.Name,
							Kind:    kind,
							Sig:     sig,
							Doc:     docText,
							File:    pos.Filename,
							Line:    pos.Line,
							Members: members,
						}
						typeIndex[sym.Name] = len(pdoc.Symbols)
						pdoc.Symbols = append(pdoc.Symbols, sym)
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						docText := groupDoc
						if s.Doc != nil {
							docText = strings.TrimSpace(s.Doc.Text())
						} else if s.Comment != nil {
							docText = strings.TrimSpace(s.Comment.Text())
						}
						typeStr := ""
						if s.Type != nil {
							typeStr = " " + exprString(fset, s.Type)
						}
						for i, ident := range s.Names {
							if ident.Name == "_" || (!includePrivate && !ast.IsExported(ident.Name)) {
								continue
							}
							valStr := ""
							if i < len(s.Values) {
								v := exprString(fset, s.Values[i])
								if len(v) <= 48 {
									valStr = " = " + v
								}
							}
							pos := fset.Position(ident.Pos())
							pdoc.Symbols = append(pdoc.Symbols, Symbol{
								Name: ident.Name,
								Kind: kind,
								Sig:  fmt.Sprintf("%s %s%s%s", kind, ident.Name, typeStr, valStr),
								Doc:  docText,
								File: pos.Filename,
								Line: pos.Line,
							})
						}
					}
				}
			case *ast.FuncDecl:
				if !includePrivate && !ast.IsExported(d.Name.Name) {
					continue
				}
				docText := ""
				if d.Doc != nil {
					docText = strings.TrimSpace(d.Doc.Text())
				}
				pos := fset.Position(d.Pos())
				sig := formatGoFuncSig(fset, d)
				if d.Recv != nil && len(d.Recv.List) > 0 {
					recvType := baseTypeName(d.Recv.List[0].Type)
					if !includePrivate && recvType != "" && !ast.IsExported(recvType) {
						continue
					}
					sym := Symbol{
						Name: recvType + "." + d.Name.Name,
						Kind: "method",
						Sig:  sig,
						Doc:  docText,
						File: pos.Filename,
						Line: pos.Line,
					}
					methods = append(methods, sym)
				} else {
					pdoc.Symbols = append(pdoc.Symbols, Symbol{
						Name: d.Name.Name,
						Kind: "func",
						Sig:  sig,
						Doc:  docText,
						File: pos.Filename,
						Line: pos.Line,
					})
				}
			}
		}
	}

	// Attach method signatures onto their owning type's Members list too.
	for _, m := range methods {
		pdoc.Symbols = append(pdoc.Symbols, m)
		if recv, _, ok := strings.Cut(m.Name, "."); ok {
			if idx, ok := typeIndex[recv]; ok {
				pdoc.Symbols[idx].Members = append(pdoc.Symbols[idx].Members, m.Sig)
			}
		}
	}

	return pdoc, nil
}

func describeGoType(fset *token.FileSet, s *ast.TypeSpec, includePrivate bool) (kind, sig string, members []string) {
	tparams := ""
	if s.TypeParams != nil && len(s.TypeParams.List) > 0 {
		tparams = "[" + fieldListString(fset, s.TypeParams) + "]"
	}
	switch t := s.Type.(type) {
	case *ast.StructType:
		kind = "struct"
		sig = fmt.Sprintf("type %s%s struct", s.Name.Name, tparams)
		if t.Fields != nil {
			for _, f := range t.Fields.List {
				ft := exprString(fset, f.Type)
				if len(f.Names) == 0 {
					if includePrivate || ast.IsExported(baseTypeName(f.Type)) {
						members = append(members, ft)
					}
					continue
				}
				for _, n := range f.Names {
					if !includePrivate && !ast.IsExported(n.Name) {
						continue
					}
					members = append(members, fmt.Sprintf("%s %s", n.Name, ft))
				}
			}
		}
	case *ast.InterfaceType:
		kind = "interface"
		sig = fmt.Sprintf("type %s%s interface", s.Name.Name, tparams)
		if t.Methods != nil {
			for _, m := range t.Methods.List {
				mt := exprString(fset, m.Type)
				if len(m.Names) == 0 {
					members = append(members, mt)
					continue
				}
				for _, n := range m.Names {
					members = append(members, fmt.Sprintf("%s%s", n.Name, strings.TrimPrefix(mt, "func")))
				}
			}
		}
	default:
		kind = "type"
		eq := " "
		if s.Assign.IsValid() {
			eq = " = "
		}
		sig = fmt.Sprintf("type %s%s%s%s", s.Name.Name, tparams, eq, exprString(fset, s.Type))
	}
	return kind, sig, members
}

func formatGoFuncSig(fset *token.FileSet, d *ast.FuncDecl) string {
	clone := *d
	clone.Doc = nil
	clone.Body = nil
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, &clone)
	return strings.Join(strings.Fields(buf.String()), " ")
}

func exprString(fset *token.FileSet, e ast.Expr) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, e)
	return strings.Join(strings.Fields(buf.String()), " ")
}

func fieldListString(fset *token.FileSet, fl *ast.FieldList) string {
	var parts []string
	for _, f := range fl.List {
		t := exprString(fset, f.Type)
		if len(f.Names) == 0 {
			parts = append(parts, t)
			continue
		}
		var names []string
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
		parts = append(parts, strings.Join(names, ", ")+" "+t)
	}
	return strings.Join(parts, ", ")
}

func baseTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return baseTypeName(t.X)
	case *ast.IndexExpr:
		return baseTypeName(t.X)
	case *ast.IndexListExpr:
		return baseTypeName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

func isOtherOSGoFile(name string) bool {
	stem := strings.TrimSuffix(name, ".go")
	parts := strings.Split(stem, "_")
	if len(parts) < 2 {
		return false
	}
	otherOS := map[string]bool{
		"windows": true, "darwin": true, "freebsd": true, "openbsd": true,
		"netbsd": true, "plan9": true, "js": true, "wasip1": true,
		"solaris": true, "aix": true, "dragonfly": true, "illumos": true,
		"zos": true, "ios": true, "android": true, "hurd": true, "linux": true,
	}
	otherArch := map[string]bool{
		"386": true, "amd64": true, "arm": true, "arm64": true,
		"mips": true, "mipsle": true, "mips64": true, "mips64le": true,
		"ppc64": true, "ppc64le": true, "riscv64": true, "s390x": true,
		"loong64": true, "sparc64": true, "wasm": true,
	}
	// Check the trailing _os and/or _arch suffixes (Go filename build constraint rules).
	tail := parts[1:]
	if len(tail) > 2 {
		tail = tail[len(tail)-2:]
	}
	for _, p := range tail {
		if otherOS[p] && p != runtime.GOOS {
			return true
		}
		if otherArch[p] && p != runtime.GOARCH {
			return true
		}
	}
	return false
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
