# Prism

The unified static multicall CLI and shared Go library for **glint**, **seek**, **recap**, **crux**, **splice**, **peek**, **lens**, and **pack**.

One static, zero-CGO Go binary (`prism`) ships all eight tools via `argv[0]` symlink dispatch (`prism install-links`) and subcommand dispatch (`prism <tool> ...`), plus bare `prism` / `prism brief` for an instant session briefing and `prism mcp` for a built-in zero-dep JSON-RPC 2.0 MCP server.

## Install

```sh
go install github.com/Vaspyyy/prism/cmd/prism@latest
prism install-links
```

This creates symlinks (`glint`, `seek`, `recap`, `crux`, `splice`, `peek`, `lens`, `pack` → `prism`) beside `prism`. Every short command continues to work identically, and `glint -A file.json|app.log|data.csv` and `glint --pack` delegate in-process to `peek` and `pack`.

```sh
prism                  # instant "where am I" briefing (repo, branch, commands, changed symbols, last crux run, next:)
prism brief --json     # machine-readable prism/1 envelope
prism doc <pkg> [Sym]  # offline local dependency API reader (Go, Rust, JS/TS, Python)
prism pr [num]         # budgeted PR & CI triage card (checks, crux-digested logs, anchored review threads)
prism probe http|db|ports  # budgeted HTTP, SQLite/Postgres schema & read-only SQL, and local listening ports
prism trace compare|prof   # statistical wall/CPU/RSS/strace benchmarks & pprof/perf hotspots mapped to Prism refs
prism mcp              # stdio JSON-RPC 2.0 MCP server exposing prism_brief and all 12 tools
prism install-links    # create/verify symlinks next to the prism binary
```

For numbered source slices and reusable tags, check `prism glint --help` for `--slice` and `--stamp`. If they are missing, install the development build with `go install github.com/Vaspyyy/prism/cmd/prism@main`. See [the Glint examples](tools/glint/README.md#read-selected-source-lines).

## Library Architecture

The core library packages remain **100% stdlib-only** (enforced in CI) so external Go consumers can import them cleanly:

```
github.com/Vaspyyy/prism          (core packages: stdlib only, GPL-3.0)
├── outline/   symbol finder (one parser version for every tool)
├── ref/       parse, format and match refs ("internal/files/files.go:List")
├── repo/      repo root, worktree, git dir, HEAD, branch, default branch, path handling
├── changes/   changed line ranges -> changed symbols
├── focus/     remembered per-worktree context (recap focus, crux last run)
├── work/      one run's context: marks, context: header, JSON context
├── evidence/  link types, basis levels and allowed wording
├── testcmd/   build a test command for a set of test refs (go test -run, pytest, cargo test)
├── report/    prism/1 JSON envelope and shared objects (Symbol, Location, Link, Next)
├── cmd/prism/ multicall binary (argv[0] dispatch, brief, install-links, mcp)
└── tools/     in-tree implementations (glint, seek, recap, crux, splice, peek, lens, pack, doc, pr, probe, trace)
```

A change to outline's rules shows up as a diff of `outline/testdata/corpus.golden`, every symbol it finds in a file of each language it supports; `go test ./outline -update` rewrites it.

## Where the tools started

Before Prism, checked 2026-11-08 against glint 0.6.1, seek 0.1.0, recap 0.1.0, crux 0.3.1. Kept as the record of what v1 set out to fix.

| | glint | seek | recap | crux |
| --- | --- | --- | --- | --- |
| Symbol names | outline shows signatures (`func (g globSet) match(...)`), not qualified names | `outline.Qualified` (`Repo.Open`) | `outline.Qualified` | none, only `file:line` |
| Line ranges | definition line (73) | includes the doc comment (`files.go:70-107`) | definition line (`L73-107`) | n/a |
| Range format | `73 func List(...)` | `path:70-107`, or `L73-107` under a file header | `L73-107` under a file header | `file:line[:col]` |
| Accepts a symbol | n/a | regex pattern (`Repo.Open` as text) | `--show file:name`, `name`, or a file | n/a |
| Structured output | `--json` (bare array, listings only) | none | none | none |
| glint dependency | itself | glint v0.6.1 | glint v0.6.0 (parser can differ from seek's) | none |

The good news: seek and recap already share `glint/outline` and its `Qualified` names, so the names agree. What's missing is one printed form, one range convention, one version, and structured output.

## Spec

- [docs/refs.md](docs/refs.md): the identifier format every tool prints and accepts
- [docs/output.md](docs/output.md): text conventions and the `--json` envelope
- [docs/context.md](docs/context.md): what context is detected, derived and remembered, and the rules for using it
- [docs/evidence.md](docs/evidence.md): links between results and what each may claim
- [docs/roadmap.md](docs/roadmap.md): order of work, per-tool changes, the v1 acceptance test, decisions and non-goals
