---
name: trace
description: Benchmark commands with host load checks, CPU/RSS/syscall diffs, and map CPU/alloc profiles directly to Prism symbol refs via `prism trace`.
---

# prism trace

Use `prism trace` for repeatable performance comparisons and hotspot profiling mapped straight to `path:Symbol` refs.

## Common calls

- `prism trace compare "<old>" "<new>" [-n 7]` — checks `pulse load`, runs interleaved wall/CPU/peak-RSS timings, and prints a concise speedup table.
- `prism trace compare "<old>" "<new>" --strace` — adds top syscall count deltas via `strace -c`.
- `prism trace prof go test -bench BenchmarkX -benchtime 1s ./pkg` — runs Go CPU + alloc profiling and maps hotspots to Prism refs (`path:Symbol`) with `next: seek ...` hints.
- `prism trace prof cpu.prof [mem.prof]` — reads existing `.prof`/`.pprof` files directly in-process.
