---
name: doc
description: Read exact signatures, types, and doc comments from locally pinned Go, Rust, JS/TS, and Python dependencies offline via `prism doc`.
---

# prism doc

Use `prism doc <pkg> [Symbol]` instead of guessing dependency APIs or searching the web when a package is already pinned in the workspace.

## Common calls

- `prism doc <pkg>` — list exported types, functions, methods, and 1-line doc summaries for the pinned version.
- `prism doc <pkg> <Symbol>` — full signature, struct fields/methods, full doc comment, and local file:line (`next: seek ...`).
- `prism doc --lang go|rust|js|py <pkg> [Symbol]` — force ecosystem if ambiguous.
- `prism doc --json <pkg> [Symbol]` — structured `prism/1` JSON envelope.
