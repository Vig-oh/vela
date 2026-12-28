# CLI & Editor Reference

## Unified `vela` CLI

```text
vela <command> [arguments]
```

| Command | Description |
| :--- | :--- |
| `vela run <file.vela> [-- args...]` | Compile to bytecode and execute on the Vela VM (supports full multi-shot effects) |
| `vela check <file\|dir...>` | Parse, resolve modules, type-check, effect-check, and verify exhaustiveness |
| `vela build <file.vela> [opts]` | Compile to a standalone native binary via C99 + GCC |
| `vela fmt <file\|dir...> [--check]` | Format `.vela` files canonically (preserves comments; `--check` exits non-zero if changes needed) |
| `vela test [path...] [--filter str]` | Discover and execute inline `test "..."` blocks in parallel |
| `vela doc <file.vela> [--html]` | Render Markdown or standalone dark-themed HTML API docs from `///` doc comments |
| `vela repl` | Start the interactive REPL |
| `vela disasm <file.vela>` | Print compiled bytecode disassembly |
| `vela lsp` | Start the stdio JSON-RPC 2.0 Language Server |
| `vela version` | Print the installed Vela version |

*Shortcut:* `vela hello.vela` is equivalent to `vela run hello.vela`.

### `vela build` Flags
- `-o <path>` — Output binary path (defaults to filename without `.vela`)
- `--release` — Optimize with `-O3 -DVELA_RELEASE -DNDEBUG` and strip `requires`/`ensures` contract checks and `test` blocks
- `--sanitize` — Compile with `-g -O1 -fsanitize=address,undefined -fno-omit-frame-pointer`
- `--emit-c <path>` — Save the generated C99 source file for inspection

### REPL Commands
- `:type <expr>` (`:t`) — Show inferred static type
- `:effects <expr>` (`:e`) — Show inferred algebraic effect row
- `:disasm <expr>` — Print compiled bytecode
- `:load <file>` — Load declarations from a `.vela` file into the session
- `:reset` — Clear all session declarations and bindings
- `:help` / `:quit` (`:q`)

---

## VS Code Extension

A zero-`npm`-dependency VS Code extension lives in [`editors/vscode/`](../editors/vscode/).

### Install
```bash
make install
```
This builds `vela`, installs it to `~/.local/bin/vela`, packages the extension using `editors/vscode/package_vsix.py`, and installs it via `code --install-extension`.

Reload VS Code (`Ctrl+Shift+P` → **Developer: Reload Window**), open any folder, and create any `.vela` file.

### Features
- TextMate syntax highlighting (`///` doc comments, string `{interpolation}`, algebraic effects, types, `@derive`/`@extern`, pipelines `|>`)
- Auto-indent, `//` comment toggle, bracket/quote pairing, indentation folding
- Live LSP diagnostics (with `try this:` hints), hover types & docs, go-to-definition, document outline, and **Format Document** (`Shift+Alt+F`)
- Top-right **▶ Run** button (`Vela: Run Current File`), plus `Vela: Test Current File`, `Vela: Build Native Binary`, and `Vela: Restart Language Server`

### Extension Settings
- `vela.executablePath` (default `"vela"`) — Custom path to the `vela` binary (falls back to `~/.local/bin/vela` automatically if not on GUI `PATH`)
- `vela.enableLSP` (default `true`) — Toggle the built-in language server
