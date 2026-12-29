package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/config"
	"github.com/Vaspyyy/prism/tools/glint/internal/textw"
	"github.com/Vaspyyy/prism/tools/glint/internal/theme"
)

var helpGroups = []struct {
	title string
	flags []string
}{
	{"Views", []string{"long", "oneline", "tree", "level", "interactive", "projects", "map", "thumbs", "card", "watch", "json", "width"}},
	{"For agents", []string{"agent", "budget", "outline", "slice", "stamp", "staged", "rev", "pack", "no-context"}},
	{"Filtering", []string{"all", "only-dirs", "only-files", "code", "ext", "directory", "ignore", "gitignore", "changed", "since"}},
	{"Sorting", []string{"sort", "sort-time", "sort-size", "sort-ext", "reverse", "group-dirs"}},
	{"Details", []string{"peek", "git", "commits", "heat", "no-git", "du", "bars", "bytes", "time-style", "octal", "inode", "links", "group", "no-owner", "no-header", "no-summary"}},
	{"Appearance", []string{"icons", "color", "theme", "classify", "hyperlink"}},
	{"Clipboard", []string{"copy"}},
	{"Setup", []string{"init", "auto-ls", "config", "no-config", "help", "version"}},
}

func printHelp(w io.Writer, flags *flagSet, p *theme.Painter) {
	title := p.Fg(theme.Purple).Bold()
	head := p.Fg(theme.Blue).Bold()
	short := p.Fg(theme.Green)
	long := p.Fg(theme.Cyan)
	faint := p.Fg(theme.Faint)
	text := p.Fg(theme.Text)

	fmt.Fprintf(w, "\n  %s %s  %s\n\n", title.Render("✦ glint"), faint.Render("v"+version), p.Fg(theme.Subtle).Italic().Render("ls, but make it pretty"))
	fmt.Fprintf(w, "  %s\n    glint %s %s\n", head.Render("USAGE"), faint.Render("[flags]"), faint.Render("[path...]"))

	const col = 32
	for _, g := range helpGroups {
		fmt.Fprintf(w, "\n  %s\n", head.Render(strings.ToUpper(g.title)))
		for _, name := range g.flags {
			f := flags.Lookup(name)
			if f == nil {
				continue
			}
			left := "    "
			if f.Shorthand != "" {
				left += short.Render("-"+f.Shorthand) + faint.Render(", ")
			} else {
				left += "    "
			}
			left += long.Render("--" + f.Name)
			if t := f.Value.Type(); t != "bool" && t != "count" {
				left += " " + faint.Render(strings.TrimSuffix(t, "Slice"))
			}
			usage := text.Render(f.Usage)
			if d := f.DefValue; d != "" && d != "false" && d != "0" && d != "[]" && !strings.Contains(f.Usage, d+",") {
				usage += faint.Render(" (default " + d + ")")
			}
			fmt.Fprintf(w, "%s%s%s\n", left, strings.Repeat(" ", max(1, col-textw.Width(left))), usage)
		}
	}

	fmt.Fprintf(w, "\n  %s\n", head.Render("EXAMPLES"))
	for _, ex := range [][2]string{
		{"glint -la", "everything, in detail, with git status"},
		{"glint -P ~/Projects", "dashboard: every project's git state"},
		{"glint -p ~/Projects", "what is each of these projects?"},
		{"glint -i", "browse: f search · P projects · M disk map"},
		{"glint -M ~/Downloads", "what's eating my disk?"},
		{"glint -M -i ~", "explore disk usage interactively"},
		{"glint -lcH", "last commits + git churn per file"},
		{"glint -C", "project card for this repo"},
		{"glint -T --changed", "tree of uncommitted changes"},
		{"glint --since 2h -W", "live view of recent files"},
		{"glint --thumbs ~/Pictures", "image thumbnails"},
		{"glint --copy shot.png", "copy a file, then paste it anywhere"},
		{"glint -A", "repo map for AI agents (-A file.go: outline)"},
	} {
		fmt.Fprintf(w, "    %s%s%s\n", long.Render(ex[0]), strings.Repeat(" ", max(1, col-4-len(ex[0]))), faint.Render(ex[1]))
	}
	fmt.Fprintf(w, "\n  %s\n    %s  %s\n    %s      %s\n\n", head.Render("ENVIRONMENT"),
		long.Render("GLINT_OPTS"), faint.Render("extra default flags, e.g. GLINT_OPTS=\"--theme nord -F\""),
		long.Render("config"), faint.Render(config.Path()+"  (glint --init config)"))
}

// printAgentHelp prints a compact, plain-text, agent-oriented reference when
// stdout is piped so callers immediately discover -A.
func printAgentHelp(w io.Writer, flags *flagSet) {
	fmt.Fprintf(w, "glint v%s — budgeted codebase map & directory explorer (auto-switches to -A when piped)\n\n", version)
	fmt.Fprintln(w, "AGENT QUICK REFERENCE (replaces ls, tree, find, git status, wc -l):")
	for _, ex := range [][2]string{
		{"glint -A [dir]", "budgeted repo map: stack, git, commands, line counts"},
		{"glint -A <file>", "symbol outline (code) or schema/error card (json/csv/log)"},
		{"glint --pack [dir]", "pack repository into one Markdown file for notebook AIs"},
		{"glint --slice file:Name ...", "source for symbols, lines or ranges (48 source lines total by default)"},
		{"glint --slice --stamp REF", "copy the returned REF~tag next time to skip unchanged source"},
		{"glint --slice --staged REF", "read the index, or use --rev HEAD for the commit"},
		{"glint -A --outline [dir]", "repo map with inline symbol outlines"},
		{"glint -A --code [dir]", "source, config and doc files only (skip media/binaries)"},
		{"glint -A --ext go,rs [dir]", "filter to specific file extensions"},
		{"glint -A --changed", "only uncommitted git changes"},
		{"glint -A --since 2h", "only files modified within duration (30m, 2h, 3d, 1w)"},
		{"glint -A -M [dir]", "disk usage breakdown + what grew since last run"},
		{"glint -A -l [dir]", "exact ls -l listing (mode, bytes, mtime) + line counts"},
		{"glint -A --json <file>", "structured prism/1 JSON envelope with symbol refs"},
	} {
		fmt.Fprintf(w, "  %-28s %s\n", ex[0], ex[1])
	}
	fmt.Fprintln(w, "\nFLAGS:")
	for _, g := range helpGroups {
		fmt.Fprintf(w, "  %s:\n", g.title)
		for _, name := range g.flags {
			f := flags.Lookup(name)
			if f == nil {
				continue
			}
			spec := "--" + f.Name
			if f.Shorthand != "" {
				spec = "-" + f.Shorthand + ", " + spec
			}
			if t := f.Value.Type(); t != "bool" && t != "count" {
				spec += " " + strings.TrimSuffix(t, "Slice")
			}
			fmt.Fprintf(w, "    %-26s %s\n", spec, f.Usage)
		}
	}
}
