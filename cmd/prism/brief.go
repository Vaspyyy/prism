package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/changes"
	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
	toolglint "github.com/Vaspyyy/prism/tools/glint"
	"github.com/Vaspyyy/prism/work"
)

type briefResult struct {
	Root        string           `json:"root"`
	Stack       string           `json:"stack,omitempty"`
	Commands    string           `json:"commands,omitempty"`
	Uncommitted []string         `json:"uncommitted,omitempty"`
	BranchFiles []string         `json:"branch_files,omitempty"`
	Symbols     []changes.Symbol `json:"symbols,omitempty"`
	Focus       *briefFocus      `json:"focus,omitempty"`
	LastRun     *briefLastRun    `json:"last_run,omitempty"`
}

type briefFocus struct {
	Range   string   `json:"range"`
	By      string   `json:"by"`
	Age     string   `json:"age"`
	Symbols []string `json:"symbols,omitempty"`
}

type briefLastRun struct {
	Command string   `json:"command"`
	Exit    int      `json:"exit"`
	By      string   `json:"by"`
	Age     string   `json:"age"`
	Failing []string `json:"failing,omitempty"`
}

func runBrief(args []string, stdout, stderr io.Writer) int {
	dir := "."
	asJSON := false
	noContext := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "usage: prism [brief] [dir] [--json] [--no-context]")
			return 0
		case "--json":
			asJSON = true
		case "--no-context":
			noContext = true
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(stderr, "prism brief: unknown flag %s\n", a)
				return 2
			}
			dir = a
		}
	}

	abs, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintf(stderr, "prism: %v\n", err)
		return 1
	}
	info, err := repo.Detect(abs)
	if err != nil {
		if asJSON {
			env := report.New("prism", version, args, &repo.Info{Root: abs})
			env.Error = &report.Error{Code: report.CodeFailed, Message: err.Error()}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			enc.Encode(env)
			return 1
		}
		fmt.Fprintf(stderr, "prism: %v\n", err)
		return 1
	}

	root := info.Root
	stack, cmds := toolglint.ProjectSummary(root)

	off := work.Disabled(noContext)
	st := work.LoadWith(info, work.Options{
		Layers:  work.Changes | work.Focus | work.LastRun,
		Off:     off,
		Changes: changes.Options{NoLocks: true},
	})

	res := briefResult{
		Root:     root,
		Stack:    stack,
		Commands: cmds,
	}

	var uncommitted, branchFiles []string
	if st.Changes != nil {
		for _, f := range st.Changes.Files {
			if st.Changes.FileMark(f) == changes.Uncommitted {
				uncommitted = append(uncommitted, f)
			} else {
				branchFiles = append(branchFiles, f)
			}
		}
		res.Uncommitted = uncommitted
		res.BranchFiles = branchFiles
		res.Symbols = st.Changes.Symbols
	}

	now := time.Now()
	if st.Focus != nil {
		res.Focus = &briefFocus{
			Range:   st.Focus.Range,
			By:      st.Focus.By,
			Age:     briefAge(now.Sub(st.Focus.At)),
			Symbols: st.Focus.Symbols,
		}
	}
	if st.LastRun != nil {
		var failing []string
		seen := make(map[string]bool)
		for _, r := range st.LastRun.Tests {
			if !seen[r] {
				seen[r] = true
				failing = append(failing, r)
			}
		}
		for _, r := range st.LastRun.In {
			if !seen[r] {
				seen[r] = true
				failing = append(failing, r)
			}
		}
		res.LastRun = &briefLastRun{
			Command: st.LastRun.Cmd,
			Exit:    st.LastRun.Exit,
			By:      st.LastRun.By,
			Age:     briefAge(now.Sub(st.LastRun.At)),
			Failing: failing,
		}
	}

	nexts := briefNext(info, st, uncommitted, branchFiles)

	if asJSON {
		env := report.New("prism", version, args, info)
		env.Context = st.Context()
		env.Result = res
		env.Next = nexts
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(env); err != nil {
			fmt.Fprintf(stderr, "prism: %v\n", err)
			return 1
		}
		return 0
	}

	// Render concise "where am I" card (<20 lines)
	var headParts []string
	if stack != "" {
		headParts = append(headParts, stack)
	}
	if info.Git {
		g := "git"
		if info.Branch != "" {
			g += " " + info.Branch
		} else if info.Head != "" {
			g += " detached"
		}
		if len(info.Head) >= 7 {
			g += " (" + info.Head[:7] + ")"
		} else if info.Head == "" {
			g += " (no commits)"
		}
		if info.DefaultBranch != "" && info.Branch != "" && info.Branch != info.DefaultBranch {
			g += " vs " + info.DefaultBranch
		}
		headParts = append(headParts, g)
	}
	if len(headParts) > 0 {
		fmt.Fprintf(stdout, "%s — %s\n", root, strings.Join(headParts, " · "))
	} else {
		fmt.Fprintln(stdout, root)
	}
	if cmds != "" {
		fmt.Fprintf(stdout, "commands: %s\n", cmds)
	}

	if st.Changes != nil {
		if len(uncommitted) == 0 && len(branchFiles) == 0 {
			fmt.Fprintln(stdout, "changes: clean")
		} else {
			var parts []string
			if len(uncommitted) > 0 {
				parts = append(parts, fmt.Sprintf("%d uncommitted %s", len(uncommitted), plural(len(uncommitted), "file")))
			}
			if len(branchFiles) > 0 {
				base := info.DefaultBranch
				if base == "" {
					base = "base"
				}
				parts = append(parts, fmt.Sprintf("%d %s on branch vs %s", len(branchFiles), plural(len(branchFiles), "file"), base))
			}
			uSyms, bSyms := st.Changes.Count()
			if uSyms+bSyms > 0 {
				parts = append(parts, fmt.Sprintf("%d changed %s", uSyms+bSyms, plural(uSyms+bSyms, "symbol")))
			} else if st.Changes.Skipped != "" {
				parts = append(parts, "symbols skipped: "+st.Changes.Skipped)
			}
			fmt.Fprintf(stdout, "changes: %s\n", strings.Join(parts, ", "))
			shown := 0
			for _, sym := range st.Changes.Symbols {
				if shown >= 8 {
					fmt.Fprintf(stdout, "  … +%d more changed symbols\n", len(st.Changes.Symbols)-shown)
					break
				}
				fmt.Fprintf(stdout, "  [%s] %s (%s L%d-%d)\n", sym.Mark, sym.Ref, sym.Kind, sym.Line, sym.End)
				shown++
			}
			if shown == 0 {
				all := append(append([]string(nil), uncommitted...), branchFiles...)
				for i, f := range all {
					if i >= 8 {
						fmt.Fprintf(stdout, "  … +%d more files\n", len(all)-i)
						break
					}
					fmt.Fprintf(stdout, "  [%s] %s\n", st.Changes.FileMark(f), f)
				}
			}
		}
	}

	if res.Focus != nil {
		extra := ""
		if len(res.Focus.Symbols) > 0 {
			extra = fmt.Sprintf(" (%d %s)", len(res.Focus.Symbols), plural(len(res.Focus.Symbols), "symbol"))
		}
		fmt.Fprintf(stdout, "focus: %s%s (%s, %s ago)\n", res.Focus.Range, extra, res.Focus.By, res.Focus.Age)
	}

	if res.LastRun != nil {
		verdict := "ok"
		if res.LastRun.Exit != 0 {
			verdict = fmt.Sprintf("FAILED (exit %d)", res.LastRun.Exit)
		}
		fmt.Fprintf(stdout, "last run: %s `%s` (%s, %s ago)\n", verdict, res.LastRun.Command, res.LastRun.By, res.LastRun.Age)
		for i, f := range res.LastRun.Failing {
			if i >= 5 {
				fmt.Fprintf(stdout, "  … +%d more failing\n", len(res.LastRun.Failing)-i)
				break
			}
			fmt.Fprintf(stdout, "  [failing] %s\n", f)
		}
	}

	if len(nexts) > 0 {
		maxCmd := 0
		for _, n := range nexts {
			if len(n.Cmd) > maxCmd {
				maxCmd = len(n.Cmd)
			}
		}
		for _, n := range nexts {
			pad := max(3, maxCmd-len(n.Cmd)+3)
			fmt.Fprintf(stdout, "next: %s%s%s\n", n.Cmd, strings.Repeat(" ", pad), n.Why)
		}
	}
	return 0
}

func briefNext(info *repo.Info, st *work.State, uncommitted, branchFiles []string) []report.Next {
	var out []report.Next
	if st.LastRun != nil && st.LastRun.Exit != 0 {
		ref := ""
		if len(st.LastRun.In) > 0 {
			ref = st.LastRun.In[0]
		} else if len(st.LastRun.Tests) > 0 {
			ref = st.LastRun.Tests[0]
		}
		if ref != "" {
			out = append(out, report.Next{
				Cmd: "seek " + ref,
				Why: "inspect failing test or error location",
			})
		}
	}
	if len(uncommitted) > 0 {
		out = append(out, report.Next{
			Cmd: "recap",
			Why: fmt.Sprintf("inspect %d uncommitted %s", len(uncommitted), plural(len(uncommitted), "file")),
		})
	} else if len(branchFiles) > 0 && info.DefaultBranch != "" {
		out = append(out, report.Next{
			Cmd: "recap " + info.DefaultBranch + "..HEAD",
			Why: fmt.Sprintf("inspect %d %s changed on branch", len(branchFiles), plural(len(branchFiles), "file")),
		})
	}
	if st.Changes != nil && len(st.Changes.Symbols) > 0 && len(out) < 3 {
		out = append(out, report.Next{
			Cmd: "seek " + st.Changes.Symbols[0].Ref,
			Why: "definition and callers of changed symbol",
		})
	}
	if len(out) < 3 {
		out = append(out, report.Next{
			Cmd: "glint -A",
			Why: "full budgeted repo map",
		})
	}
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

func briefAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
