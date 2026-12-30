# How Vela Compares

An honest, side-by-side look at where **Vela** (`.vela`, [`github.com/Vig-oh/vela`](https://github.com/Vig-oh/vela)) overlaps with existing languages — and where mature languages are far better choices today.

| Language | Primary Strength | Syntax Feel | Effect System | Concurrency | Execution / Memory | Where It Beats Vela |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **Vela (v1.3)** | Readable syntax + algebraic effects + single zero-dep toolchain | Indentation-clean, expression-oriented | Rémy-style set-based `! {Eff}` rows; pure-by-default `pub fn` | `scope s:` + `s.spawn` + `Chan[T]` (no `async`/`await`) | Bytecode VM (multi-shot continuations) + C99 Perceus `rc == 1` FBIP native | — (experimental v1.3 project, tiny ecosystem) |
| **Koka** | Production-grade research language for algebraic effects | Expression-oriented, braces | Full row-polymorphic algebraic effects (incl. multi-shot compiled natively) | Evidence-passing handlers | C via Perceus RC + reuse specialization | Years of formal PLT research, native multi-shot continuations, richer effect polymorphism |
| **Effekt** | Lexical effect handlers & capability safety | Scala-like / blocks | Second-class lexical capabilities & effects | Effect-based fibers | Multiple backends (JS, Chez, LLVM) | Deep academic foundation, native multi-backend handler optimization |
| **Gleam** | Friendly, reliable BEAM/JS apps | Curly-brace ML-like | No built-in algebraic effects (explicit `Result`) | Erlang OTP actors / processes | BEAM VM & JavaScript | Mature ecosystem, Hex packages, fault-tolerant OTP production story |
| **Python** | Ubiquity & unmatched library ecosystem | Indentation-clean | None (dynamic) | `asyncio` / threads / multiprocessing | CPython bytecode (+ C extensions) | Massive stdlib/PyPI ecosystem, industry adoption, tooling maturity |
| **Rust** | Memory-safe systems performance without GC/RC | Expression-oriented, braces | No algebraic effects (`Result` + `async`/`await`) | Ownership + `Send`/`Sync` + async runtimes | LLVM native, borrow checker | 2–3× faster collections (`Vec`/`HashMap`), zero RC overhead, crates.io, full C FFI, battle-tested safety |

## Honest Takeaway

- **Use Rust, Go, Gleam, or Python** for production software. They have ecosystems, battle-tested runtimes, and communities.
- **Try Vela** if you're curious about:
  - How clean Python-like readability feels combined with pure-by-default algebraic effect rows (`! {Store, Log}`) and inline effect-mocking tests.
  - Seeing **two backends in one small zero-dep Go repo**: a multi-shot deep-continuation VM alongside a C99 native backend with Perceus-style `rc == 1` in-place reuse and unboxed `vfu_*` math fast paths.
  - Running a full language toolchain (`run`, `check`, `build`, `fmt`, `test`, `doc`, `repl`, `disasm`, `lsp`) compiled from zero third-party Go dependencies — plus a live WebAssembly playground.
