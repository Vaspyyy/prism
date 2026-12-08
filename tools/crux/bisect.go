package crux

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/Vaspyyy/prism/report"
	toolrecap "github.com/Vaspyyy/prism/tools/recap"
)

var firstBadCommitRe = regexp.MustCompile(`(?m)^([0-9a-f]{7,40}) is the first '?bad'? commit`)

// runBisect implements `crux bisect <good> <bad> -- <cmd...>`:
// runs git bisect cleanly in the current repository, restores the original
// checkout on exit, and identifies the offending commit plus its exact changed
// symbols via in-process `recap.CommitSymbolSummary`.
func runBisect(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, "usage: crux bisect <good> <bad> -- <command...>")
		return 0
	}
	if len(args) < 3 {
		fmt.Fprintln(stderr, "crux bisect: expected <good> <bad> -- <command...>")
		return 2
	}
	good, bad := args[0], args[1]
	cmdArgs := args[2:]
	if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
		cmdArgs = cmdArgs[1:]
	}
	if len(cmdArgs) == 0 {
		fmt.Fprintln(stderr, "crux bisect: missing test command after <good> <bad>")
		return 2
	}

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "crux bisect: %v\n", err)
		return 1
	}

	gitCmd := func(gitArgs ...string) *exec.Cmd {
		cmd := exec.Command("git", append([]string{"-C", cwd}, gitArgs...)...)
		cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "LANGUAGE=C")
		return cmd
	}

	// Refuse to bisect a dirty tracked working tree so git bisect never clobbers edits.
	statusOut, err := gitCmd("status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		fmt.Fprintf(stderr, "crux bisect: not inside a git repository (%v)\n", err)
		return 2
	}
	if strings.TrimSpace(string(statusOut)) != "" {
		fmt.Fprintln(stderr, "crux bisect: working tree has uncommitted tracked changes; commit or stash them first")
		return 2
	}

	startOut, err := gitCmd("bisect", "start", bad, good).CombinedOutput()
	if err != nil {
		fmt.Fprintf(stderr, "crux bisect: git bisect start failed: %s\n", strings.TrimSpace(string(startOut)))
		return 2
	}
	defer func() {
		_ = gitCmd("bisect", "reset").Run()
	}()

	steps := 0
	var culprit string
	var lastFailReport string
	lastStepOut := string(startOut)

	// Check if start already resolved (adjacent commits).
	if m := firstBadCommitRe.FindStringSubmatch(string(startOut)); m != nil {
		culprit = m[1]
	}

	for culprit == "" && steps < 64 {
		steps++
		exitCode, rep, runErr := Check(cmdArgs, cwd, false, 20)
		verdict := "good"
		if runErr != nil || exitCode != 0 {
			verdict = "bad"
			lastFailReport = rep
		}
		stepOut, stepErr := gitCmd("bisect", verdict).CombinedOutput()
		text := string(stepOut)
		lastStepOut = text
		if m := firstBadCommitRe.FindStringSubmatch(text); m != nil {
			culprit = m[1]
			break
		}
		if stepErr != nil {
			fmt.Fprintf(stderr, "crux bisect: git bisect %s failed: %s\n", verdict, strings.TrimSpace(text))
			return 1
		}
		if !strings.Contains(text, "Bisecting:") {
			break
		}
	}

	if culprit == "" {
		fmt.Fprintf(stderr, "crux bisect: could not isolate a single bad commit (%s)\n", strings.TrimSpace(lastStepOut))
		return 1
	}

	// Capture commit symbol summary via in-process recap before reset restores HEAD.
	short, subject, syms, err := toolrecap.CommitSymbolSummary(culprit)
	if err != nil {
		short = culprit
		if len(short) > 7 {
			short = short[:7]
		}
	}

	fmt.Fprintf(stdout, "crux bisect: first bad commit %s (%d %s)\n", short, steps, pluralBisect(steps, "step"))
	if subject != "" {
		fmt.Fprintf(stdout, "  commit: %s %s\n", short, subject)
	}
	if len(syms) > 0 {
		fmt.Fprintf(stdout, "  changed symbols (%d):\n", len(syms))
		for i, s := range syms {
			if i >= 12 {
				fmt.Fprintf(stdout, "    … +%d more\n", len(syms)-i)
				break
			}
			fmt.Fprintf(stdout, "    %s\n", s)
		}
	}
	if lastFailReport != "" {
		fmt.Fprintln(stdout)
		fmt.Fprint(stdout, lastFailReport)
	}
	var next []report.Next
	next = append(next, report.Next{
		Cmd: "recap show " + short,
		Why: "inspect the offending commit by symbol",
	})
	if len(syms) > 0 {
		refPart := strings.SplitN(syms[0], " ", 2)[0]
		next = append(next, report.Next{
			Cmd: "seek " + refPart,
			Why: "definition and callers of the changed symbol",
		})
	}
	for _, l := range report.NextLines(next) {
		fmt.Fprintln(stdout, l)
	}
	return 0
}

func pluralBisect(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
