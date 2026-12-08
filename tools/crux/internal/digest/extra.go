package digest

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	// ruff concise format: path.py:12:5: F401 [*] `os` imported but unused
	ruffConciseRe = regexp.MustCompile(`^(\S+\.pyi?):(\d+):(\d+): ([A-Z]{1,4}\d{3,4}) (.+)$`)
	ruffFoundRe   = regexp.MustCompile(`^Found (\d+) errors?\.$`)

	// mypy format: path.py:12: error: Incompatible types ...  [assignment]
	// or path.py:12:5: error: ...  [arg-type]
	mypyRe      = regexp.MustCompile(`^(\S+\.pyi?):(\d+)(?::(\d+))?: (error|note|warning): (.+)$`)
	mypyFoundRe = regexp.MustCompile(`^Found (\d+) errors? in \d+ files?\b`)
	mypyOkRe    = regexp.MustCompile(`^Success: no issues found in \d+ source files?`)

	// vitest / jest failure & summary patterns
	vitestFailLineRe = regexp.MustCompile(`^\s*[×✕✗]\s+(.+?)(?:\s+\(\d+\s*m?s\))?\s*$`)
	vitestFailFileRe = regexp.MustCompile(`^\s*FAIL\s+(\S+\.(?:[cm]?[jt]sx?))\s*(.*)$`)
	vitestAtRe       = regexp.MustCompile(`^\s*[❯>]\s+(\S+\.(?:[cm]?[jt]sx?):\d+(?::\d+)?)`)
	vitestTestsRe    = regexp.MustCompile(`^\s*Tests\s+(.+)$`)
	jestBulletRe     = regexp.MustCompile(`^\s*●\s+(.+)$`)
	jestTestsRe      = regexp.MustCompile(`^\s*Tests:\s+(.+)$`)
	jsCountRe        = regexp.MustCompile(`(\d+)\s+(failed|passed|skipped|todo)`)

	// bun test patterns
	bunFailRe    = regexp.MustCompile(`^\(fail\)\s+(.+?)(?:\s+\[[\d.]+m?s\])?\s*$`)
	bunPassRe    = regexp.MustCompile(`^\(pass\)\s+`)
	bunAtRe      = regexp.MustCompile(`^\s*at\s+(?:.*\()?(\S+\.(?:[cm]?[jt]sx?):\d+(?::\d+)?)\)?`)
	bunSummaryRe = regexp.MustCompile(`^\s*(\d+)\s+(pass|fail)\s*$`)
)

// ruffDiag parses ruff concise diagnostics (`file.py:12:5: F401 ...`).
func ruffDiag(s *state, i int) int {
	l := s.lines[i]
	if ruffFoundRe.MatchString(l) && s.tools["ruff"] {
		return i + 1
	}
	m := ruffConciseRe.FindStringSubmatch(l)
	if m == nil {
		return 0
	}
	s.tool("ruff")
	addItem(s, &Item{Kind: "error", Title: m[4] + ": " + m[5], Loc: loc3(m[1], m[2], m[3])})
	return i + 1
}

// mypyDiag parses mypy errors, warnings, notes, and summary lines.
func mypyDiag(s *state, i int) int {
	l := s.lines[i]
	if mypyFoundRe.MatchString(l) || mypyOkRe.MatchString(l) {
		s.tool("mypy")
		return i + 1
	}
	m := mypyRe.FindStringSubmatch(l)
	if m == nil {
		return 0
	}
	s.tool("mypy")
	loc := loc3(m[1], m[2], m[3])
	if m[4] == "note" {
		if n := len(s.r.Errors); n > 0 && len(s.r.Errors[n-1].Body) < 6 {
			s.r.Errors[n-1].Body = append(s.r.Errors[n-1].Body, "note: "+m[5])
		}
		return i + 1
	}
	addItem(s, &Item{Kind: m[4], Title: m[5], Loc: loc})
	return i + 1
}

// jsTestFail parses vitest, jest, and bun test failures and summaries.
func jsTestFail(s *state, i int) int {
	l := s.lines[i]

	// bun test: `(pass) ...` / `(fail) suite > name [1.2ms]` / `N pass` / `M fail`
	if bunPassRe.MatchString(l) {
		s.tool("bun test")
		return i + 1
	}
	if m := bunSummaryRe.FindStringSubmatch(l); m != nil && s.tools["bun test"] {
		n, _ := strconv.Atoi(m[1])
		if m[2] == "pass" {
			s.r.Tests.Passed += n
		} else {
			s.r.Tests.Failed += n
		}
		return i + 1
	}
	if m := bunFailRe.FindStringSubmatch(l); m != nil {
		s.tool("bun test")
		it := &Item{Kind: "fail", Title: strings.TrimSpace(m[1]), Runner: "bun test"}
		end := i + 1
		for end < len(s.lines) {
			next := s.lines[end]
			if bunFailRe.MatchString(next) || bunPassRe.MatchString(next) || bunSummaryRe.MatchString(next) {
				break
			}
			t := strings.TrimSpace(next)
			if t == "" {
				end++
				continue
			}
			if at := bunAtRe.FindStringSubmatch(next); at != nil && it.Loc == "" {
				it.Loc = at[1]
			}
			if len(it.Body) < 8 {
				it.Body = append(it.Body, t)
			}
			end++
		}
		s.r.Failures = append(s.r.Failures, it)
		return end
	}

	// vitest / jest summary lines (`Tests  2 failed | 5 passed (7)` or `Tests:  1 failed, 4 passed, 5 total`)
	if m := vitestTestsRe.FindStringSubmatch(l); m != nil {
		if parseJSTestCounts(s, m[1]) {
			s.tool("vitest")
			return i + 1
		}
	}
	if m := jestTestsRe.FindStringSubmatch(l); m != nil {
		if parseJSTestCounts(s, m[1]) {
			s.tool("jest")
			return i + 1
		}
	}

	// vitest: `FAIL  src/foo.test.ts > suite > test name`
	if m := vitestFailFileRe.FindStringSubmatch(l); m != nil {
		file := m[1]
		rest := strings.TrimSpace(m[2])
		if strings.HasPrefix(rest, ">") {
			s.tool("vitest")
			title := strings.TrimSpace(strings.TrimPrefix(rest, ">"))
			it := &Item{Kind: "fail", Title: title, Loc: file, Runner: "vitest"}
			end := i + 1
			for end < len(s.lines) {
				next := s.lines[end]
				if vitestFailFileRe.MatchString(next) || vitestTestsRe.MatchString(next) || strings.HasPrefix(strings.TrimSpace(next), "⎯⎯") {
					break
				}
				if at := vitestAtRe.FindStringSubmatch(next); at != nil {
					it.Loc = at[1]
				}
				if t := strings.TrimSpace(next); t != "" && len(it.Body) < 8 {
					it.Body = append(it.Body, t)
				}
				end++
			}
			s.r.Failures = append(s.r.Failures, it)
			return end
		}
		return 0
	}

	// jest: `  ● Suite › test name`
	if m := jestBulletRe.FindStringSubmatch(l); m != nil {
		s.tool("jest")
		it := &Item{Kind: "fail", Title: strings.TrimSpace(m[1]), Runner: "jest"}
		end := i + 1
		for end < len(s.lines) {
			next := s.lines[end]
			if jestBulletRe.MatchString(next) || jestTestsRe.MatchString(next) || strings.HasPrefix(strings.TrimSpace(next), "Test Suites:") {
				break
			}
			if at := bunAtRe.FindStringSubmatch(next); at != nil && it.Loc == "" {
				it.Loc = at[1]
			}
			if t := strings.TrimSpace(next); t != "" && len(it.Body) < 8 {
				it.Body = append(it.Body, t)
			}
			end++
		}
		s.r.Failures = append(s.r.Failures, it)
		return end
	}

	// vitest inline fail line ` × suite > test name (12ms)` (when no FAIL header followed)
	if m := vitestFailLineRe.FindStringSubmatch(l); m != nil && (s.tools["vitest"] || strings.Contains(m[1], " > ")) {
		s.tool("vitest")
		it := &Item{Kind: "fail", Title: strings.TrimSpace(m[1]), Runner: "vitest"}
		end := i + 1
		for end < len(s.lines) {
			next := s.lines[end]
			if vitestFailLineRe.MatchString(next) || vitestFailFileRe.MatchString(next) || vitestTestsRe.MatchString(next) {
				break
			}
			if at := vitestAtRe.FindStringSubmatch(next); at != nil && it.Loc == "" {
				it.Loc = at[1]
			}
			if t := strings.TrimSpace(next); t != "" && len(it.Body) < 6 {
				it.Body = append(it.Body, t)
			}
			end++
		}
		s.r.Failures = append(s.r.Failures, it)
		return end
	}

	return 0
}

func parseJSTestCounts(s *state, rest string) bool {
	ms := jsCountRe.FindAllStringSubmatch(rest, -1)
	if len(ms) == 0 {
		return false
	}
	for _, m := range ms {
		n, _ := strconv.Atoi(m[1])
		switch m[2] {
		case "failed":
			s.r.Tests.Failed += n
		case "passed":
			s.r.Tests.Passed += n
		case "skipped", "todo":
			s.r.Tests.Skipped += n
		}
	}
	return true
}
