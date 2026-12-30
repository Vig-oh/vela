# Vela

**Clear as prose. Proven by the compiler. Fast as native code.**

[![CI](https://github.com/Vig-oh/vela/actions/workflows/ci.yml/badge.svg)](https://github.com/Vig-oh/vela/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/toolchain-Go%201.26%2B%20(zero%20deps)-00ADD8)](go.mod)
[![Backend](https://img.shields.io/badge/native%20backend-C99%20%2B%20GCC-A8B9CC)](internal/codegen/c/codegen.go)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

**[▶ Try Vela in the Browser Playground (WASM, zero install)](https://vig-oh.github.io/vela/)** · [Guided Tour](docs/TOUR.md) · [How Vela Compares](docs/COMPARISON.md) · [`llms.txt`](llms.txt)

**Vela** (`.vela`, `github.com/Vig-oh/vela` — distinct from `go-vela/vela`) is a statically typed, expression-oriented, indentation-clean language that pairs readable syntax and algebraic effects with a complete single-binary toolchain.

![Vela terminal demo: 8-Queens multi-shot algebraic effects, incremental C99 builds, and cached tests](assets/demo.svg)

---

## Why Vela?

- **Zero-ceremony readability:** Expression-oriented syntax, significant indentation with `:`, `=` shorthand for single-expression functions, pipelines (`|>`), built-in string interpolation (`"hi {name}"`), and first-class `///` doc comments.
- **Make illegal states unrepresentable:** Algebraic sum types, named records with spread updates (`Account(..acc, balance: ...)`), `distinct` newtypes, no `null`, no exceptions, Maranget-style exhaustive `match` checking, and optional `requires`/`ensures` contracts.
- **Hindley-Milner inference + traits:** Bidirectional type inference (including pipeline lambda hints), static-dispatch `trait`/`impl`, UFCS method resolution, and `@derive(Eq, Ord, Display, Debug, Hash)`.
- **First-class algebraic effects (`! {Store, Log}`):** Set-based Rémy-style effect rows unify pure-by-default APIs, dependency injection, testing mocks, aborting errors, and multi-shot backtracking (in the VM). Private `fn`s infer effects automatically; `pub fn`s default to **pure** and print the exact `! {...}` annotation to add if effects are used.
- **Fearless structured concurrency:** `scope s:` + `s.spawn(...)` + typed `Chan[T]` with **no `async`/`await` coloring** and compile-time rejection of mutable captures across tasks (`E0330`).
- **Dual execution backends:**
  - **Bytecode VM** (`vela run`) — instant startup, REPL, and true **multi-shot** deep delimited continuations.
  - **Native C99 backend** (`vela build`) — compiles via GCC to standalone native executables with deterministic atomic-aware reference counting, **Perceus-style `rc == 1` FBIP in-place reuse**, evidence-passing tail-resumptive effects, `setjmp`/`longjmp` aborting handlers, and POSIX `pthreads`.
- **One zero-dependency binary:** `run`, `check`, `build`, `fmt`, `test`, `doc`, `repl`, `disasm`, and `lsp` — plus a zero-`npm`-dependency **VS Code extension**.

---

## Vela at a Glance

```vela
type UserId = distinct Int

type AppError:
    NotFound(id: UserId)
    InvalidAmount(amount: Int)

effect Log:
    fn info(msg: String) -> Unit

effect Store[K, V]:
    fn get(key: K) -> Option[V]
    fn put(key: K, val: V) -> Unit

/// Pure by default — no `!` means zero hidden I/O, state, or randomness.
pub fn paid_revenue(orders: List[Order]) -> Int =
    orders
        |> filter(o => o.paid)
        |> map(o => o.total)
        |> sum

/// Explicit effect row + contracts verified in debug/test builds (stripped with `--release`).
pub fn charge(id: UserId, amount: Int) -> Result[Int, AppError] ! {Store[UserId, Int], Log}
    requires amount > 0
    ensures r => match r:
        Ok(bal): bal >= 0
        Err(_): true
:
    let bal = Store.get(id) ?? return Err(AppError.NotFound(id))
    if amount > bal:
        return Err(AppError.InvalidAmount(amount))
    let next = bal - amount
    Store.put(id, next)
    Log.info("charged {amount} from user {id}")
    Ok(next)

/// Inline tests swap real effects for in-memory handlers in a few lines.
test "charge updates balance and logs once":
    let mut logs: List[String] = []
    let mut db = {UserId(1): 100}
    let res = handle charge(UserId(1), 40):
        Store.get(k) => resume(db.get(k))
        Store.put(k, v) =>
            db = db.insert(k, v)
            resume(())
        Log.info(msg) =>
            logs = logs.push(msg)
            resume(())
    assert_eq(res, Ok(60))
    assert_eq(logs.len(), 1)
```

---

## Benchmarks

Measured locally on Linux `x86_64` (Go 1.26.1, GCC 13.3.0, `rustc 1.101.0`):

### `fib(28)` + 5,000 list pushes (`make bench`)
| Runtime | Time | Notes |
| :--- | :--- | :--- |
| **Vela VM** (`vela run`) | `769ms` | Down from `1.634s` in v1.1 (2.1× faster) |
| **Python 3.12** | `73ms` | CPython interpreter |
| **Vela native** (`vela build --release`) | **`2ms`** | **257.3× faster than the VM** (unboxed + FBIP reuse + static strings) |
| **Raw C** (`gcc -O3`) | `2ms` | Theoretical ceiling |

### Incremental Build Cache (`--release`, `~/.cache/vela/v1/f1/`)
| Program | Cold Build | Edit Build (cached `vela_rt.o`) | Warm Build (cached `.bin`) |
| :--- | :---: | :---: | :---: |
| `vs_rust.vela` | `3,258ms` | **`486ms`** | **`10ms`** |
| `concurrent_wordfreq.vela` | `4,099ms` | `1,574ms` | **`14ms`** |

### Head-to-head vs Rust (`-C opt-level=3`, median of 3 runs)

Reproduce locally with `bash tests/bench/vs_rust/run_vs_rust.sh` ([`bench.vela`](tests/bench/vs_rust/bench.vela) vs [`bench.rs`](tests/bench/vs_rust/bench.rs), output parity verified):

| Benchmark | Vela v1.3 (`-O3`) | Rust (`-C opt-level=3`) | Notes |
| :--- | :---: | :---: | :--- |
| Recursive `fib(38)` (`39,088,169`) | **`153ms`** | `207ms` | Vela faster (unboxed C99 `vfu_*`) |
| Count primes `< 200,000` (`17,984`) | **`51ms`** | `52ms` | Tie |
| 200,000 string appends (`s = s + "a"`) | `5ms` | **`0ms`** | Linear in both (Perceus FBIP reuse) |
| 50,000 map inserts + 50,000 lookups | `22ms` | **`13ms`** | `mix64` + `int32_t` buckets vs Rust `HashMap` |
| 500,000 list pushes | `15ms` | **`5ms`** | Inline `vela_list_push_int_own` vs raw `Vec<i64>` |
| Binary size (unstripped) | **`84 KB`** | `4.5 MB` | ~54× smaller native binary |

*Pure monomorphic `Int`/`Float`/`Bool` functions are automatically lowered to unboxed C99 fast paths (`vfu_*`) while keeping `VelaVal` as the general polymorphic fallback. Pure `fib(28)` on the VM uses a flat locals slab (`126 KB / 122 allocs`, down from `189 MB / 2,057,055 allocs`).*

---

## Quick Start

### Option 1: Try in Your Browser (Zero Install)
Open the **[Vela WebAssembly Playground](https://vig-oh.github.io/vela/)** — runs the pure-Go bytecode VM client-side with preloaded `8-Queens`, effect DI mocking, contracts, JSON parser, formatter, and bytecode disassembly.

### Option 2: Prebuilt Binary (Linux & macOS)
```bash
curl -fsSL https://raw.githubusercontent.com/Vig-oh/vela/main/scripts/install.sh | sh
```
*(No Go required for `run`, `check`, `fmt`, `test`, `repl`, `disasm`, or `lsp`; `vela build` uses GCC. SHA-256 verified against `SHA256SUMS.txt` once release assets are attached.)*

### Option 3: Build from Source

#### Prerequisites
- **Go 1.26+**
- **GCC** (for `vela build` native binaries)
- **Python 3** (optional, to package the `.vsix` VS Code extension)

```bash
git clone https://github.com/Vig-oh/vela.git
cd vela

# Build ./vela
make build

# Install vela to ~/.local/bin and the VS Code extension into VS Code
make install
```

### Try the Showcases
```bash
# 8-Queens solved in 92 solutions via a custom multi-shot algebraic effect
./vela run examples/backtrack_nqueens.vela

# Capability-based dependency injection & mocking
./vela run examples/todo_effects.vela

# Pure-Vela JSON parser, query, and serializer
./vela run examples/json_tool.vela

# Parallel word frequency counter (goroutines on VM, pthreads when built natively)
./vela build examples/concurrent_wordfreq.vela -o wordfreq --release
./wordfreq

# Run all inline tests across std/ and examples/
./vela test std/ examples/

# Interactive REPL (:type, :effects, :disasm, :load)
./vela repl
```

---

## Unified Toolchain

| Command | Purpose |
| :--- | :--- |
| `vela run <file.vela> [--no-cache] [-- args]` | Run on the bytecode VM (supports full multi-shot effects + cached bytecode) |
| `vela check <file\|dir...> [--no-cache]` | Incremental type-check, effect-check, and exhaustiveness verification |
| `vela build <file.vela> [-o out] [--release\|--sanitize\|--emit-c\|--no-cache]` | Compile to a standalone native binary via C99 + GCC with cached `vela_rt.o`/`.bin` |
| `vela fmt <file\|dir...> [--check]` | Canonical comment-preserving AST formatter |
| `vela test [path...] [--filter str] [--no-cache]` | Run inline `test "..."` blocks in parallel (skips unchanged passing tests) |
| `vela cache <stats\|clear\|prune [--max-mb N] [--dry-run]>` | Inspect, prune, or clear `~/.cache/vela` |
| `vela doc <file.vela> [--html]` | Generate Markdown or standalone HTML API documentation |
| `vela repl` | Interactive REPL with `:type`, `:effects`, and `:disasm` |
| `vela disasm <file.vela>` | Disassemble compiled bytecode |
| `vela lsp` | Language Server Protocol server over stdio |

See [`docs/CLI_AND_EDITOR.md`](docs/CLI_AND_EDITOR.md) for all flags and VS Code setup.

---

## Architecture

```mermaid
flowchart LR
    SRC[".vela + std/"] --> FE["Lexer + Parser"]
    FE --> AST["AST"]
    AST --> DX["fmt / docgen"]
    AST --> TC["Resolve + HM Types + Effect Rows + Exhaustiveness"]
    TC --> LSP["vela lsp"]
    TC --> VM["Bytecode + Deep-Continuation VM"]
    TC --> CC["C99 Backend + GCC + RC/FBIP Runtime"]
```

Read the full breakdown in [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).

---

## Documentation

- [Guided Tour (`docs/TOUR.md`)](docs/TOUR.md) — Hello World, loops, timers, ADTs, algebraic effects, concurrency
- [How Vela Compares (`docs/COMPARISON.md`)](docs/COMPARISON.md) — Objective comparison vs Koka, Effekt, Gleam, Python, and Rust
- [Language Specification (`docs/SPEC.md`)](docs/SPEC.md) — Formal EBNF grammar, precedence, effect rows, memory model
- [Architecture (`docs/ARCHITECTURE.md`)](docs/ARCHITECTURE.md) — Compiler pipeline, VM continuations, C99 RC/FBIP runtime
- [Standard Library (`docs/STDLIB.md`)](docs/STDLIB.md) — All 15 embedded `std/*.vela` modules
- [CLI & VS Code Extension (`docs/CLI_AND_EDITOR.md`)](docs/CLI_AND_EDITOR.md) — Command reference and editor setup
- [Agent Reference (`llms.txt`)](llms.txt) — Concise syntax, effect rows, and CLI loop for coding agents
- [Contributing (`CONTRIBUTING.md`)](CONTRIBUTING.md) & [Changelog (`CHANGELOG.md`)](CHANGELOG.md)

---

## Verification & CI

```bash
go test -race ./...
make check-all
./vela test std/ examples/
make diff-test
make asan-test   # Full ASan + LeakSanitizer (0 bytes leaked) + UBSan
bash tests/bench/vs_rust/run_vs_rust.sh
```

### Current Known Limitations (Honest Notes)
- **Multi-shot continuations:** Supported natively on the Vela VM (`vela run`); the C99 native backend targets tail-resumptive (evidence passing) and aborting (`setjmp`/`longjmp`) handlers and emits `E0501` clearly for multi-shot handlers (including `resume` inside loops).
- **Aborting `longjmp` cleanup:** Non-resuming abort handlers (`setjmp`/`longjmp`) unwind past intermediate C frames without running their local RC epilogues; tail-resumptive handlers and normal control flow are 100% leak-free under LeakSanitizer.
- **`@extern("c", ...)` & `@derive`:** Parsed and type-gated (`! FFI`); full native C emission and trait `impl` completeness checks remain on the post-`v1.3` roadmap.

---

## Origin & Credits

Vela started as a year-end experiment asking *"what would an AI's dream programming language look like?"* — and kept going past a sketch into a tested, sanitized, dual-backend toolchain with reproducible benchmarks and a browser playground. Its incremental cache layout is inspired by [`anomalyco/blood`](https://github.com/anomalyco/blood), and its RC/FBIP reuse ideas draw from Koka's Perceus model.

---

## License

[MIT](LICENSE)
