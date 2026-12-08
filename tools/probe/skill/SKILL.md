---
name: probe
description: Inspect HTTP endpoints, SQLite/Postgres databases, and local listening ports in budgeted agent-friendly format via `prism probe`.
---

# prism probe

Use `prism probe` instead of raw `curl` (which dumps huge HTML/JSON), ad-hoc `sqlite3` scripts, or verbose `ss`/`lsof` pipelines.

## Common calls

- `prism probe http [METHOD] <url> [body]` — status, DNS/connect/TLS/TTFB timing, key headers, and `peek`-summarized JSON or stripped/budgeted HTML body.
- `prism probe db <sqlite|postgres-url>` — `glint -A`-style schema map (tables, row counts, columns, indexes, foreign keys).
- `prism probe db <sqlite|postgres-url> "SELECT ..."` — strictly read-only budgeted query table.
- `prism probe ports [--port N]` — listening local dev servers with port, proto, addr, PID, command, and cwd.
