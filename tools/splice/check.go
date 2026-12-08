package splice

import (
	"bufio"
	"fmt"
	"strings"

	toolcrux "github.com/Vaspyyy/prism/tools/crux"
)

// runCheck verifies written edits in-process via crux.Check. On non-zero exit
// (or execution error), it prints crux's annotated report (while the edited
// files are still on disk so `in <ref>` resolves accurately) and then
// atomically rolls back every written file unless keepOnFail is set.
func runCheck(s *session, written []*file, checkCmd string, keepOnFail bool, out *bufio.Writer, p painter, color bool) int {
	argv := parseCheckArgv(checkCmd)
	if len(argv) == 0 {
		fmt.Fprintf(out, "%s\n", p.fail("splice: --check command is empty"))
		return 2
	}
	exitCode, reportText, err := toolcrux.Check(argv, s.cwd, color, 40)
	if err != nil {
		fmt.Fprintf(out, "%s\n", p.fail(fmt.Sprintf("splice: check failed to start: %v", err)))
		if !keepOnFail && len(written) > 0 {
			if rerr := s.rollback(written); rerr != nil {
				fmt.Fprintf(out, "%s\n", p.fail(fmt.Sprintf("splice: rollback error: %v", rerr)))
			} else {
				fmt.Fprintf(out, "%s\n", p.fail(fmt.Sprintf("splice: rolled back %s", plural(len(written), "file"))))
			}
		}
		return 1
	}
	if reportText != "" {
		fmt.Fprint(out, reportText)
		if !strings.HasSuffix(reportText, "\n") {
			fmt.Fprintln(out)
		}
	}
	if exitCode != 0 {
		if !keepOnFail && len(written) > 0 {
			if rerr := s.rollback(written); rerr != nil {
				fmt.Fprintf(out, "%s\n", p.fail(fmt.Sprintf("splice: check failed (exit %d); rollback error: %v", exitCode, rerr)))
			} else {
				fmt.Fprintf(out, "%s\n", p.fail(fmt.Sprintf("splice: check failed (exit %d), rolled back %s", exitCode, plural(len(written), "file"))))
			}
		} else {
			fmt.Fprintf(out, "%s\n", p.fail(fmt.Sprintf("splice: check failed (exit %d); edits kept (--keep-on-fail)", exitCode)))
		}
		return exitCode
	}
	return 0
}

// parseCheckArgv splits a `--check` command string into argv. If it contains
// shell control operators (&&, ||, |, ;, >, <, $(, `), it delegates to `sh -c`.
func parseCheckArgv(cmd string) []string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return nil
	}
	if needsShell(cmd) {
		return []string{"sh", "-c", cmd}
	}
	return splitWords(cmd)
}

func needsShell(cmd string) bool {
	var quote byte
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(cmd) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '\\':
			if i+1 < len(cmd) {
				i++
			}
		case '|', '&', ';', '>', '<', '`':
			return true
		case '$':
			if i+1 < len(cmd) && (cmd[i+1] == '(' || cmd[i+1] == '{') {
				return true
			}
		}
	}
	return false
}

func splitWords(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			inWord = true
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inWord = true
			}
		case ' ', '\t', '\n', '\r':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}
