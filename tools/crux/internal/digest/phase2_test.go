package digest

import (
	"strings"
	"testing"
)

func TestDedupCascadeGoRustTS(t *testing.T) {
	// Go: 3 call-arity errors to the same function `Compute` collapse into 1 primary + fallout 2
	goLines := []string{
		"# example.com/app",
		"a.go:10:5: not enough arguments in call to Compute",
		"b.go:22:9: too many arguments in call to Compute",
		"c.go:35:3: not enough arguments in call to Compute",
	}
	r := Digest(goLines, 1)
	if len(r.Errors) != 1 {
		t.Fatalf("go cascade expected 1 primary error, got %d: %+v", len(r.Errors), r.Errors)
	}
	if r.Errors[0].Count != 3 || len(r.Errors[0].Locs) != 2 {
		t.Errorf("go cascade count=%d locs=%v, want count=3 len(locs)=2", r.Errors[0].Count, r.Errors[0].Locs)
	}
	if !strings.Contains(strings.Join(r.Errors[0].Body, "\n"), "+2 cascading errors for `Compute`") {
		t.Errorf("go cascade missing fallout note: %v", r.Errors[0].Body)
	}

	// TypeScript: 2 TS2304 errors for `Widget` collapse into 1 primary + fallout 1
	tsLines := []string{
		"src/a.ts(4,12): error TS2304: Cannot find name 'Widget'.",
		"src/b.ts(9,3): error TS2304: Cannot find name 'Widget'.",
	}
	r = Digest(tsLines, 2)
	if len(r.Errors) != 1 || r.Errors[0].Count != 2 {
		t.Fatalf("ts cascade expected 1 error with count 2, got %d: %+v", len(r.Errors), r.Errors)
	}

	// Rust: 2 E0599 errors for missing method `render` collapse into 1 primary
	rsLines := []string{
		"error[E0599]: no method named `render` found for struct `App` in the current scope",
		" --> src/main.rs:14:9",
		"",
		"error[E0599]: no method named `render` found for struct `Panel` in the current scope",
		" --> src/ui.rs:42:5",
	}
	r = Digest(rsLines, 101)
	if len(r.Errors) != 1 || r.Errors[0].Count != 2 {
		t.Fatalf("rust cascade expected 1 error with count 2, got %d: %+v", len(r.Errors), r.Errors)
	}
}

func TestPhase2ParsersVetRuffMypyVitestJestBunClippy(t *testing.T) {
	// 1. go vet (`vet: path:line:col: message`)
	r := Digest([]string{
		"# example.com/pkg",
		"vet: cmd/prism/brief.go:128:24: st.LastRun.Command undefined (type *focus.LastRun has no field or method Command)",
	}, 1)
	if len(r.Errors) != 1 || r.Errors[0].Loc != "cmd/prism/brief.go:128:24" {
		t.Errorf("go vet parse failed: %+v", r.Errors)
	}

	// 2. ruff
	r = Digest([]string{
		"src/app.py:1:8: F401 [*] `os` imported but unused",
		"src/app.py:12:89: E501 Line too long (105 > 88)",
		"Found 2 errors.",
	}, 1)
	if len(r.Errors) != 2 || r.Errors[0].Loc != "src/app.py:1:8" || !strings.Contains(r.Errors[0].Title, "F401") {
		t.Errorf("ruff parse failed: %+v", r.Errors)
	}

	// 3. mypy
	r = Digest([]string{
		"src/model.py:14: error: Incompatible return value type (got \"str\", expected \"int\")  [return-value]",
		"src/model.py:14: note: See docs for return types",
		"Found 1 error in 1 file (checked 5 source files)",
	}, 1)
	if len(r.Errors) != 1 || r.Errors[0].Loc != "src/model.py:14" || len(r.Errors[0].Body) != 1 {
		t.Errorf("mypy parse failed: %+v", r.Errors)
	}

	// 4. vitest
	r = Digest([]string{
		" FAIL  src/math.test.ts > math > adds numbers",
		"AssertionError: expected 4 to be 5",
		" ❯ src/math.test.ts:7:19",
		"      Tests  1 failed | 3 passed (4)",
	}, 1)
	if len(r.Failures) != 1 || r.Failures[0].Runner != "vitest" || r.Failures[0].Loc != "src/math.test.ts:7:19" || r.Tests.Failed != 1 || r.Tests.Passed != 3 {
		t.Errorf("vitest parse failed: failures=%+v tests=%+v", r.Failures, r.Tests)
	}

	// 5. jest
	r = Digest([]string{
		"  ● Math › adds numbers",
		"    expect(received).toBe(expected)",
		"      at Object.<anonymous> (src/math.test.js:11:17)",
		"Tests:       1 failed, 2 passed, 3 total",
	}, 1)
	if len(r.Failures) != 1 || r.Failures[0].Runner != "jest" || r.Failures[0].Loc != "src/math.test.js:11:17" || r.Tests.Failed != 1 || r.Tests.Passed != 2 {
		t.Errorf("jest parse failed: failures=%+v tests=%+v", r.Failures, r.Tests)
	}

	// 6. bun test
	r = Digest([]string{
		"(pass) math > subtracts [0.12ms]",
		"(fail) math > adds numbers [0.45ms]",
		"expect(received).toBe(expected)",
		"      at src/math.test.ts:8:12",
		" 1 pass",
		" 1 fail",
	}, 1)
	if len(r.Failures) != 1 || r.Failures[0].Runner != "bun test" || r.Failures[0].Loc != "src/math.test.ts:8:12" || r.Tests.Passed != 1 || r.Tests.Failed != 1 {
		t.Errorf("bun test parse failed: failures=%+v tests=%+v", r.Failures, r.Tests)
	}

	// 7. cargo clippy warning + error
	r = Digest([]string{
		"error: this `if` statement can be collapsed",
		"  --> src/prism.rs:724:24",
		"   |",
		"724 | } else if foo {",
	}, 101)
	if len(r.Errors) != 1 || r.Errors[0].Loc != "src/prism.rs:724:24" {
		t.Errorf("clippy parse failed: %+v", r.Errors)
	}
}
