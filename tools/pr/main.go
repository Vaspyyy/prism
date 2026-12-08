// Package pr implements `prism pr [num]` (alias `forge`) — a single budgeted
// PR & CI triage card combining GitHub PR status, mergeability, unresolved
// review threads anchored to Prism symbol refs, changed symbols, and failed CI
// logs digested in-process through crux.
package pr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/changes"
	"github.com/Vaspyyy/prism/outline"
	"github.com/Vaspyyy/prism/ref"
	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
	"github.com/Vaspyyy/prism/tools/crux"
)

const version = "1.0.0"

// Runner executes an external CLI (primarily `gh`) and returns stdout.
// Replaceable in tests.
type Runner func(ctx context.Context, cwd string, name string, args ...string) ([]byte, error)

func defaultRunner(ctx context.Context, cwd string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return out.Bytes(), nil
}

// CheckSummary represents one CI check on the PR.
type CheckSummary struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // passed, failed, pending, skipped
	Conclusion string `json:"conclusion,omitempty"`
	DetailsURL string `json:"details_url,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	Duration   string `json:"duration,omitempty"`
}

// FailedLogDigest is a crux-digested failed CI job log.
type FailedLogDigest struct {
	Check    string `json:"check"`
	RunID    string `json:"run_id,omitempty"`
	Summary  string `json:"summary"`
	RerunCmd string `json:"rerun_cmd,omitempty"`
}

// ReviewThread is an anchored PR review comment thread.
type ReviewThread struct {
	Path       string `json:"path"`
	Line       int    `json:"line,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Author     string `json:"author"`
	Body       string `json:"body"`
	CreatedAt  string `json:"created_at,omitempty"`
	IsResolved bool   `json:"is_resolved"`
	IsOutdated bool   `json:"is_outdated,omitempty"`
	ReplyCount int    `json:"reply_count,omitempty"`
}

// Result is the prism/1 JSON result for `prism pr --json`.
type Result struct {
	Number          int               `json:"number"`
	Title           string            `json:"title"`
	URL             string            `json:"url"`
	State           string            `json:"state"`
	IsDraft         bool              `json:"is_draft"`
	Author          string            `json:"author"`
	HeadRef         string            `json:"head_ref"`
	BaseRef         string            `json:"base_ref"`
	Mergeable       string            `json:"mergeable"`
	MergeState      string            `json:"merge_state,omitempty"`
	ReviewDecision  string            `json:"review_decision,omitempty"`
	UpdatedAt       string            `json:"updated_at,omitempty"`
	Additions       int               `json:"additions"`
	Deletions       int               `json:"deletions"`
	ChangedFiles    int               `json:"changed_files"`
	ChecksTotal     int               `json:"checks_total"`
	ChecksPassed    int               `json:"checks_passed"`
	ChecksFailed    int               `json:"checks_failed"`
	ChecksPending   int               `json:"checks_pending"`
	Checks          []CheckSummary    `json:"checks,omitempty"`
	FailedLogs      []FailedLogDigest `json:"failed_logs,omitempty"`
	UnresolvedCount int               `json:"unresolved_count"`
	Threads         []ReviewThread    `json:"threads,omitempty"`
	ChangedSymbols  []string          `json:"changed_symbols,omitempty"`
}

type options struct {
	target      string
	repoFlag    string
	dir         string
	noLogs      bool
	allComments bool
	json        bool
	args        []string
}

// Run executes `prism pr` with os.Stdout/os.Stderr.
func Run(args []string) int {
	return runWith(args, os.Stdout, os.Stderr, defaultRunner)
}

func runWith(args []string, stdout, stderr io.Writer, runCmd Runner) int {
	o := options{args: args}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			printHelp(stdout)
			return 0
		case a == "-V" || a == "--version":
			fmt.Fprintln(stdout, "pr", version)
			return 0
		case a == "--json":
			o.json = true
		case a == "--no-logs":
			o.noLogs = true
		case a == "--all-comments":
			o.allComments = true
		case (a == "--repo" || a == "-R") && i+1 < len(args):
			i++
			o.repoFlag = args[i]
		case strings.HasPrefix(a, "--repo="):
			o.repoFlag = strings.TrimPrefix(a, "--repo=")
		case (a == "--dir" || a == "-C") && i+1 < len(args):
			i++
			o.dir = args[i]
		case strings.HasPrefix(a, "--dir="):
			o.dir = strings.TrimPrefix(a, "--dir=")
		case strings.HasPrefix(a, "-"):
			return fail(o, stdout, stderr, report.CodeUsage, "unknown flag: "+a)
		default:
			if o.target == "" {
				o.target = a
			} else {
				return fail(o, stdout, stderr, report.CodeUsage, "unexpected argument: "+a)
			}
		}
	}

	cwd := o.dir
	if cwd == "" {
		cwd, _ = os.Getwd()
	} else if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	res, nexts, err := fetchPR(ctx, cwd, o, runCmd)
	if err != nil {
		return fail(o, stdout, stderr, report.CodeFailed, err.Error())
	}

	if o.json {
		info, _ := repo.Detect(cwd)
		env := report.New("pr", version, o.args, info)
		env.Result = res
		env.Next = nexts
		if err := report.Write(stdout, env); err != nil {
			return 1
		}
		return 0
	}

	renderCard(stdout, res, nexts)
	return 0
}

type ghPRView struct {
	Number           int    `json:"number"`
	Title            string `json:"title"`
	URL              string `json:"url"`
	State            string `json:"state"`
	IsDraft          bool   `json:"isDraft"`
	Mergeable        string `json:"mergeable"`
	MergeStateStatus string `json:"mergeStateStatus"`
	ReviewDecision   string `json:"reviewDecision"`
	HeadRefName      string `json:"headRefName"`
	BaseRefName      string `json:"baseRefName"`
	CreatedAt        string `json:"createdAt"`
	UpdatedAt        string `json:"updatedAt"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	ChangedFiles     int    `json:"changedFiles"`
	Author           struct {
		Login string `json:"login"`
	} `json:"author"`
	StatusCheckRollup []struct {
		Typename    string `json:"__typename"`
		Name        string `json:"name"`
		Context     string `json:"context"`
		Status      string `json:"status"`
		State       string `json:"state"`
		Conclusion  string `json:"conclusion"`
		DetailsURL  string `json:"detailsUrl"`
		TargetURL   string `json:"targetUrl"`
		StartedAt   string `json:"startedAt"`
		CompletedAt string `json:"completedAt"`
	} `json:"statusCheckRollup"`
	Files []struct {
		Path      string `json:"path"`
		Additions int    `json:"additions"`
		Deletions int    `json:"deletions"`
	} `json:"files"`
}

var (
	reActionsRunID = regexp.MustCompile(`/actions/runs/(\d+)`)
	reGitHubPRURL  = regexp.MustCompile(`github\.com/([^/]+/[^/]+)/pull/(\d+)`)
)

func fetchPR(ctx context.Context, cwd string, o options, runCmd Runner) (*Result, []report.Next, error) {
	viewArgs := []string{"pr", "view"}
	if o.target != "" {
		viewArgs = append(viewArgs, o.target)
	}
	if o.repoFlag != "" {
		viewArgs = append(viewArgs, "-R", o.repoFlag)
	}
	viewArgs = append(viewArgs, "--json",
		"number,title,url,state,isDraft,mergeable,mergeStateStatus,reviewDecision,headRefName,baseRefName,author,createdAt,updatedAt,additions,deletions,changedFiles,statusCheckRollup,files")

	raw, err := runCmd(ctx, cwd, "gh", viewArgs...)
	if err != nil {
		return nil, nil, err
	}
	var pr ghPRView
	if err := json.Unmarshal(raw, &pr); err != nil {
		return nil, nil, fmt.Errorf("parse gh pr view JSON: %w", err)
	}

	res := &Result{
		Number:         pr.Number,
		Title:          pr.Title,
		URL:            pr.URL,
		State:          pr.State,
		IsDraft:        pr.IsDraft,
		Author:         pr.Author.Login,
		HeadRef:        pr.HeadRefName,
		BaseRef:        pr.BaseRefName,
		Mergeable:      pr.Mergeable,
		MergeState:     pr.MergeStateStatus,
		ReviewDecision: pr.ReviewDecision,
		UpdatedAt:      formatLocalTime(pr.UpdatedAt),
		Additions:      pr.Additions,
		Deletions:      pr.Deletions,
		ChangedFiles:   pr.ChangedFiles,
	}

	// Parse CI checks rollup.
	var failedChecks []CheckSummary
	for _, c := range pr.StatusCheckRollup {
		name := c.Name
		if name == "" {
			name = c.Context
		}
		url := c.DetailsURL
		if url == "" {
			url = c.TargetURL
		}
		status, concl := normalizeCheck(c.Status, c.State, c.Conclusion)
		runID := ""
		if m := reActionsRunID.FindStringSubmatch(url); m != nil {
			runID = m[1]
		}
		cs := CheckSummary{
			Name:       name,
			Status:     status,
			Conclusion: concl,
			DetailsURL: url,
			RunID:      runID,
			Duration:   calcDuration(c.StartedAt, c.CompletedAt),
		}
		res.Checks = append(res.Checks, cs)
		res.ChecksTotal++
		switch status {
		case "passed", "skipped":
			res.ChecksPassed++
		case "failed":
			res.ChecksFailed++
			failedChecks = append(failedChecks, cs)
		default:
			res.ChecksPending++
		}
	}

	// Determine owner/repo for GraphQL threads & run logs.
	repoSlug := o.repoFlag
	if repoSlug == "" {
		if m := reGitHubPRURL.FindStringSubmatch(pr.URL); m != nil {
			repoSlug = m[1]
		}
	}

	// Fetch review threads via GraphQL and anchor to Prism refs.
	info, _ := repo.Detect(cwd)
	rootDir := cwd
	if info != nil && info.Root != "" {
		rootDir = info.Root
	}

	if repoSlug != "" && pr.Number > 0 {
		threads := fetchReviewThreads(ctx, cwd, repoSlug, pr.Number, o.allComments, rootDir, runCmd)
		for _, th := range threads {
			if !th.IsResolved {
				res.UnresolvedCount++
			}
			res.Threads = append(res.Threads, th)
		}
	}

	// Pipe up to 3 unique failing GitHub Actions run logs through crux.DigestLog.
	if !o.noLogs && len(failedChecks) > 0 {
		seenRuns := make(map[string]bool)
		for _, fc := range failedChecks {
			if fc.RunID == "" || seenRuns[fc.RunID] {
				continue
			}
			seenRuns[fc.RunID] = true
			if len(res.FailedLogs) >= 3 {
				break
			}
			logArgs := []string{"run", "view", fc.RunID, "--log-failed"}
			if repoSlug != "" {
				logArgs = append(logArgs, "-R", repoSlug)
			}
			logBytes, lerr := runCmd(ctx, cwd, "gh", logArgs...)
			if lerr != nil || len(bytes.TrimSpace(logBytes)) == 0 {
				continue
			}
			const maxLogBytes = 2 << 20
			if len(logBytes) > maxLogBytes {
				logBytes = logBytes[len(logBytes)-maxLogBytes:]
			}
			summary, rerun := crux.DigestLog(string(logBytes), fc.Name, rootDir, 12)
			res.FailedLogs = append(res.FailedLogs, FailedLogDigest{
				Check:    fc.Name,
				RunID:    fc.RunID,
				Summary:  summary,
				RerunCmd: rerun,
			})
		}
	}

	// Changed symbols from local git checkout when on the same branch.
	if info != nil && info.Git && (info.Branch == pr.HeadRefName || pr.HeadRefName == "") {
		if cs, err := changes.Compute(info); err == nil && cs != nil {
			var syms []string
			seen := make(map[string]bool)
			for _, sym := range cs.Symbols {
				if sym.Ref != "" && !seen[sym.Ref] {
					seen[sym.Ref] = true
					syms = append(syms, sym.Ref)
				}
			}
			sort.Strings(syms)
			res.ChangedSymbols = syms
		}
	}

	nexts := buildNextHints(res)
	return res, nexts, nil
}

func fetchReviewThreads(ctx context.Context, cwd, repoSlug string, number int, includeResolved bool, rootDir string, runCmd Runner) []ReviewThread {
	owner, name, ok := strings.Cut(repoSlug, "/")
	if !ok {
		return nil
	}
	query := `query($owner:String!,$name:String!,$num:Int!){repository(owner:$owner,name:$name){pullRequest(number:$num){reviewThreads(first:50){nodes{isResolved isOutdated path line originalLine comments(last:5){totalCount nodes{author{login} body createdAt}}}}}}}`
	raw, err := runCmd(ctx, cwd, "gh", "api", "graphql",
		"-f", "query="+query,
		"-f", "owner="+owner,
		"-f", "name="+name,
		"-F", "num="+strconv.Itoa(number),
	)
	if err != nil {
		return nil
	}
	var resp struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads struct {
						Nodes []struct {
							IsResolved   bool   `json:"isResolved"`
							IsOutdated   bool   `json:"isOutdated"`
							Path         string `json:"path"`
							Line         int    `json:"line"`
							OriginalLine int    `json:"originalLine"`
							Comments     struct {
								TotalCount int `json:"totalCount"`
								Nodes      []struct {
									Author struct {
										Login string `json:"login"`
									} `json:"author"`
									Body      string `json:"body"`
									CreatedAt string `json:"createdAt"`
								} `json:"nodes"`
							} `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	var out []ReviewThread
	for _, n := range resp.Data.Repository.PullRequest.ReviewThreads.Nodes {
		if n.IsResolved && !includeResolved {
			continue
		}
		if len(n.Comments.Nodes) == 0 {
			continue
		}
		latest := n.Comments.Nodes[len(n.Comments.Nodes)-1]
		line := n.Line
		if line == 0 {
			line = n.OriginalLine
		}
		symRef := anchorToPrismRef(rootDir, n.Path, line)
		out = append(out, ReviewThread{
			Path:       n.Path,
			Line:       line,
			Ref:        symRef,
			Author:     latest.Author.Login,
			Body:       compactComment(latest.Body, 160),
			CreatedAt:  formatLocalTime(latest.CreatedAt),
			IsResolved: n.IsResolved,
			IsOutdated: n.IsOutdated,
			ReplyCount: n.Comments.TotalCount,
		})
	}
	return out
}

func anchorToPrismRef(rootDir, relPath string, line int) string {
	if relPath == "" {
		return ""
	}
	if line <= 0 {
		return relPath
	}
	full := filepath.Join(rootDir, filepath.FromSlash(relPath))
	data, ok := outline.Read(full)
	if !ok {
		return fmt.Sprintf("%s:%d", relPath, line)
	}
	syms := outline.Parse(relPath, data, 10000)
	if len(syms) == 0 {
		return fmt.Sprintf("%s:%d", relPath, line)
	}
	targets := ref.Targets(relPath, syms)
	refs := ref.Refs(targets)
	bestIdx := -1
	bestSpan := 1 << 30
	for i, s := range syms {
		end := s.End
		if end < s.Line {
			end = s.Line
		}
		if line >= s.Line && line <= end {
			span := end - s.Line
			if span < bestSpan {
				bestSpan = span
				bestIdx = i
			}
		}
	}
	if bestIdx >= 0 {
		return refs[bestIdx].String()
	}
	return fmt.Sprintf("%s:%d", relPath, line)
}

func normalizeCheck(status, state, conclusion string) (normStatus, normConcl string) {
	c := strings.ToUpper(strings.TrimSpace(conclusion))
	s := strings.ToUpper(strings.TrimSpace(status))
	if s == "" {
		s = strings.ToUpper(strings.TrimSpace(state))
	}
	switch c {
	case "SUCCESS":
		return "passed", "success"
	case "SKIPPED", "NEUTRAL":
		return "skipped", strings.ToLower(c)
	case "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE", "CANCELLED":
		return "failed", strings.ToLower(c)
	}
	switch s {
	case "SUCCESS":
		return "passed", "success"
	case "FAILURE", "ERROR":
		return "failed", strings.ToLower(s)
	case "QUEUED", "IN_PROGRESS", "PENDING", "EXPECTED", "WAITING", "REQUESTED":
		return "pending", strings.ToLower(s)
	}
	if c != "" {
		return "passed", strings.ToLower(c)
	}
	return "pending", strings.ToLower(s)
}

func calcDuration(start, end string) string {
	t0, e0 := time.Parse(time.RFC3339, start)
	t1, e1 := time.Parse(time.RFC3339, end)
	if e0 != nil || e1 != nil || t1.Before(t0) {
		return ""
	}
	d := t1.Sub(t0).Round(time.Second)
	return d.String()
}

func formatLocalTime(iso string) string {
	if iso == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	return t.Local().Format("2006-01-02 15:04")
}

func compactComment(body string, limit int) string {
	s := strings.Join(strings.Fields(body), " ")
	if len(s) <= limit {
		return s
	}
	return s[:limit-1] + "…"
}

func buildNextHints(res *Result) []report.Next {
	var nexts []report.Next
	seen := make(map[string]bool)
	add := func(cmd, why string) {
		if cmd == "" || seen[cmd] {
			return
		}
		seen[cmd] = true
		nexts = append(nexts, report.Next{Cmd: cmd, Why: why})
	}
	for _, fl := range res.FailedLogs {
		if fl.RerunCmd != "" {
			add(fl.RerunCmd, "reproduce failed CI check "+fl.Check+" locally")
		}
	}
	for _, th := range res.Threads {
		if !th.IsResolved && th.Ref != "" && !strings.Contains(th.Ref, " ") {
			add("seek "+th.Ref, "inspect code for unresolved comment by @"+th.Author)
			if len(nexts) >= 3 {
				break
			}
		}
	}
	if res.BaseRef != "" {
		add("recap "+res.BaseRef+"...HEAD", "inspect all changed symbols in this PR")
	}
	if res.ChecksFailed == 0 && res.ChecksPending == 0 && res.UnresolvedCount == 0 &&
		strings.EqualFold(res.Mergeable, "MERGEABLE") && !res.IsDraft && strings.EqualFold(res.State, "OPEN") {
		add(fmt.Sprintf("gh pr merge %d --squash", res.Number), "PR is green, clean, and ready to merge")
	}
	return nexts
}

func renderCard(w io.Writer, res *Result, nexts []report.Next) {
	draft := ""
	if res.IsDraft {
		draft = " [DRAFT]"
	}
	fmt.Fprintf(w, "PR #%d: %s%s\n", res.Number, res.Title, draft)
	fmt.Fprintf(w, "  %s · %s -> %s · @%s · +%d -%d (%d files)",
		strings.ToLower(res.State), res.HeadRef, res.BaseRef, res.Author,
		res.Additions, res.Deletions, res.ChangedFiles)
	if res.UpdatedAt != "" {
		fmt.Fprintf(w, " · updated %s", res.UpdatedAt)
	}
	fmt.Fprintln(w)

	// Mergeability + review verdict line.
	mergeStr := strings.ToLower(res.Mergeable)
	if mergeStr == "" {
		mergeStr = "unknown"
	}
	if res.MergeState != "" {
		mergeStr += " (" + strings.ToLower(res.MergeState) + ")"
	}
	revStr := strings.ToLower(res.ReviewDecision)
	if revStr == "" {
		revStr = "none"
	}
	fmt.Fprintf(w, "  merge: %s · review: %s · unresolved: %d\n", mergeStr, revStr, res.UnresolvedCount)

	// Checks summary.
	if res.ChecksTotal > 0 {
		fmt.Fprintf(w, "\nchecks: %d passed, %d failed, %d pending (of %d)\n",
			res.ChecksPassed, res.ChecksFailed, res.ChecksPending, res.ChecksTotal)
		for _, c := range res.Checks {
			if c.Status == "passed" || c.Status == "skipped" {
				continue
			}
			icon := "✗"
			if c.Status == "pending" {
				icon = "…"
			}
			dur := ""
			if c.Duration != "" {
				dur = " (" + c.Duration + ")"
			}
			fmt.Fprintf(w, "  %s %-36s %s%s\n", icon, c.Name, c.Status, dur)
		}
	}

	// Crux-digested failed CI logs.
	for _, fl := range res.FailedLogs {
		fmt.Fprintf(w, "\nci log digest [%s]:\n", fl.Check)
		for _, line := range strings.Split(fl.Summary, "\n") {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}

	// Unresolved review threads anchored to Prism refs.
	if len(res.Threads) > 0 {
		fmt.Fprintf(w, "\nreview threads (%d):\n", len(res.Threads))
		limit := len(res.Threads)
		if limit > 12 {
			limit = 12
		}
		for _, th := range res.Threads[:limit] {
			tag := ""
			if th.IsResolved {
				tag = " [resolved]"
			} else if th.IsOutdated {
				tag = " [outdated]"
			}
			loc := th.Ref
			if loc == "" {
				loc = th.Path
			}
			fmt.Fprintf(w, "  %s%s (@%s, %s)\n", loc, tag, th.Author, th.CreatedAt)
			fmt.Fprintf(w, "    %s\n", th.Body)
		}
		if len(res.Threads) > limit {
			fmt.Fprintf(w, "  … (%d more threads)\n", len(res.Threads)-limit)
		}
	}

	// Changed symbols summary.
	if len(res.ChangedSymbols) > 0 {
		limit := len(res.ChangedSymbols)
		if limit > 12 {
			limit = 12
		}
		fmt.Fprintf(w, "\nchanged symbols (%d): %s", len(res.ChangedSymbols), strings.Join(res.ChangedSymbols[:limit], ", "))
		if len(res.ChangedSymbols) > limit {
			fmt.Fprintf(w, " +%d more", len(res.ChangedSymbols)-limit)
		}
		fmt.Fprintln(w)
	}

	if len(nexts) > 0 {
		fmt.Fprintln(w)
		for _, n := range nexts {
			fmt.Fprintf(w, "next: %-42s %s\n", n.Cmd, n.Why)
		}
	}
}

func fail(o options, stdout, stderr io.Writer, code, msg string) int {
	if o.json {
		cwd := o.dir
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		info, _ := repo.Detect(cwd)
		env := report.New("pr", version, o.args, info)
		env.Fail(code, msg)
		_ = report.Write(stdout, env)
		if code == report.CodeUsage {
			return 2
		}
		return 1
	}
	fmt.Fprintf(stderr, "pr: %s\n", msg)
	if code == report.CodeUsage {
		return 2
	}
	return 1
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `prism pr v%s — PR & CI triage card (alias: prism forge)

USAGE:
  prism pr [number|url] [flags]

Produces one budgeted status card for a GitHub pull request:
- Mergeability, draft status, review decision, and local timestamps
- CI check rollup (passed / failed / pending)
- Failed GitHub Actions logs digested in-process through crux + local rerun hint
- Unresolved review threads anchored to exact Prism symbol refs (path:Symbol)
- Changed symbols summary and runnable next: commands

FLAGS:
  -R, --repo <owner/name>   target GitHub repository
  -C, --dir <path>          local repository directory (default: cwd)
  --no-logs                 skip downloading failed CI job logs
  --all-comments            include resolved review threads
  --json                    emit prism/1 JSON envelope
  -h, --help                show this help
`, version)
}
