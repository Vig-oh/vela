# Changelog

All notable changes to Vela are documented in this file.

## [1.1.0] — 2026-12-28

Tier 1 performance, zero-leak memory safety, and correctness release.

### Added & Improved
- **Unboxed C99 primitive fast paths (`internal/codegen/c/unboxed.go`):** Fixed-point analyzer compiles pure monomorphic `Int`/`Float`/`Bool` functions directly to raw `int64_t`/`double`/`bool` C99 (`vfu_*`), cutting `primes < 200k` from `0.114s` → **`0.038s`** and `fib(38)` from `2.570s` → **`0.202s`** (matching/beating Rust `-O` on both), and `fib(28) + 5k list pushes` from `21ms` → **`5ms`** (313.4× faster than the VM).
- **Zero-leak native RC (full LeakSanitizer):** Added deterministic per-statement, per-scope, per-match-arm, and per-loop temp release tracking in `internal/codegen/c/codegen.go`. All 4 native showcase binaries (`json_tool`, `todo_effects`, `concurrent_wordfreq`, `contracts_bank`) pass full ASan + UBSan + LeakSanitizer with **`0 bytes leaked`**.
- **Mutable capture boxing (`VelaBox`):** Closures and algebraic effect handler arms capturing outer `let mut` variables now share a refcounted `VelaBox` on native C99 (`examples/todo_effects.vela` added to differential parity and ASan suites).
- **`O(1)` hash-backed `VelaMap`:** Replaced linear `O(n)` map scans in `runtime/c/src/vela_rt.c` with an open-addressed FNV-1a hash table preserving insertion order and FBIP `rc == 1` reuse.
- **Lock-free `O(1)` amortized VM `list.push`:** Atomic frontier claim (`listClaimed *atomic.Int64`) preserves full immutability and goroutine race-freedom while eliminating `O(n²)` slice copying (`50,000` pushes complete cleanly in seconds).
- **Fixed `std/rand.vela` overflow:** Replaced signed-overflowing LCG multiplier in `lcg_next` with signed-safe constants and added inline determinism test.
- **CI:** Enabled full LeakSanitizer (no `detect_leaks=0`) in GitHub Actions.

## [1.0.0] — 2026-12-28

Initial release of the **Vela** programming language and unified toolchain.

### Highlights
- **Language & Front-End:** Indentation-clean expression-oriented syntax, `Paren`/`Block` delimiter stack, string interpolation (`"hello {name}"`), raw/triple-quoted strings, pipelines (`|>`), `??` coalesce, `?` propagation, `for`/`while` loops, `///` doc comments, and error-recovering parser.
- **Type & Effect System:** Bidirectional Hindley-Milner inference, set-based Rémy-style algebraic effect rows (`! {Store[UserId, Int], Log | e}`), pure-by-default `pub fn` policy with exact `! {...}` suggestions, `distinct` newtypes, algebraic sum types, named records with spread update, `requires`/`ensures` contracts, Maranget exhaustiveness/unreachable-arm checking, and static `spawn` mutable-capture safety.
- **Dual Execution Backends:**
  - Segmented-stack **bytecode VM** (`vela run`) with full multi-shot deep delimited continuations and goroutine-backed structured concurrency (`scope`/`spawn`/`Chan[T]`).
  - Standalone **native C99 backend** (`vela build`) compiled via GCC with deterministic atomic-aware reference counting, Perceus-style `rc == 1` FBIP in-place list/string/map reuse, evidence-passing tail-resumptive effects, `setjmp`/`longjmp` aborting handlers, and POSIX `pthreads` concurrency.
- **Unified Single-Binary Toolchain:** `run`, `check`, `build`, `fmt`, `test`, `doc`, `repl`, `disasm`, and `lsp`.
- **Standard Library (`std/`):** 15 embedded modules including `prelude`, `list`, `map`, `set`, `string`, `math`, `iter`, `json` (pure-Vela parser/serializer), `io`, `fs`, `time`, `rand`, `env`, `args`, and `test`.
- **VS Code Extension (`editors/vscode/`):** Zero-dependency syntax highlighting, language config, live LSP diagnostics/hover/definition/outline/formatting, and one-click run/test/build commands with a Python `.vsix` packager.
