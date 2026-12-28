# Vela Architecture

This document describes how the Vela compiler, type/effect checker, bytecode VM, C99 native backend, and developer toolchain fit together.

## Compiler Pipeline

```mermaid
flowchart TD
    SRC["Source (.vela + embedded std/)"] --> LEX["internal/lexer\n(indent + Paren/Block stack + trivia)"]
    LEX --> PARSE["internal/parser\n(recursive descent + Pratt + recovery)"]
    PARSE --> AST["internal/ast\n(spans, doc comments, comments)"]
    AST --> FMT["internal/fmt\n(canonical formatter)"]
    AST --> DOC["internal/docgen\n(Markdown / HTML docs)"]
    AST --> RES["internal/resolve\n(module loader, cycles, topo order)"]
    RES --> TC["internal/typecheck\n(HM + Rémy rows + contracts + capture check)"]
    TC --> EXH["internal/exhaust\n(Maranget usefulness matrix)"]
    TC --> LSP["internal/lsp\n(stdio JSON-RPC 2.0)"]
    EXH --> BC["internal/bytecode\n(compiler + disassembler)"]
    BC --> VM["internal/vm\n(deep continuations + goroutines)"]
    EXH --> CC["internal/codegen/c\n(C99 emitter + evidence passing)"]
    CC --> GCC["GCC + runtime/c/src/vela_rt.c\n(RC + FBIP reuse + pthreads)"]
    GCC --> BIN["Standalone Native Binary"]
```

## Key Subsystems

### 1. Front-End (`span`, `diag`, `token`, `lexer`, `ast`, `parser`)
- **Byte-offset spans:** `span.File` indexes newline offsets once for `O(log n)` line/column lookups across diagnostics, stack traces, and LSP ranges.
- **Indentation + delimiter stack:** `Paren` frames suppress `NEWLINE`/`INDENT`/`DEDENT` inside `()`, `[]`, `{}`. When `:` or `=>:` ends a line inside parens and the next non-blank line is more indented, a `Block` frame is pushed until dedent so multi-line lambdas (`map(x =>:\n    ...\n)`) parse naturally.
- **String interpolation:** Tokenized directly as `StrStart`, expression tokens, `StrMid`, ..., `StrEnd`, supporting nested braces and `\{` escapes.
- **Human-centered diagnostics (`diag`):** Multi-span ANSI errors with underline carets, secondary labels, `NO_COLOR` support, Levenshtein *"did you mean…?"* suggestions, missing match-arm witnesses, and exact `! {...}` effect annotations.

### 2. Type & Effect System (`types`, `resolve`, `typecheck`, `exhaust`)
- **Bidirectional Hindley-Milner inference:** Union-find type variables with generalization levels, occurs check, and readable variable naming (`a`, `b`, `c`). Call checking runs in two passes: non-lambda arguments unify first so lambda parameters inherit concrete types (`orders |> filter(o => o.paid)`).
- **Set-based Rémy effect rows:** Function types carry `fn(...) -> R ! {Eff1, Eff2 | e}`. Order and duplicates are canonicalized away. Private `fn`s infer effects automatically; `pub fn`s without `!` default to pure and emit `E0310` with the exact `! {...}` annotation to add if effects are used.
- **Maranget exhaustiveness (`exhaust`):** Builds a pattern usefulness matrix over finite algebraic domains (`Bool`, `Unit`, tuples, sum types) and open domains (`Int`, `String`, lists), synthesizing concrete missing patterns (`E0320`) and flagging unreachable arms (`W0321`). Guards are conservatively treated as fallible.
- **Concurrency safety:** Inside `s.spawn(...)`, mutating a `let mut` local declared outside the spawn closure is rejected statically (`E0330`).
- **FFI boundary:** `@extern("c", "sym")` functions require the `! FFI` effect.

### 3. Bytecode VM (`bytecode`, `vm`)
- Fixed-width instruction stream (`Op`, `A`, `B`, `Line`) with constant pool and human-readable disassembler (`vela disasm`).
- **Deep delimited continuations:** On `OpPerform`, the VM searches the handler stack from innermost to outermost, clones the frame slice, value stack slice, and nested handler frames above the matching handler into a first-class `Continuation` value, and unwinds to invoke the handler arm outside the handler.
  - Each `resume(val)` call re-pushes the handler and executes a **fresh clone** of the captured slice — supporting tail-resumptive, aborting, one-shot, and **multi-shot** handlers (e.g., backtracking `Choose` in `examples/backtrack_nqueens.vela`).
  - Lexical `let mut` bindings are stored in shared `*Cell` wrappers so outer mutable cells (like log buffers in tests) update cleanly across handler invocations.
- **Structured concurrency:** `scope s:` waits on a `sync.WaitGroup`; `s.spawn(...)` forks a child VM with an immutable global snapshot onto a Go goroutine, communicating through typed Go-backed `Chan[T]` channels.

### 4. Native C99 Backend (`codegen/c`, `runtime/c/src/`)
- Generates self-contained C99 compiled with `gcc -std=c99` and the embedded runtime (`//go:embed src/vela_rt.h src/vela_rt.c`).
- **Tagged values & deterministic RC:** Heap objects carry `VelaObj { rc, kind, shared }`. Thread-local objects use non-atomic RC increments/decrements; objects sent across `spawn` or `Chan` are marked `shared = 1` recursively and switch to atomic RC.
- **Perceus-style FBIP reuse:** `vela_list_push`, `vela_map_insert`, and `vela_concat` mutate backing buffers in place when `rc == 1 && !shared`. For self-reassignment `xs = xs.push(elem)`, codegen skips the extra retain so the fast path triggers in `O(1)` amortized.
- **Evidence-passing effects:** Thread-local `vela_ev_top` stack handles tail-resumptive handlers as direct C calls with zero stack switching, and aborting handlers via `setjmp`/`longjmp`. Multi-shot `resume` (including inside loops) is diagnosed cleanly with `E0501` pointing to `vela run`.
- **Native concurrency:** `scope`/`spawn`/`Chan` map onto POSIX `pthreads`, mutexes, and condition variables.

### 5. Developer Experience (`fmt`, `docgen`, `repl`, `lsp`)
- **`internal/fmt`:** Canonical AST formatter preserving standalone comments, tested for byte-for-byte idempotency across the entire standard library.
- **`internal/docgen`:** Generates Markdown and styled standalone HTML docs from `///` comments, signatures, and effect rows.
- **`internal/repl`:** Persistent session loop supporting `:type`, `:effects`, `:disasm`, `:load`, `:reset`, and `:quit`.
- **`internal/lsp`:** Zero-dependency stdio JSON-RPC 2.0 server powering live diagnostics, hover types/docs, go-to-definition, document symbols, and formatting.
