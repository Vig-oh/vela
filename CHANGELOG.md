# Changelog

All notable changes to Vela are documented in this file.

## [1.3.0] — 2026-12-30

Blood-inspired content-hashed incremental caching (`~/.cache/vela/v1/f1/`) plus Phase 2A C99 runtime, FBIP codegen, and VM flat-locals speedups.

### Added & Improved
- **Incremental caching (`internal/cache`, `cmd/vela`):**
  - External versioned cache at `~/.cache/vela/v1/f1/` (`VELA_CACHE_DIR` / `$XDG_CACHE_HOME/vela` overrides, atomic writes, automatic `CompilerID` invalidation, and oldest-first auto-pruning via `VELA_CACHE_MAX_MB`).
  - Cached buckets for `check/` (using sound `ModuleInterfaceHash`), `test/` (skipping unchanged passing tests with `(cached)` output), `bc/` (`gob`-cached bytecode for both `vela run` and `vela test`), `rt/` (precompiled `vela_rt.o` with corrupt-object self-healing retry), and `native/` (whole-binary cache).
  - Added `--no-cache` flag on `run`, `check`, `build`, and `test`, plus `vela cache stats`, `vela cache clear`, and `vela cache prune [--max-mb N] [--dry-run]`.
  - **Build cache timings (`--release`):** `vs_rust.vela` cold `3,258ms` → edit (cached `vela_rt.o`) **`486ms`** → warm (cached `.bin`) **`10ms`**; `concurrent_wordfreq.vela` cold `4,099ms` → edit **`1,574ms`** → warm **`14ms`**; `vela test` cold `684ms` → warm **`85ms`**.
- **C99 runtime & FBIP codegen (`runtime/c/src/vela_rt.{h,c}`, `internal/codegen/c/codegen.go`):**
  - `static inline` `vela_retain`, `vela_release`, `vela_is_unique`, `vela_list_push_own`, and `vela_list_push_int_own` (zero cross-TU call overhead for primitives and unshared list pushes).
  - Added `vela_concat_bytes_own`, `vela_map_insert_own`, and `vela_map_remove_own`, wired into `emitBlock` FBIP fast paths with `exprHasAssignTo` aliasing safety guards.
  - Replaced double FNV-1a calls on primitive keys in `vela_hash` with `mix64` (splitmix64 mixer), shrank `VelaMap.buckets` to `int32_t *` with pre-allocation overflow guards, and added inline `VELA_INT` fast-path key comparison in `map_find_entry`.
  - Fixed `vela_mark_shared` atomic read race, `vela_box_set` locked `shared` check, `vela_map_new` overflow ordering, and `vela_list_concat_own(xs, xs)` self-aliasing heap-buffer-overflow + `SIZE_MAX` guards.
- **VM flat locals slab (`internal/bytecode/bytecode.go`, `internal/vm/{value,vm}.go`):**
  - Added `HasCapturedLocals` tracking and flat `locals []Value` slab (`LocalsBase` on `Frame`, `Locals []Value` snapshot on `Continuation` for multi-shot isolation), cutting pure `fib(28)` allocations by **~16,860×** (`189 MB / 2,057,055 allocs` → **`126 KB / 122 allocs`**).
  - Fixed an outer-effect-inside-resumed-continuation unwind bug (`unwound` flag in `runUntil`/`invokeContinuation` preventing a leaked `UnitVal()` and skipped `RetArm`).

## [1.2.0] — 2026-12-29

Comprehensive correctness, performance, memory/concurrency hardening, type/effect soundness, and tooling release covering 49 audit findings across the runtime, compiler, VM, stdlib, formatter, LSP, docgen, REPL, and VS Code extension.

### Breaking / Minor Behavior Changes
- **`Chan[T].recv()` returns `Option[T]`:** Returns `Some(val)` while open/buffered and `None` once closed and empty (`try_recv()` matches). `close()` is idempotent; `send()` on a closed channel fails/panics cleanly on both VM and native C.
- **`return` / `?` inside `handle`:** Exits the enclosing `fn` (matching `if`/`match`/`for` semantics), unwinding handle-body frames (`OpReturnFn`) and restoring `vela_ev_top` before returning.
- **`INT64_MIN` arithmetic overflow:** `INT64_MIN / -1`, `INT64_MIN % -1`, and `-INT64_MIN` now fail/panic cleanly on both VM and native C (including unboxed fast paths).
- **IEEE 754 `NaN != NaN`:** VM float equality matches native C.
- **Strict parsing & compound assignments:** Native `parse_int`/`parse_float` reject trailing garbage, overflow (`ERANGE`), and embedded NULs; compound assignments (`+=`, `-=`, `*=`, `/=`, `%=`) reject non-numeric types with `E0301`.

### Fixed & Improved
- **Native C99 backend & runtime:** Exact per-expression `primKind` tracking in `unboxed.go`, handler delegation (`vela_ev_top = f->prev`), `VelaCtor.is_distinct` formatting, user `impl` dispatch before built-in switch, chunked `Fs.read_text` + checked `Fs.write_text`, `vela_str_split` leak fix, `VelaMap` dead-entry compaction, `#ifdef VELA_TRACK_ALLOCS` release gating, immortal static string literals (`rc = -1`), FBIP ownership transfer (`vela_concat_own`, `vela_list_concat_own`, `push`/`concat`/`insert`/`remove`/`+`/`+=`), 2× list growth, word-oriented hashing + `tag_hash`, `op_ids` fast dispatch, zero-alloc `String.byte_at` & range `for` loops, `VelaBox.mu` + atomic `shared`, `VelaTask.join_mu` + checked `pthread_create`, `VELA_SCOPE` joining unjoined tasks on free, thread-local xorshift64*/splitmix64 `Rand.int`, UTF-8 rune helpers, NUL-safe `mem_find`/`memcmp`, `volatile` handle result, `E0501`/`E0502` bounds & non-tail `resume` rejection, `ensures` checks on early `return`/`?`, deterministic sorted C output, module-ID namespacing, `OrPat` differing bindings, and declaration-keyed `mutCaptured`.
- **Bytecode VM & front-end:** Removed dead `&VM{}` allocation and stack-slice call args (**VM `fib(28) + 5k pushes`: `1.634s` → `769ms`**), mutex+condvar `VChan` ring buffer, shared `ioMu`, bytecode `$vela_list_map`/`filter`/`fold` helpers for effect unwinding, length-prefixed `MapKey`, overflow-safe `..=` loops, UTF-8 identifiers, `%=`, unclosed `(`, exponent checks, `\xNN`/`\u{...}` escapes, `E0203` duplicate import aliases, `UnifyRow` rollback & row occurs/level checks, partial handler op checks, generic field substitution, `E0330` spawn capture tracking, nested ctor/list exhaustiveness, and RFC 8259 JSON number/escape handling in `std/json.vela`.
- **Tooling & DX:** Canonical `abs` path filter in `vela test`, UTF-8 ↔ UTF-16 LSP positions + version `1.2.0`, cached immutable embedded `std/*` modules, VS Code debounce timer cleanup on close, comment- & precedence-preserving formatter (including unattached `///` module headers and contract `=` indent), `TypeAlias`/type-param/trait-method/effect-arg rendering in `docgen`, and REPL `1.2.0` with validated `:load`, expanded `startsDecl`, and single-eval `let` bindings via `vm.Options.Preloaded`.
- **Performance (`--release` / GCC `-O3`):** `fib(28) + 5k list pushes` dropped from `5ms` → **`2ms`** (**257.3×** over VM); 200k string appends run in **`3ms`**, 50k map inserts + 50k lookups in **`15ms`**, 500k list pushes in **`14ms`**, and `std/json.parse` on 2,000 objects in **`20ms`**.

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
