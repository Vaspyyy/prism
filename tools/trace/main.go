// Package trace implements `prism trace` — an auto-benchmarker (`compare`)
// and CPU/allocation profiler (`prof`) that maps hotspots directly to Prism
// symbol refs (`path:Symbol`) with `next: seek ...` hints.
package trace

import (
	"fmt"
	"io"
	"os"

	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
)

const version = "1.0.0"

// Run executes `prism trace` with os.Stdout/os.Stderr.
func Run(args []string) int {
	return runTo(args, os.Stdout, os.Stderr)
}

func runTo(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stdout)
		return 0
	}
	switch args[0] {
	case "-h", "--help", "help":
		printHelp(stdout)
		return 0
	case "-V", "--version":
		fmt.Fprintln(stdout, "trace", version)
		return 0
	case "compare", "bench", "cmp":
		return runCompare(args[1:], args, stdout, stderr)
	case "prof", "profile", "pprof":
		return runProf(args[1:], args, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "trace: unknown subcommand %q (expected compare or prof; see prism trace --help)\n", args[0])
		return 2
	}
}

func writeEnvelope(args []string, result any, nexts []report.Next, stdout io.Writer) int {
	cwd, _ := os.Getwd()
	info, _ := repo.Detect(cwd)
	env := report.New("trace", version, args, info)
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
		env := report.New("trace", version, args, info)
		env.Fail(code, msg)
		_ = report.Write(stdout, env)
		if code == report.CodeUsage {
			return 2
		}
		return 1
	}
	fmt.Fprintf(stderr, "trace: %s\n", msg)
	if code == report.CodeUsage {
		return 2
	}
	return 1
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `prism trace v%s — auto-benchmarker & profiler mapped to Prism refs

USAGE:
  prism trace compare "<old>" "<new>" [flags]   statistical wall/CPU/RSS benchmark (+ optional strace/perf diff)
  prism trace prof <go test ... | cmd | .prof>  CPU & alloc profile mapped directly to Prism symbol refs

COMPARE FLAGS:
  -n, --runs <N>     measured runs per command (default 7, interleaved)
  --warmup <N>       warmup runs per command (default 1)
  --strace           capture and diff top syscalls via strace -c
  --perf             capture CPU instructions/cycles via perf stat (when available)
  --strict-load      refuse to benchmark if pulse load reports host busy
  --json             emit prism/1 JSON envelope

PROF FLAGS:
  --top <N>          max hotspots to display (default 10)
  --all              include runtime/stdlib frames outside the repo
  --json             emit prism/1 JSON envelope

EXAMPLES:
  prism trace compare "git status" "glint -A" -n 9
  prism trace compare "./old_bin data" "./new_bin data" --strace
  prism trace prof go test -bench BenchmarkSearch -benchtime 1s ./tools/seek
  prism trace prof cpu.prof mem.prof
`, version)
}
