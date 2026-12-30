---
title: "Borrowing Blood's Incremental Cache (and Cutting VM Allocations 16,860x)"
published: false
description: "How Vela cut native edit rebuilds from 3.2s to 486ms, warm builds to 10ms, and pure fib(28) VM allocations from 189 MB to 126 KB — plus honest benchmarks vs Rust."
tags: golang, compilers, performance, programminglanguages
---

*Repo: [github.com/Vig-oh/vela](https://github.com/Vig-oh/vela) (zero third-party Go deps) · Try online: [Vela WASM Playground](https://vig-oh.github.io/vela/)*

When you write a small compiled language targeting C99 + GCC, your biggest day-to-day annoyance isn't runtime speed — it's **waiting 3–4 seconds every time you recompile a 40-line file** because GCC keeps re-optimizing the entire runtime alongside your program.

In December 2026 I saw how **`anomalyco/blood`** kept feedback loops sub-second using aggressive content-hashed incremental caching. So for Vela v1.3, I built an external versioned cache at `~/.cache/vela/v1/f1/` and paired it with targeted C99 runtime and VM optimizations.

## 1. Content-Hashed Caching Across Every Stage

Every cache key mixes in a `CompilerID` (version + binary metadata) so upgrading `vela` cleanly invalidates stale artifacts without manual cache busting:

| Bucket | What It Caches | Result |
| :--- | :--- | :--- |
| `check/` | Type/effect/exhaustiveness pass (keyed by full source hash **and** sound `ModuleInterfaceHash`) | Warm `vela check` on 20 files: `55–80ms` |
| `test/` | Passing inline `test "..."` blocks | Skips unchanged tests with `(cached)` (`684ms → 85ms`) |
| `bc/` | `gob`-encoded bytecode for `vela run` and `vela test` | Skips lexer/parser/typecheck/codegen on unchanged files |
| `rt/` | Precompiled `vela_rt.o` (keyed by runtime C source + GCC version + flags, with corrupt-object self-healing retry) | Edit rebuilds skip recompiling the entire runtime! |
| `native/` | Whole compiled binary | Warm rebuilds hit disk directly |

Measured on `vela build --release` (Linux `x86_64`, GCC 13.3):

| Program | Cold Build | Edit 1 Line (cached `vela_rt.o`) | Warm Hit (cached `.bin`) |
| :--- | :---: | :---: | :---: |
| `vs_rust.vela` | `3,258ms` | **`486ms`** | **`10ms`** |
| `concurrent_wordfreq.vela` | `4,099ms` | `1,574ms` | **`14ms`** |

You can bypass any cache with `--no-cache`, and inspect/prune it with `vela cache stats|clear|prune [--max-mb N] [--dry-run]`.

## 2. Cutting VM Allocations by ~16,860× With a Flat Locals Slab

In Vela v1.2, every function call on the Go bytecode VM allocated a fresh `[]Value` slice for its locals. On pure recursive `fib(28)`, the Go heap was allocating **189 MB across 2,057,055 allocations** just to push and pop integers.

The fix in v1.3 was straightforward:

- Add a single `locals []Value` slab on the `VM` struct and a `LocalsBase int` offset on each `Frame`.
- Track `HasCapturedLocals` during compilation (`resolveUpvalue`) so closures stay sound without penalizing non-capturing calls.
- Snapshot the slice on `Continuation` creation so multi-shot algebraic effect handlers remain completely isolated.
- Clear returned local slots so Go's GC never retains dead references.

Result on pure `fib(28)`:

- Before: `189 MB` / `2,057,055` allocations
- After: **`126 KB`** / **`122` allocations** (~**16,860× fewer allocations**)
- Overall `make bench` (`fib(28)` + 5,000 list pushes): VM dropped from `1.634s` (v1.1) → **`769ms`** (v1.3).

## 3. Reproducible Head-to-Head vs Rust (`-C opt-level=3`)

Rather than cherry-picking one microbenchmark, we committed the exact matching programs and runner at `tests/bench/vs_rust/` (`bash tests/bench/vs_rust/run_vs_rust.sh` verifies identical numeric output across median of 3 runs):

| Benchmark | Vela v1.3 (`-O3`) | Rust (`rustc 1.101.0 -O3`) | Why |
| :--- | :---: | :---: | :--- |
| `fib(38)` | **`153ms`** | `207ms` | Unboxed C99 `vfu_*` fast path |
| `primes < 200k` | **`51ms`** | `52ms` | Tight unboxed integer loop |
| `str_200k` (`s = s + "a"`) | `5ms` | **`0ms`** | Linear in both via Perceus `rc == 1` FBIP reuse |
| `map_50k` (50k insert + 50k get) | `22ms` | **`13ms`** | `mix64` + `int32_t` buckets, still boxed `VelaVal` |
| `list_500k` (500k push) | `15ms` | **`5ms`** | Inline `vela_list_push_int_own` vs raw `Vec<i64>` |
| Binary size (unstripped) | **`84K`** | `4.5M` | C99 runtime vs full Rust stdlib |

*(Exact numbers vary slightly by machine load — run `bash tests/bench/vs_rust/run_vs_rust.sh` to verify on your own CPU.)*

Rust still wins decisively on collections (`2–3×` faster on maps and lists) because Vela hasn't added flat unboxed `List[Int]` storage yet — and of course Rust has zero RC overhead and a real production ecosystem. But matching/beating `-O3` on unboxed compute with an `84 KB` binary while compiling in `< 0.5s` on edits feels pretty fun for a zero-dependency Go toolchain.

## Try It

- Browser playground (WASM, no install): https://vig-oh.github.io/vela/
- Repo & benchmark script: https://github.com/Vig-oh/vela
