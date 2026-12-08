// Package probe implements `prism probe` — an HTTP, Database, and Local Port
// inspector that returns budgeted, agent-friendly summaries instead of raw
// curl/HTML dumps or verbose ps/ss output.
package probe

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
)

const version = "1.0.0"

// Run executes `prism probe` with os.Stdout/os.Stderr.
func Run(args []string) int {
	return runTo(args, os.Stdout, os.Stderr)
}

func runTo(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stdout)
		return 0
	}
	sub := args[0]
	switch sub {
	case "-h", "--help", "help":
		printHelp(stdout)
		return 0
	case "-V", "--version":
		fmt.Fprintln(stdout, "probe", version)
		return 0
	case "http", "get", "post", "put", "patch", "delete", "head":
		if sub != "http" {
			return runHTTP(append([]string{strings.ToUpper(sub)}, args[1:]...), args, stdout, stderr)
		}
		return runHTTP(args[1:], args, stdout, stderr)
	case "db", "sql", "sqlite":
		return runDB(args[1:], args, stdout, stderr)
	case "ports", "port", "listen":
		return runPorts(args[1:], args, stdout, stderr)
	default:
		// Shorthand: `prism probe http://...` or `prism probe app.db`.
		if strings.HasPrefix(sub, "http://") || strings.HasPrefix(sub, "https://") {
			return runHTTP(args, args, stdout, stderr)
		}
		if looksLikeDBTarget(sub) {
			return runDB(args, args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "probe: unknown subcommand %q (expected http, db, or ports; see prism probe --help)\n", sub)
		return 2
	}
}

func writeEnvelope(args []string, result any, nexts []report.Next, stdout io.Writer) int {
	cwd, _ := os.Getwd()
	info, _ := repo.Detect(cwd)
	env := report.New("probe", version, args, info)
	env.Result = result
	env.Next = nexts
	if err := report.Write(stdout, env); err != nil {
		return 1
	}
	return 0
}

func failOut(jsonMode bool, args []string, stdout, stderr io.Writer, code, msg string) int {
	if jsonMode {
		cwd, _ := os.Getwd()
		info, _ := repo.Detect(cwd)
		env := report.New("probe", version, args, info)
		env.Fail(code, msg)
		_ = report.Write(stdout, env)
		if code == report.CodeUsage {
			return 2
		}
		return 1
	}
	fmt.Fprintf(stderr, "probe: %s\n", msg)
	if code == report.CodeUsage {
		return 2
	}
	return 1
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `prism probe v%s — HTTP, database & local port inspector

USAGE:
  prism probe http [METHOD] <url> [body] [flags]   inspect HTTP endpoint (status, timing, headers, peek-summarized body)
  prism probe db <sqlite|url> [sql] [flags]        inspect DB schema map (tables, counts, cols, FKs) or run read-only SQL
  prism probe ports [--port N] [--all] [--json]    list listening local servers with PID, command & cwd

EXAMPLES:
  prism probe http GET http://127.0.0.1:8080/health
  prism probe http POST http://127.0.0.1:3000/api/items '{"name":"demo"}' -H 'Content-Type: application/json'
  prism probe db ./dev.sqlite
  prism probe db ./dev.sqlite "SELECT id, email FROM users LIMIT 10"
  prism probe ports

COMMON FLAGS:
  --json           emit prism/1 JSON envelope
  -h, --help       show this help
`, version)
}
