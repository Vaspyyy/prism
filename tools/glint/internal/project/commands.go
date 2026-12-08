package project

import (
	"bufio"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
)

const maxCommandsFile = 64 << 10

// Commands returns a compact one-line summary of the project's build/test/dev
// commands from justfile, Makefile, package.json scripts, or Taskfile.yml.
// Returns "" when none of those command runners are present.
func Commands(dir string, names []string) string {
	has := make(map[string]bool, len(names))
	for _, n := range names {
		has[n] = true
	}
	read := func(name string) string {
		b, err := regfile.Read(filepath.Join(dir, name), maxCommandsFile)
		if err != nil {
			return ""
		}
		return string(b)
	}

	var parts []string
	if name := firstPresent(has, "justfile", "Justfile", ".justfile"); name != "" {
		if recs := justRecipes(read(name)); len(recs) > 0 {
			parts = append(parts, formatCmdList("just", recs, 6))
		}
	}
	if name := firstPresent(has, "Makefile", "makefile", "GNUmakefile"); name != "" {
		if targets := makeTargets(read(name)); len(targets) > 0 {
			parts = append(parts, formatCmdList("make", targets, 6))
		}
	}
	if has["package.json"] {
		if scripts := pkgScripts(read("package.json")); len(scripts) > 0 {
			runner := "npm run"
			switch {
			case has["bun.lock"] || has["bun.lockb"]:
				runner = "bun run"
			case has["pnpm-lock.yaml"]:
				runner = "pnpm"
			case has["yarn.lock"]:
				runner = "yarn"
			}
			parts = append(parts, formatCmdList(runner, scripts, 6))
		}
	}
	if name := firstPresent(has, "Taskfile.yml", "Taskfile.yaml", "taskfile.yml", "taskfile.yaml"); name != "" {
		if tasks := taskfileTasks(read(name)); len(tasks) > 0 {
			parts = append(parts, formatCmdList("task", tasks, 6))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ")
}

func firstPresent(has map[string]bool, names ...string) string {
	for _, n := range names {
		if has[n] {
			return n
		}
	}
	return ""
}

func formatCmdList(prefix string, items []string, limit int) string {
	items = prioritizeCommands(items)
	more := 0
	if len(items) > limit {
		more = len(items) - limit
		items = items[:limit]
	}
	s := prefix + " " + strings.Join(items, ", ")
	if more > 0 {
		s += " (+" + itoaSmall(more) + " more)"
	}
	return s
}

var preferredCmds = map[string]int{
	"test": 100, "check": 95, "build": 90, "dev": 88, "run": 85, "start": 82,
	"lint": 80, "typecheck": 78, "fmt": 75, "format": 74, "vet": 72, "install": 70,
	"all": 68, "bench": 65, "clean": 60, "release": 55,
}

func prioritizeCommands(items []string) []string {
	out := append([]string(nil), items...)
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := preferredCmds[strings.ToLower(out[i])], preferredCmds[strings.ToLower(out[j])]
		if pi != pj {
			return pi > pj
		}
		return i < j
	})
	return out
}

func makeTargets(src string) []string {
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(src))
	for sc.Scan() {
		line := sc.Text()
		if len(line) == 0 || line[0] == '\t' || line[0] == ' ' || line[0] == '#' || line[0] == '.' {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		// Skip variable assignments like FOO := bar or FOO ?= bar
		if colon+1 < len(line) && line[colon+1] == '=' {
			continue
		}
		left := strings.TrimSpace(line[:colon])
		if strings.ContainsAny(left, "=%$()/") {
			continue
		}
		for _, tok := range strings.Fields(left) {
			if tok == "" || tok[0] == '.' || tok[0] == '_' || seen[tok] {
				continue
			}
			if !isCmdName(tok) {
				continue
			}
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out
}

func justRecipes(src string) []string {
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(src))
	for sc.Scan() {
		line := sc.Text()
		if len(line) == 0 || line[0] == ' ' || line[0] == '\t' || line[0] == '#' || line[0] == '[' {
			continue
		}
		line = strings.TrimPrefix(line, "@")
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		if colon+1 < len(line) && line[colon+1] == '=' {
			continue
		}
		head := strings.TrimSpace(line[:colon])
		name, _, _ := strings.Cut(head, " ")
		if name == "" || name[0] == '_' || name == "alias" || name == "set" || name == "export" || name == "import" || name == "mod" {
			continue
		}
		if !isCmdName(name) || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func pkgScripts(raw string) []string {
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal([]byte(raw), &pkg) != nil || len(pkg.Scripts) == 0 {
		return nil
	}
	out := make([]string, 0, len(pkg.Scripts))
	for k := range pkg.Scripts {
		if k != "" && !strings.HasPrefix(k, "pre") && !strings.HasPrefix(k, "post") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func taskfileTasks(src string) []string {
	inTasks := false
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(src))
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			inTasks = strings.HasPrefix(trimmed, "tasks:")
			continue
		}
		if !inTasks {
			continue
		}
		// Top-level task under tasks: (2-space indent)
		if strings.HasPrefix(line, "  ") && len(line) > 2 && line[2] != ' ' && line[2] != '\t' {
			name, _, ok := strings.Cut(trimmed, ":")
			if ok && isCmdName(name) && name[0] != '_' && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func isCmdName(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == ':') {
			return false
		}
	}
	return len(s) > 0
}

func itoaSmall(n int) string {
	if n < 10 {
		return string(byte('0' + n))
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
