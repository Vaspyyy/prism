---
name: pr
description: One-call PR and CI triage card via `prism pr [num]`: mergeability, checks, unresolved comments anchored to Prism refs, changed symbols, and crux-digested failed CI logs.
---

# prism pr

Use `prism pr [num]` (or `prism forge [num]`) instead of chaining multiple `gh pr view`, `gh pr checks`, `gh api`, and `gh run view --log-failed` calls.

## Common calls

- `prism pr` — triage card for the current branch's open PR.
- `prism pr 42` — triage card for PR #42.
- `prism pr 42 --no-logs` — fast status/comments card without downloading CI logs.
- `prism pr 42 --json` — structured `prism/1` JSON envelope.
