# Changelog

All notable changes to Vela are documented in this file.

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
