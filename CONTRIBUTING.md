# Contributing to Vela

Thanks for checking out Vela! This repository is intentionally self-contained with **zero third-party Go or npm dependencies**.

## Prerequisites
- **Go 1.26+** (builds the compiler, VM, LSP, formatter, docgen, and REPL)
- **GCC** (compiles Vela's generated C99 code and runtime via `vela build`)
- **Python 3** (optional — only needed to package the `.vsix` extension via `editors/vscode/package_vsix.py`)
- **Node.js** (optional — syntax-checking `editors/vscode/extension.js`)

## Development Workflow

```bash
# Build the unified CLI binary (./vela)
make build

# Run all Go unit & integration tests with the race detector
go test -race ./...

# Check and test all standard library modules and example programs
make check-all
./vela test std/ examples/

# Differential parity tests (VM stdout must match GCC-compiled native binary)
make diff-test

# Native memory & undefined-behavior verification (ASan + UBSan)
ASAN_OPTIONS=detect_leaks=0 make asan-test

# Compare VM vs native (-O3) performance
make bench

# Install vela to ~/.local/bin and the VS Code extension
make install
```

## Repository Layout

| Path | Responsibility |
| :--- | :--- |
| `cmd/vela/` | Unified CLI entry point (`run`, `check`, `build`, `fmt`, `test`, `doc`, `repl`, `disasm`, `lsp`) |
| `internal/span`, `internal/diag` | Source byte-offset indexing and multi-span ANSI diagnostics |
| `internal/token`, `internal/lexer`, `internal/ast`, `internal/parser` | Indentation-aware front-end with `Paren`/`Block` stack and trivia preservation |
| `internal/types`, `internal/resolve`, `internal/typecheck`, `internal/exhaust` | HM inference, Rémy-style effect rows, module loader, and Maranget exhaustiveness |
| `internal/bytecode`, `internal/vm` | Bytecode compiler, disassembler, and deep delimited-continuation VM |
| `internal/codegen/c`, `runtime/c/src/` | C99 transpiler + embedded deterministic RC/FBIP runtime (`vela_rt.h`/`vela_rt.c`) |
| `internal/fmt`, `internal/docgen`, `internal/repl`, `internal/lsp` | Canonical formatter, doc generator, interactive REPL, and stdio LSP server |
| `std/` | Embedded standard library (`//go:embed *.vela`) |
| `examples/` | End-to-end showcase programs |
| `editors/vscode/` | Zero-dependency VS Code extension + `.vsix` packager |
| `tests/differential`, `tests/bench` | VM vs C99 parity tests, ASan/UBSan tests, and benchmark runner |

## Guidelines
- Keep the Go toolchain dependency-free (standard library only).
- Any change to syntax or runtime semantics should include tests and pass `make diff-test` (unless intentionally VM-only, like multi-shot continuations).
- Keep error diagnostics clear, friendly, and actionable — include `try this:` hints wherever possible.
- Preserve formatter idempotency (`go test -race ./internal/fmt`).
