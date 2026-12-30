---
title: "Two Backends, One Effect System: Compiling Algebraic Effects to a Multi-Shot VM and Perceus C99"
published: false
description: "How Vela runs the same algebraic-effects code on a deep-continuation bytecode VM and a GCC-compiled C99 backend with Perceus-style rc==1 in-place reuse."
tags: compilers, programminglanguages, golang, c
---

*Note: Vela (`github.com/Vig-oh/vela`, not `go-vela/vela`) is an experimental v1.3 language with zero third-party Go or npm dependencies. You can run every example below right in your browser at the [Vela Playground](https://vig-oh.github.io/vela/).*

When I wanted to test whether an indentation-clean, Python-like language could carry **real algebraic effects** without sacrificing native speed, I ended up building **two execution backends** inside one Go binary:

1. **A bytecode VM** (`vela run`) supporting full **multi-shot deep delimited continuations** (great for instant startup, tests, REPL, and compiling to WebAssembly).
2. **A C99 native backend** (`vela build`) compiling via GCC with **deterministic reference counting**, **Perceus-style `rc == 1` FBIP (Functional But In-Place) reuse**, **evidence-passing tail-resumptive handlers**, and **unboxed math fast paths**.

Here is what worked cleanly, what was unexpectedly tricky, and where the native backend still draws an honest boundary.

## The Hook: 8-Queens Without a Backtracking Stack

In Vela, private functions infer effects automatically; `pub fn`s default to **pure** and print the exact `! {...}` annotation to add if they perform side effects.

With a custom `Choose` effect, solving 8-Queens needs zero manual stack or recursion over candidate lists inside `queens`:

```vela
effect Choose:
    fn pick(max: Int) -> Int
    fn fail() -> Int

fn queens(n: Int, row: Int, placed: List[Int]) -> List[Int] ! Choose:
    if row == n:
        return placed
    let col = Choose.pick(n)
    if !safe(row, col, placed):
        let _ = Choose.fail()
        return []
    queens(n, row + 1, placed.push(col))

fn solve_queens(n: Int) -> List[List[Int]]:
    handle queens(n, 0, []):
        Choose.pick(limit) =>
            let mut acc: List[List[Int]] = []
            let mut c = 0
            while c < limit:
                acc = acc.concat(resume(c))
                c += 1
            acc
        Choose.fail() => []
        return sol => [sol]
```

Calling `resume(c)` inside a `while` loop resumes the **exact same captured continuation** up to `n` times — turning a single linear search path into all 92 solutions.

## Backend 1: Deep Delimited Continuations in a Go VM

On the bytecode VM, `handle` pushes a `HandlerFrame` recording the current frame depth, stack base, and locals base. When `OpPerform` fires:

1. The VM walks down the handler stack to find the matching handler for `Eff.op`.
2. It slices/clones the captured frames, value stack slice, and — since v1.3 — the **flat `locals` slab slice** into a `Continuation` value.
3. It passes that continuation as `resume` into the handler arm closure.

Each invocation of `resume(val)` restores an isolated clone of the captured frames and locals slab, so multi-shot backtracking cannot clobber sibling branches.

One subtle bug we only caught when optimizing the locals slab: **performing an outer effect from inside a resumed continuation**. When that happens, `runUntil` has to distinguish a normal arm return from an effect unwind (an explicit `unwound` flag), otherwise the handler drops a stray `Unit` value and skips its `return` arm.

## Backend 2: Evidence-Passing C99 + `setjmp`/`longjmp`

Compiling arbitrary multi-shot continuations directly to portable C99 without stack copying is famously hard. Instead of pretending we solved it in C, Vela classifies handlers at compile time:

- **Tail-resumptive handlers** (e.g., `Store.get`, `Store.put`, `Log.info` — calling `resume(...)` once in tail position): compiled with **evidence passing** (passing a lightweight handler struct/context pointer), so effect calls become direct calls with zero continuation capture and **0 bytes leaked under LeakSanitizer**.
- **Aborting handlers** (never calling `resume`, like early-exit error handlers): compiled via `setjmp`/`longjmp`.
- **Multi-shot handlers** (calling `resume` more than once or inside a loop): explicitly rejected on the native backend with a clear compile diagnostic (`E0501`), pointing the user to `vela run` on the VM.

Keeping that boundary explicit avoided silent UB while keeping the C99 runtime small, readable, and easy to sanitize.

## Making Immutable-Style Updates Fast: Perceus FBIP in C99

Because Vela uses deterministic atomic-aware reference counting (`rc`), mutating a local list or string with `xs = xs.push(i)` or `s = s + "a"` can check `rc == 1` at runtime (`vela_is_unique`).

In v1.3 we made the hot RC and push helpers `static inline` in `vela_rt.h`:

- `vela_retain` / `vela_release` / `vela_is_unique`
- `vela_list_push_own` / `vela_list_push_int_own`
- `vela_concat_bytes_own`
- `vela_map_insert_own` / `vela_map_remove_own`

Combined with an `exprHasAssignTo` aliasing guard in the C99 codegen (so `xs = f(xs)` never steals a buffer still referenced by a side-effecting subexpression), 200,000 `s = s + "a"` appends run in **linear time (~2–5ms)** instead of quadratic O(n²).

## Keeping Both Backends Honest

Any dual-backend language drifts fast if you don't automate parity. Every CI run executes:

- **Differential tests** (`make diff-test`): runs programs on both the VM and GCC-compiled C99 binary and asserts identical stdout.
- **Sanitizer suite** (`make asan-test`): compiles generated C99 binaries with `-fsanitize=address,undefined` and LeakSanitizer (`0 bytes leaked` across all 12 sanitizer cases).
- **Reproducible benchmarks** (`bash tests/bench/vs_rust/run_vs_rust.sh`): verifies identical numeric outputs against Rust (`rustc -C opt-level=3`).

## Honest Known Limitations

- Multi-shot continuations are VM-only (`E0501` in C99).
- Aborting `longjmp` handlers unwind past intermediate C frames without running their local RC epilogues.
- Rust's `Vec<i64>` and `HashMap` are still 2–3× faster than Vela's boxed `VelaVal` collections (we haven't implemented flat unboxed `List[Int]` storage yet).

## Origin Note & Try It

Vela started as a year-end experiment: *"what would an AI's dream programming language look like?"* — and kept going past the sketch stage because I wanted to see if it could actually typecheck cleanly, survive LeakSanitizer, and match native speeds on real CPU workloads.

- **Try in your browser (WASM):** https://vig-oh.github.io/vela/
- **Source & docs:** https://github.com/Vig-oh/vela
- **Comparison vs Koka / Effekt / Gleam / Python / Rust:** `docs/COMPARISON.md`

If you break something in the playground or have strong opinions on the `! {...}` effect syntax, I'd genuinely love to hear it.
