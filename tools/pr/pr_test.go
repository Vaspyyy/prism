package pr

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestPRTriageCardAnchorsCommentsAndDigestsCILogs(t *testing.T) {
	dir := t.TempDir()
	// Create a real Go file so Prism outline anchors the review comment to pkg/server.go:HandleRequest.
	srcDir := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "server.go"), []byte(`package pkg

func HandleRequest(id string) error {
	if id == "" {
		return nil
	}
	return nil
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build a noisy 200-line GitHub Actions log with a real Go test failure buried inside.
	var noisyLog strings.Builder
	for i := 0; i < 120; i++ {
		noisyLog.WriteString("test (ubuntu-latest)\tgo test\t2026-12-08T16:10:00.0000000Z === RUN   TestNoise\n")
	}
	noisyLog.WriteString("test (ubuntu-latest)\tgo test\t2026-12-08T16:10:01.0000000Z === RUN   TestHandleRequest\n")
	noisyLog.WriteString("test (ubuntu-latest)\tgo test\t2026-12-08T16:10:01.1000000Z     server_test.go:14: expected error for empty id\n")
	noisyLog.WriteString("test (ubuntu-latest)\tgo test\t2026-12-08T16:10:01.2000000Z --- FAIL: TestHandleRequest (0.01s)\n")
	noisyLog.WriteString("test (ubuntu-latest)\tgo test\t2026-12-08T16:10:01.3000000Z FAIL\tgithub.com/acme/app/pkg\t0.02s\n")

	mockRun := func(ctx context.Context, cwd, name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "pr view"):
			return []byte(`{
				"number": 42,
				"title": "Fix empty id handling",
				"url": "https://github.com/acme/app/pull/42",
				"state": "OPEN",
				"isDraft": false,
				"mergeable": "MERGEABLE",
				"mergeStateStatus": "UNSTABLE",
				"reviewDecision": "CHANGES_REQUESTED",
				"headRefName": "fix-id",
				"baseRefName": "main",
				"updatedAt": "2026-12-08T15:00:00Z",
				"additions": 12,
				"deletions": 3,
				"changedFiles": 2,
				"author": {"login": "alice"},
				"statusCheckRollup": [
					{"name": "lint", "status": "COMPLETED", "conclusion": "SUCCESS", "startedAt": "2026-12-08T15:00:00Z", "completedAt": "2026-12-08T15:00:10Z"},
					{"name": "test (ubuntu-latest)", "status": "COMPLETED", "conclusion": "FAILURE", "detailsUrl": "https://github.com/acme/app/actions/runs/998877/job/123", "startedAt": "2026-12-08T15:00:00Z", "completedAt": "2026-12-08T15:00:45Z"}
				]
			}`), nil
		case strings.HasPrefix(joined, "api graphql"):
			return []byte(`{
				"data": {
					"repository": {
						"pullRequest": {
							"reviewThreads": {
								"nodes": [
									{
										"isResolved": false,
										"isOutdated": false,
										"path": "pkg/server.go",
										"line": 5,
										"comments": {
											"totalCount": 1,
											"nodes": [{"author": {"login": "bob"}, "body": "Should return ErrEmptyID instead of nil", "createdAt": "2026-12-08T15:05:00Z"}]
										}
									},
									{
										"isResolved": true,
										"isOutdated": false,
										"path": "pkg/server.go",
										"line": 3,
										"comments": {
											"totalCount": 1,
											"nodes": [{"author": {"login": "bob"}, "body": "Already fixed", "createdAt": "2026-12-08T14:00:00Z"}]
										}
									}
								]
							}
						}
					}
				}
			}`), nil
		case strings.HasPrefix(joined, "run view 998877 --log-failed"):
			return []byte(noisyLog.String()), nil
		default:
			t.Fatalf("unexpected gh command: %s %s", name, joined)
			return nil, nil
		}
	}

	var out, errBuf bytes.Buffer
	code := runWith([]string{"--dir", dir, "42"}, &out, &errBuf, mockRun)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"PR #42: Fix empty id handling",
		"1 passed, 1 failed, 0 pending",
		"test (ubuntu-latest)",
		"ci log digest [test (ubuntu-latest)]:",
		"TestHandleRequest",
		"pkg/server.go:HandleRequest",
		"Should return ErrEmptyID",
		"next: seek pkg/server.go:HandleRequest",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("card missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Already fixed") {
		t.Errorf("resolved thread should be hidden by default:\n%s", got)
	}

	// Verify --json passes prism/1 schema check.
	out.Reset()
	code = runWith([]string{"--dir", dir, "--json", "42"}, &out, &errBuf, mockRun)
	if code != 0 {
		t.Fatalf("json code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
	var env struct {
		Result Result `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Result.UnresolvedCount != 1 || len(env.Result.FailedLogs) != 1 {
		t.Fatalf("unexpected result: %+v", env.Result)
	}
	if env.Result.Threads[0].Ref != "pkg/server.go:HandleRequest" {
		t.Fatalf("expected anchored ref pkg/server.go:HandleRequest, got %q", env.Result.Threads[0].Ref)
	}
}
