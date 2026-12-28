# Vela Language Support for VS Code

Zero-dependency VS Code extension for the [Vela](../../README.md) programming language.

## Features
- Syntax highlighting for `.vela` files (`///` doc comments, string `{interpolation}`, algebraic effects `! {Log}`, types, `@derive`/`@extern`, pipelines `|>`)
- Auto-indent, comment toggling (`//`), bracket/quote pairing, and indentation folding
- Built-in Language Server (`vela lsp`) integration:
  - Live diagnostics with `try this:` hints
  - Hover inferred types & doc comments
  - Go-to-definition
  - Document Outline symbols
  - Format Document (`Shift+Alt+F`)
- Editor title play button (`Vela: Run Current File`), plus `Vela: Test Current File` and `Vela: Build Native Binary` commands

## Settings
- `vela.executablePath` — path to `vela` (defaults to `vela` on `PATH` or `~/.local/bin/vela`)
- `vela.enableLSP` — enable/disable the built-in language server (`true`)
