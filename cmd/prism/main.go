// Prism is the unified multicall CLI for the Toolforge agent-native toolkit.
//
// Invoked via symlink as glint, crux, recap, seek, splice, pack, peek, or lens,
// it dispatches directly on argv[0] with zero wrapper overhead. Invoked as prism,
// it prints a fast "where am I" repository briefing (bare `prism` or `prism brief`),
// installs symlinks (`prism install-links`), serves all tools over MCP (`prism mcp`),
// or runs any tool explicitly (`prism <tool> [args...]`).
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Vaspyyy/prism/tools/crux"
	"github.com/Vaspyyy/prism/tools/doc"
	"github.com/Vaspyyy/prism/tools/glint"
	"github.com/Vaspyyy/prism/tools/lens"
	"github.com/Vaspyyy/prism/tools/pack"
	"github.com/Vaspyyy/prism/tools/peek"
	"github.com/Vaspyyy/prism/tools/pr"
	"github.com/Vaspyyy/prism/tools/probe"
	"github.com/Vaspyyy/prism/tools/recap"
	"github.com/Vaspyyy/prism/tools/seek"
	"github.com/Vaspyyy/prism/tools/splice"
	"github.com/Vaspyyy/prism/tools/trace"
)

const version = "1.1.0"

type toolEntry struct {
	name    string
	desc    string
	symlink bool
	run     func([]string) int
}

var allTools = []toolEntry{
	{"glint", "budgeted repo map, directory explorer, outlines & disk treemap", true, glint.Run},
	{"seek", "code search grouped by enclosing function/type", true, seek.Run},
	{"recap", "git diff summarized by changed symbol", true, recap.Run},
	{"crux", "build/test/lint runner showing only verdict, counts & errors", true, crux.Run},
	{"splice", "checked, atomic multi-file edits and whole-word renames", true, splice.Run},
	{"peek", "schema & error cards for JSON, JSONL, CSV and logs", true, peek.Run},
	{"lens", "exact facts and diffs for images and audio", true, lens.Run},
	{"pack", "pack a repository into Markdown for a notebook AI", true, pack.Run},
	{"doc", "offline local dependency API reader (Go, Rust, JS/TS, Python)", false, doc.Run},
	{"pr", "PR & CI triage card (checks, crux logs, anchored comments)", false, pr.Run},
	{"probe", "budgeted HTTP, SQLite/Postgres DB & local listening port inspector", false, probe.Run},
	{"trace", "auto-benchmarker (wall/CPU/RSS/strace) & profiler mapped to Prism refs", false, trace.Run},
}

func lookupTool(name string) (toolEntry, bool) {
	if name == "forge" {
		name = "pr"
	}
	for _, t := range allTools {
		if t.name == name {
			return t, true
		}
	}
	return toolEntry{}, false
}

func main() {
	os.Exit(dispatch(os.Args[0], os.Args[1:]))
}

func dispatch(argv0 string, args []string) int {
	base := strings.TrimSuffix(filepath.Base(argv0), ".exe")
	if t, ok := lookupTool(base); ok {
		return t.run(args)
	}
	if len(args) == 0 {
		return runBrief(nil, os.Stdout, os.Stderr)
	}
	cmd := args[0]
	if t, ok := lookupTool(cmd); ok {
		return t.run(args[1:])
	}
	switch cmd {
	case "-V", "--version", "version":
		fmt.Fprintln(os.Stdout, "prism", version)
		return 0
	case "-h", "--help", "help":
		printHelp(os.Stdout)
		return 0
	case "brief":
		return runBrief(args[1:], os.Stdout, os.Stderr)
	case "install-links":
		return runInstallLinks(args[1:], os.Stdout, os.Stderr)
	case "mcp":
		return runMCP(os.Stdin, os.Stdout, os.Stderr)
	default:
		// Bare flags or paths like `prism --json`, `prism --no-context`, `prism ./sub`
		if cmd == "--json" || cmd == "--no-context" || !strings.HasPrefix(cmd, "-") {
			return runBrief(args, os.Stdout, os.Stderr)
		}
		fmt.Fprintf(os.Stderr, "prism: unknown command or flag %q (see prism --help)\n", cmd)
		return 2
	}
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, "prism v%s — unified agent-native CLI toolkit (multicall binary)\n\n", version)
	fmt.Fprintln(w, "USAGE:")
	fmt.Fprintln(w, "  prism [dir] [--json] [--no-context]   \"where am I\" briefing: repo, commands, changes, last test run")
	fmt.Fprintln(w, "  prism brief [dir] [--json]            same briefing explicitly")
	fmt.Fprintln(w, "  prism <tool> [args...]                run any bundled tool (or invoke directly via symlink)")
	fmt.Fprintln(w, "  prism install-links [dir] [--check]   create symlinks for all bundled tools next to prism")
	fmt.Fprintln(w, "  prism mcp                             serve all tools over MCP (JSON-RPC 2.0 stdio)")
	fmt.Fprintln(w, "\nBUNDLED TOOLS (available directly via symlinks):")
	for _, t := range allTools {
		if t.symlink {
			fmt.Fprintf(w, "  %-10s %s\n", t.name, t.desc)
		}
	}
	fmt.Fprintln(w, "\nPRISM SUBCOMMANDS (invoke as `prism <cmd>` or via `prism mcp`):")
	for _, t := range allTools {
		if !t.symlink {
			fmt.Fprintf(w, "  %-10s %s\n", t.name, t.desc)
		}
	}
	fmt.Fprintln(w, "\nFLAGS:")
	fmt.Fprintln(w, "  -V, --version   show version")
	fmt.Fprintln(w, "  -h, --help      show this help")
}
