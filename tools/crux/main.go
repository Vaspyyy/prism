// crux runs a build, test or lint command and shows only what matters:
// the verdict, the counts, and the errors and failures with their locations.
// The full output is kept in a log file.
package crux

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
	"github.com/Vaspyyy/prism/work"
	"golang.org/x/term"

	"github.com/Vaspyyy/prism/tools/crux/internal/digest"
	"github.com/Vaspyyy/prism/tools/crux/internal/logstore"
	"github.com/Vaspyyy/prism/tools/crux/internal/refs"
	"github.com/Vaspyyy/prism/tools/crux/internal/render"
	"github.com/Vaspyyy/prism/tools/crux/internal/runner"
)

const version = "0.8.1"

type opts struct {
	budget     int
	budgetSet  bool // -b was given: it also limits --json
	verbose    bool
	raw        bool
	agent      bool
	keepLocale bool
	noLog      bool
	noContext  bool // --no-context: read no context and record nothing
	json       bool
	args       []string // crux's arguments as given, for the JSON envelope
}

// Run runs crux with the given arguments and returns its exit code.
func Run(args []string) int { return run(args) }

// Check runs argv in-process using crux's runner, digest parser, and Prism ref
// resolver, returning the exit code and the formatted crux report (with `in <ref>`
// annotations). Used in-process by `splice --check` and `crux bisect`.
func Check(argv []string, cwd string, color bool, budget int) (int, string, error) {
	if len(argv) == 0 {
		return 2, "", fmt.Errorf("no check command given")
	}
	if code, msg := checkCommand(argv[0]); code != 0 {
		return code, "", fmt.Errorf("%s: %s", argv[0], msg)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if budget <= 0 {
		budget = 40
	}
	env := append(os.Environ(), "LC_ALL=C.UTF-8", "LANG=C.UTF-8", "LANGUAGE=en")
	var lines []string
	res, err := runner.Run(argv, env, func(raw string) {
		lines = append(lines, digest.Clean(raw))
	})
	if err != nil {
		return 1, "", err
	}
	digest.Relative = cwd
	digest.CheckFiles = true
	digest.GoModule, digest.GoModuleDir = goModule(cwd)
	digest.CargoNoFailFast = cargoNoFailFast(argv)
	r := digest.Digest(lines, res.Exit)
	rr := render.Run{Argv: argv, Exit: res.Exit, Signal: res.Signal, Duration: res.Duration, Lines: lines}
	info, _ := repo.Detect(cwd)
	resolver := refs.New(cwd)
	resolver.SetRepo(info)
	var st work.State
	ropts := render.Options{
		Color:  color,
		Budget: budget,
		Refs:   markedLines(resolver, &st),
		Shown:  shown(resolver, &st),
	}
	body := render.Report(rr, r, ropts)
	return res.Exit, body, nil
}

// DigestLog parses raw log output (e.g. from a failed GitHub Actions CI job)
// through crux's native parsers, cascade deduplicator, and Prism ref resolver.
// It returns a compact budgeted report plus an optional local rerun command.
func DigestLog(rawLog string, label string, cwd string, budget int) (summary string, rerunCmd string) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if budget <= 0 {
		budget = 14
	}
	rawLines := strings.Split(strings.ReplaceAll(rawLog, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, raw := range rawLines {
		cleaned := stripCILogPrefix(digest.Clean(raw))
		lines = append(lines, cleaned)
	}
	digest.Relative = cwd
	digest.CheckFiles = true
	digest.GoModule, digest.GoModuleDir = goModule(cwd)
	digest.CargoNoFailFast = false
	r := digest.Digest(lines, 1)
	argv := inferRunnerArgv(r, label)
	rr := render.Run{Argv: argv, Exit: 1, Lines: lines}
	info, _ := repo.Detect(cwd)
	resolver := refs.New(cwd)
	resolver.SetRepo(info)
	var st work.State
	ropts := render.Options{
		Color:  false,
		Budget: budget,
		Refs:   markedLines(resolver, &st),
		Shown:  shown(resolver, &st),
	}
	summary = strings.TrimSpace(render.Report(rr, r, ropts))
	if len(argv) > 0 {
		if nexts := rerunNext(argv, cwd, lines, r, resolver); len(nexts) > 0 {
			rerunCmd = nexts[0].Cmd
		}
	}
	return summary, rerunCmd
}

// stripCILogPrefix removes GitHub Actions prefixes like
// "job\tstep\t2026-12-08T16:10:23.1234567Z " or bare ISO timestamps.
func stripCILogPrefix(line string) string {
	// `gh run view --log-failed` emits "<job>\t<step>\t<timestamp> <msg>".
	if parts := strings.SplitN(line, "\t", 3); len(parts) == 3 {
		line = parts[2]
	}
	// Strip leading RFC3339 timestamp "2026-12-08T16:10:23.1234567Z ".
	if len(line) > 20 && line[4] == '-' && line[7] == '-' && line[10] == 'T' {
		if sp := strings.IndexByte(line, ' '); sp > 18 && sp < 36 && line[sp-1] == 'Z' {
			line = line[sp+1:]
		}
	}
	// Strip GitHub Actions workflow commands prefix "##[error]".
	line = strings.TrimPrefix(line, "##[error]")
	return line
}

func inferRunnerArgv(r *digest.Report, label string) []string {
	runnerName := ""
	if len(r.Failures) > 0 {
		runnerName = r.Failures[0].Runner
	}
	switch runnerName {
	case "go test":
		return []string{"go", "test", "./..."}
	case "cargo test":
		return []string{"cargo", "test"}
	case "pytest":
		return []string{"pytest"}
	case "vitest":
		return []string{"npx", "vitest", "run"}
	case "jest":
		return []string{"npx", "jest"}
	case "bun test":
		return []string{"bun", "test"}
	}
	if label != "" {
		return []string{label}
	}
	return []string{"ci"}
}

func run(args []string) int {
	o := opts{budget: 60, args: args}
	var argv []string
	// flags only before the command: everything after it belongs to the command
	args = splitShortFlags(args)
	o.json = jsonWanted(args) // known up front, so a bad flag before it gets JSON too
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			argv = args[i:]
			break
		}
		switch {
		case a == "--":
			argv = args[i+1:]
			i = len(args)
		case a == "-h" || a == "--help":
			fmt.Print(helpText(wantsColor(os.Stdout)))
			return 0
		case a == "-V" || a == "--version":
			fmt.Println("crux", version)
			return 0
		case a == "--log":
			cwd, _ := os.Getwd()
			p, other, err := logstore.Last(cwd)
			if err != nil {
				fmt.Fprintln(os.Stderr, "crux:", err)
				return 1
			}
			if other {
				// never hand a script another directory's log
				fmt.Fprintln(os.Stderr, "crux: no crux run in this directory yet")
				return 1
			}
			fmt.Println(p)
			return 0
		case a == "-v" || a == "--verbose":
			o.verbose = true
		case a == "-r" || a == "--raw":
			o.raw = true
		case a == "-A" || a == "--agent":
			o.agent = true
		case a == "--keep-locale":
			o.keepLocale = true
		case a == "--no-log":
			o.noLog = true
		case a == "--no-context":
			o.noContext = true
		case a == "--json":
			o.json = true
		case a == "-b" || a == "--budget":
			if i+1 >= len(args) {
				return o.usage("--budget needs a number")
			}
			i++
			n, msg := budgetValue(args[i])
			if msg != "" {
				return o.usage(msg)
			}
			o.budget, o.budgetSet = n, true
		case strings.HasPrefix(a, "--budget="):
			n, msg := budgetValue(strings.TrimPrefix(a, "--budget="))
			if msg != "" {
				return o.usage(msg)
			}
			o.budget, o.budgetSet = n, true
		default:
			return o.usage("unknown flag " + a + " (flags go before the command; see crux --help)")
		}
	}
	if len(argv) == 0 {
		if o.json {
			return o.usage("no command given (see crux --help)")
		}
		if o.verbose {
			// -v is the version in some tools; here it streams a command's output
			return o.usage("-v needs a command: crux -v <command> (the version is crux -V)")
		}
		fmt.Fprint(os.Stderr, helpText(wantsColor(os.Stderr)))
		return 2
	}
	if argv[0] == "bisect" {
		return runBisect(argv[1:], os.Stdout, os.Stderr)
	}
	if o.json && o.raw {
		return o.usage("--raw and --json both decide what stdout gets: use one of them")
	}
	if code, msg := checkCommand(argv[0]); code != 0 {
		return o.fail(code, report.CodeFailed, argv[0]+": "+msg)
	}

	tty := term.IsTerminal(int(os.Stdout.Fd()))
	human := tty && !o.agent && !o.json
	// -v streams the output to stdout, or with --json to stderr (stdout is
	// the JSON); as the command wrote it to a person's terminal, else cleaned
	stream, streamRaw := os.Stdout, human
	if o.json {
		stream, streamRaw = os.Stderr, term.IsTerminal(int(os.Stderr.Fd())) && !o.agent
	}
	color := human && os.Getenv("NO_COLOR") == ""
	width := 100
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		width = w
	}

	env := os.Environ()
	if !o.keepLocale {
		env = append(env, "LC_ALL=C.UTF-8", "LANG=C.UTF-8", "LANGUAGE=en")
	}
	command := render.Command(argv)
	cwd, _ := os.Getwd()

	// context loads while the command runs (env is already taken): what
	// changed and the focus, for marks and suggestions, which --raw has none of
	layers := work.Changes | work.Focus
	if o.raw {
		layers = 0
	}
	ctx := loadContext(cwd, layers, work.Disabled(o.noContext))
	defer ctx.wait() // never leave it running

	var live *render.Live
	errTTY := term.IsTerminal(int(os.Stderr.Fd()))
	if human && !o.verbose && errTTY {
		live = render.NewLive(os.Stderr, shorten(command, 40), width)
	}
	start := time.Now()
	var log *logstore.Log
	if !o.noLog {
		log, _ = logstore.Open(argv, cwd, start, render.CommandFull(argv)) // no log is not a reason to fail the run
	}
	var lines []string
	res, err := runner.Run(argv, env, func(raw string) {
		clean := digest.Clean(raw)
		lines = append(lines, clean)
		if log != nil {
			log.Line(clean)
		}
		switch {
		case o.verbose && streamRaw:
			stream.WriteString(raw)
			if !strings.HasSuffix(raw, "\n") {
				stream.WriteString("\n")
			}
		case o.verbose:
			fmt.Fprintln(stream, clean) // agents get the cleaned stream
		case live != nil:
			live.Line(clean)
		}
	})
	if live != nil {
		live.Stop()
	}
	if err != nil {
		return o.fail(1, report.CodeFailed, err.Error())
	}
	logPath := ""
	if log != nil {
		log.Close(res.Exit, res.Duration)
		logPath = log.Path
	}

	digest.Relative = cwd
	digest.CheckFiles = true
	digest.GoModule, digest.GoModuleDir = goModule(cwd)
	digest.CargoNoFailFast = cargoNoFailFast(argv)
	r := digest.Digest(lines, res.Exit)
	rr := render.Run{Argv: argv, Exit: res.Exit, Signal: res.Signal, Duration: res.Duration, LogPath: logPath, Lines: lines}
	info, st := ctx.wait()
	resolver := refs.New(cwd)
	resolver.SetRepo(info)
	// The run is recorded once it's reported, pass or fail, so an old
	// failure doesn't outlive its fix. Not recorded: a run that never
	// started (above), and one that was interrupted or killed by a signal,
	// whose partial failures would replace a complete record. Never a
	// reason to fail.
	defer func() {
		if st.Store != nil && res.Signal == 0 && !res.Interrupted {
			st.Store.SetLastRun("crux", lastRun(argv, res.Exit, r, resolver))
		}
	}()
	// next: lines that don't depend on context: the rerun of the failed
	// tests first, then seek for a failed test's definition
	var rerun, plain []report.Next
	if !o.raw {
		rerun = rerunNext(argv, cwd, lines, r, resolver)
		plain = plainNext(r, resolver)
	}
	room := min(maxContextNext, report.MaxNext-len(rerun)-len(plain))
	// next: lines that don't depend on context come out of the budget;
	// the context: line and context's suggestions come on top, so turning
	// context on never takes room from errors, failures or warnings
	ropts := render.Options{Color: color, Budget: o.budget, Raw: o.raw, Refs: markedLines(resolver, st), Shown: shown(resolver, st), Reserve: len(rerun) + len(plain)}
	if o.json {
		e := report.New("crux", version, o.args, repoOr(resolver.Repo(), cwd))
		e.Result, e.Truncated = result(rr, r, resolver, o, st, ropts.Reserve)
		resolver.Limit(refsAfterReport)
		e.Next = append(append(append(e.Next, rerun...), contextNext(r, resolver, st, room)...), plain...)
		e.Context = st.Context()
		report.Write(os.Stdout, e)
		return res.Exit
	}
	if o.verbose {
		fmt.Println()
	}
	if o.raw { // stdout is the cleaned output and nothing else
		fmt.Fprint(os.Stderr, render.Header(rr, color && term.IsTerminal(int(os.Stderr.Fd()))))
		fmt.Print(render.Report(rr, r, ropts))
		resolver.Limit(refsAfterReport)
		return res.Exit
	}
	body := render.Report(rr, r, ropts) // shows the marks the context: line names
	resolver.Limit(refsAfterReport)
	next := append(append(rerun, contextNext(r, resolver, st, room)...), plain...)
	fmt.Print(contextLine(st.Line(), color) + body + nextLines(next, color))
	return res.Exit
}

// contextLine is the context: line on top of the report, or "".
func contextLine(line string, color bool) string {
	if line == "" {
		return ""
	}
	if color {
		return "\x1b[2m" + line + "\x1b[0m\n"
	}
	return line + "\n"
}

// nextLines are the next: lines at the bottom of the report.
func nextLines(next []report.Next, color bool) string {
	var b strings.Builder
	for i, l := range report.NextLines(next) {
		if color { // the label and the reason faint, the command as is
			l = "\x1b[2mnext:\x1b[0m " + next[i].Cmd + "\x1b[2m" + strings.TrimPrefix(l, "next: "+next[i].Cmd) + "\x1b[0m"
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// usage reports a bad crux flag (exit 2).
func (o *opts) usage(msg string) int { return o.fail(2, report.CodeUsage, msg) }

// fail reports why crux couldn't run the command and returns exit: as
// "crux: msg" on stderr, or with --json as an envelope on stdout and
// nothing on stderr, so even a merged stream is one JSON document.
func (o *opts) fail(exit int, code, msg string) int {
	if !o.json {
		fmt.Fprintln(os.Stderr, "crux:", msg)
		return exit
	}
	cwd, _ := os.Getwd()
	info, _ := repo.Detect(cwd)
	e := report.New("crux", version, o.args, repoOr(info, cwd))
	e.Fail(code, msg)
	report.Write(os.Stdout, e)
	return exit
}

// repoOr is the repository for the envelope: info, or when it couldn't be
// read, the working directory.
func repoOr(info *repo.Info, cwd string) *repo.Info {
	if info == nil {
		return &repo.Info{Root: cwd}
	}
	return info
}

// jsonWanted reports whether --json is among crux's own flags (args split
// by splitShortFlags), which come before the command.
func jsonWanted(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--json":
			return true
		case a == "--" || a == "-" || !strings.HasPrefix(a, "-"):
			return false
		case a == "-b" || a == "--budget":
			i++ // its value
		}
	}
	return false
}

// splitShortFlags turns "-rv" into "-r", "-v" (before the command only).
func splitShortFlags(args []string) []string {
	var out []string
	for i, a := range args {
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
			return append(out, args[i:]...)
		}
		// -b takes a value, so it may only come last in a group ("-vb 30")
		if strings.HasPrefix(a, "--") || len(a) < 3 || strings.Trim(a[1:], "vrAhb") != "" || strings.Contains(a[1:len(a)-1], "b") {
			out = append(out, a)
			if a == "-b" || a == "--budget" { // its value isn't the command
				if i+1 < len(args) {
					out = append(out, args[i+1])
					return append(out, splitShortFlags(args[i+2:])...)
				}
			}
			continue
		}
		for _, c := range a[1:] {
			out = append(out, "-"+string(c))
		}
		if strings.HasSuffix(a, "b") && i+1 < len(args) {
			out = append(out, args[i+1])
			return append(out, splitShortFlags(args[i+2:])...)
		}
	}
	return out
}

func budgetValue(s string) (int, string) {
	n, err := strconv.Atoi(s)
	switch {
	case err != nil:
		return 0, "--budget wants a number of lines, got " + strconv.Quote(s)
	case n < 5:
		return 0, "--budget must be at least 5 lines"
	}
	return n, ""
}

// checkCommand explains why a command can't run, with the shell's exit codes.
func checkCommand(name string) (int, string) {
	if _, err := exec.LookPath(name); err == nil {
		return 0, ""
	}
	if strings.Contains(name, "/") {
		st, err := os.Stat(name)
		switch {
		case err != nil:
			return 127, "no such file"
		case st.IsDir():
			return 126, "is a directory"
		default:
			return 126, "permission denied (not executable)"
		}
	}
	return 127, "command not found"
}

// cargoNoFailFast reports whether argv is cargo with --no-fail-fast
// among its own options (before --).
func cargoNoFailFast(argv []string) bool {
	if filepath.Base(argv[0]) != "cargo" {
		return false
	}
	for _, a := range argv[1:] {
		switch a {
		case "--":
			return false
		case "--no-fail-fast":
			return true
		}
	}
	return false
}

// goModule finds the enclosing go.mod: its module path and its directory
// relative to cwd. Go test prints only file names; this gives them a folder.
func goModule(cwd string) (string, string) {
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if data, ok := readSmall(filepath.Join(dir, "go.mod")); ok {
			for _, line := range strings.Split(string(data), "\n") {
				if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
					rel, err := filepath.Rel(cwd, dir)
					if err != nil {
						return "", ""
					}
					return f[1], filepath.ToSlash(rel)
				}
			}
			return "", ""
		}
		if filepath.Dir(dir) == dir {
			return "", ""
		}
	}
}

// readSmall reads a regular file of at most 1 MB, following symlinks as go
// does, so a go.mod that is a device or a pipe can't hang crux.
func readSmall(p string) ([]byte, bool) {
	const max = 1 << 20
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() || st.Size() > max {
		return nil, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	return data, err == nil && len(data) <= max
}

// wantsColor reports whether text written to f may be colored.
func wantsColor(f *os.File) bool {
	return term.IsTerminal(int(f.Fd())) && os.Getenv("NO_COLOR") == ""
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
