package digest

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// rigcDiag parses structured single-line JSON diagnostics emitted by rigc
// and compiled Rig binaries (compile errors with optional got_type/hint,
// runtime contract failures, and stack_smash).
func rigcDiag(s *state, i int) int {
	trimmed := strings.TrimSpace(s.lines[i])
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return 0
	}
	var d struct {
		Err         string          `json:"err"`
		File        string          `json:"file"`
		Span        []int           `json:"span"`
		Line        int             `json:"line"`
		Expected    string          `json:"expected"`
		Got         string          `json:"got"`
		GotType     string          `json:"got_type"`
		Hint        string          `json:"hint"`
		Contract    string          `json:"contract"`
		GPUContract string          `json:"gpu_contract"`
		Fn          string          `json:"fn"`
		Check       *int            `json:"check"`
		Alloca      string          `json:"alloca"`
		GID         []int           `json:"gid"`
		A           json.RawMessage `json:"a"`
		B           json.RawMessage `json:"b"`
	}
	if err := json.Unmarshal([]byte(trimmed), &d); err != nil {
		return 0
	}

	// rigc compile error with file and line
	if d.Err != "" && d.File != "" && d.Line > 0 &&
		(len(d.Span) == 2 || d.Expected != "" || d.Got != "" || d.GotType != "" || d.Hint != "" || strings.HasSuffix(d.File, ".rig")) {
		s.tool("rigc")
		it := &Item{
			Kind:   "error",
			Title:  formatRigcTitle(d.Err, d.Expected, d.Got, d.GotType),
			Loc:    d.File + ":" + strconv.Itoa(d.Line),
			Detail: d.Expected + "\x00" + d.Got + "\x00" + d.GotType,
		}
		if d.Hint != "" {
			it.Body = append(it.Body, "hint: "+d.Hint)
		}
		addItem(s, it)
		return i + 1
	}

	// rig runtime stack_smash: {"err":"stack_smash","fn":"main","alloca":"%buf"}
	if d.Err == "stack_smash" && d.Fn != "" {
		s.tool("rig")
		title := "stack_smash in " + d.Fn
		if d.Alloca != "" {
			title += " (alloca " + d.Alloca + ")"
		}
		addItem(s, &Item{Kind: "error", Title: title})
		return i + 1
	}

	// rig runtime contract failure: {"contract":"require","fn":"sum_to","check":0}
	if (d.Contract == "require" || d.Contract == "ensure" || d.Contract == "check") && d.Fn != "" {
		s.tool("rig")
		title := fmt.Sprintf("contract %s failed in %s", d.Contract, d.Fn)
		if d.Check != nil {
			title += fmt.Sprintf(" (check %d)", *d.Check)
		}
		addItem(s, &Item{Kind: "error", Title: title})
		return i + 1
	}

	// rig GPU contract failure: {"gpu_contract":"require","fn":"step","check":0,"gid":[0,0,0],...}
	if d.GPUContract != "" && d.Fn != "" {
		s.tool("rig")
		title := fmt.Sprintf("gpu contract %s failed in %s", d.GPUContract, d.Fn)
		var meta []string
		if d.Check != nil {
			meta = append(meta, fmt.Sprintf("check %d", *d.Check))
		}
		if len(d.GID) == 3 {
			meta = append(meta, fmt.Sprintf("gid [%d,%d,%d]", d.GID[0], d.GID[1], d.GID[2]))
		}
		if len(meta) > 0 {
			title += " (" + strings.Join(meta, ", ") + ")"
		}
		it := &Item{Kind: "error", Title: title}
		if len(d.A) > 0 && len(d.B) > 0 {
			it.Body = append(it.Body, fmt.Sprintf("operands: a=%s, b=%s", string(d.A), string(d.B)))
		}
		addItem(s, it)
		return i + 1
	}

	// rigc top-level die error without file/line (e.g. open_failed on a .rig path or usage)
	if d.Err != "" && d.File == "" && d.Line == 0 && d.Got != "" &&
		(strings.HasSuffix(d.Got, ".rig") || strings.Contains(d.Got, "rigc ")) {
		s.tool("rigc")
		addItem(s, &Item{Kind: "error", Title: d.Err + ": " + d.Got})
		return i + 1
	}

	return 0
}

func formatRigcTitle(code, expected, got, gotType string) string {
	var parts []string
	if expected != "" {
		parts = append(parts, "expected "+expected)
	}
	if got != "" {
		g := "got " + got
		if gotType != "" {
			g += " (" + gotType + ")"
		}
		parts = append(parts, g)
	} else if gotType != "" {
		parts = append(parts, "got_type "+gotType)
	}
	if len(parts) == 0 {
		return code
	}
	return code + ": " + strings.Join(parts, ", ")
}
