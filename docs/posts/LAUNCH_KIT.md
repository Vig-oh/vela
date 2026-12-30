# Vela Launch Kit (Ready-to-Post Drafts)

Everything below follows platform rules strictly:
- **Zero** vote solicitation, **zero** AI-written comment replies, **zero** hype words.
- **Disambiguate clearly:** Always note `github.com/Vig-oh/vela` (`.vela`), because `go-vela/vela` and other compiler repos share the name "Vela".
- **Split positioning:** Pure PLT/engineering on `r/ProgrammingLanguages` and `r/golang`; transparent *"AI's dream language, engineered for real"* origin note on `Show HN`, X/Bluesky, Dev.to, and video.

---

## 0. One-Time GitHub Setup (After Pushing to `main`)

1. Enable **GitHub Pages** → Settings → Pages → Source: **GitHub Actions** (triggers `.github/workflows/pages.yml`, deploys `https://vig-oh.github.io/vela/`).
2. Upload **`assets/social-preview.png`** (1280×640) → Settings → General → Social preview.
3. Set repo website & topics:
   ```bash
   gh repo edit Vig-oh/vela \
     --homepage "https://vig-oh.github.io/vela/" \
     --add-topic "programming-language-design,effect-handlers,webassembly,perceus,reference-counting,structured-concurrency"
   ```
4. Tag a release (e.g. `v1.3.1`) or run `.github/workflows/release.yml` manually so `releases/latest/download/` hosts prebuilt binaries, `.vsix`, and `SHA256SUMS.txt`.

---

## 1. PLT Discord (`#projects` / `#showcase`) — Day 1–2

> **Vela (`.vela`)** — statically typed, indentation-clean language with Rémy-style algebraic effects, structured concurrency (`scope s:` + `s.spawn`, no `async`/`await`), and dual backends inside one zero-dep Go binary:
> - **Bytecode VM** with multi-shot deep delimited continuations (also compiled to WASM!)
> - **C99 native backend** with Perceus-style `rc == 1` FBIP reuse, evidence-passing tail-resumptive handlers, and `setjmp`/`longjmp` aborts
>
> Live browser playground (8-Queens multi-shot effect preloaded): https://vig-oh.github.io/vela/
> Repo: https://github.com/Vig-oh/vela
>
> Looking for candid critique on `! {...}` effect row ergonomics, the VM-only multi-shot boundary (`E0501` in C99), and anything you can break in the playground!

---

## 2. `r/ProgrammingLanguages` — Day 2–3 (Option B: Engineering First)

**Title:** `Vela: an indentation-clean language with algebraic effects, a multi-shot VM, and a Perceus C99 backend (browser playground)`

**Body:**
> I've been building **Vela** (`.vela`, `github.com/Vig-oh/vela` — distinct from `go-vela/vela`), a statically typed, expression-oriented language with a single zero-dependency Go toolchain (`run`, `check`, `build`, `fmt`, `test`, `doc`, `repl`, `disasm`, `lsp`).
>
> **Try it in the browser (WASM):** https://vig-oh.github.io/vela/
>
> **What I'm exploring in the design:**
> - **Pure-by-default `pub fn`s + set-based Rémy-style effect rows:** Private functions infer effects; `pub fn`s without `! {...}` fail with the exact annotation to add.
> - **Dual execution backends** tested against each other via differential tests:
>   - Bytecode VM supporting full **multi-shot deep delimited continuations** (8-Queens in ~35 lines with a custom `Choose` effect — preloaded in the playground).
>   - C99 native backend via GCC using deterministic RC, `rc == 1` FBIP in-place reuse (`static inline` fast paths), evidence-passing tail-resumptive handlers, and `setjmp`/`longjmp` aborts.
> - **Structured concurrency without `async`/`await` coloring:** `scope s:` + `s.spawn(...)` + `Chan[T]`, rejecting mutable captures across tasks (`E0330`).
> - **Incremental caching (`~/.cache/vela`):** inspired by `anomalyco/blood`, caches `check/`, `test/`, `bc/`, precompiled `vela_rt.o`, and native `.bin` (`3.2s` cold → `486ms` edit → `10ms` warm on `vs_rust.vela`).
>
> ```vela
> effect Store[K, V]:
>     fn get(key: K) -> Option[V]
>     fn put(key: K, val: V) -> Unit
>
> pub fn charge(id: UserId, amount: Int) -> Result[Int, AppError] ! {Store[UserId, Int], Log}
>     requires amount > 0
> :
>     let bal = Store.get(id) ?? return Err(AppError.NotFound(id))
>     if amount > bal: return Err(AppError.InvalidAmount(amount))
>     Store.put(id, bal - amount)
>     Log.info("charged {amount}")
>     Ok(bal - amount)
> ```
>
> **Honest limitations / known trade-offs:**
> - Multi-shot continuations are VM-only; the C99 backend emits `E0501` clearly for them.
> - Non-resuming `longjmp` aborts unwind past intermediate C frames without running local RC epilogues (tail-resumptive handlers and normal control flow pass LeakSanitizer with 0 bytes leaked).
> - Collections are boxed `VelaVal`, so Rust is still 2–3× faster on `Map`/`List` (`tests/bench/vs_rust/` has reproducible scripts for both).
> - Full transparency on origin: this started as a year-end AI-assisted experiment ("what's an AI's dream language?") that we kept pushing through formal spec docs, differential parity tests, and ASan/LSan/UBSan verification.
>
> Repo: https://github.com/Vig-oh/vela
> Would love honest feedback on the effect syntax, typechecker edge cases, or the C99 lowering trade-offs.

---

## 3. Hacker News — `Show HN` — Day 7 (Tue–Thu, 14:00–16:00 UTC / 08:00–10:00 ET)

**URL:** `https://vig-oh.github.io/vela/` (zero-install live playground!)
**Title:** `Show HN: Vela – An algebraic-effects language with a VM and C99 backend`

**First Comment (POST IMMEDIATELY, then rewrite in your own natural words! Never use AI to reply to commenters):**
> Hi HN — I built Vela (https://github.com/Vig-oh/vela, MIT, not related to go-vela/vela).
>
> Full transparency on how it started: as a year-end experiment I asked an AI what its "dream programming language" would look like. Instead of stopping at a toy syntax wrapper, I kept pushing it into a real working compiler/VM with differential testing, LeakSanitizer checks, a VS Code extension, and a WASM playground so people could poke at it honestly.
>
> The link goes straight to the browser playground (running Vela's pure-Go bytecode VM in WebAssembly, sandboxed with a 15s worker timeout). The preloaded example solves 8-Queens with a custom multi-shot `Choose` effect — no manual backtracking stack. You can also switch to the inline-mocking DI demo, contracts, JSON parser, or trigger the `pub fn` purity diagnostic, inspect inferred `! {...}` effects, view bytecode disassembly, or share URLs.
>
> Under the hood (single zero-dependency Go 1.26+ binary):
> - Dual backends verified by differential stdout tests: bytecode VM (multi-shot delimited continuations, flat locals slab cutting fib(28) allocs from 189 MB to 126 KB) and a GCC C99 backend (deterministic RC, Perceus-style `rc == 1` FBIP reuse, evidence-passing tail-resumptive effects, unboxed `vfu_*` math fast paths).
> - Content-hashed external cache (`~/.cache/vela`) inspired by Blood (`3.2s` cold → `486ms` edit → `10ms` warm).
> - Structured concurrency (`scope s:` + `s.spawn`), exhaustive `match`, `requires`/`ensures` contracts, built-in `fmt`/`test`/`doc`/`repl`/`lsp`.
>
> Honest limitations:
> - Multi-shot continuations are VM-only (`E0501` in C99).
> - Aborting `longjmp` handlers skip intermediate C RC epilogues (normal & tail-resumptive paths pass LeakSanitizer with 0 bytes leaked).
> - Reproducible benchmarks vs Rust are in `tests/bench/vs_rust/` — unboxed `fib(38)` is faster on my machine (`153ms` vs `207ms`, `84K` vs `4.5M` binary), while Rust is 2–3× faster on maps and lists because Vela doesn't have flat unboxed `List[Int]` yet.
>
> Mostly curious to hear what breaks when you try the playground, and whether pure-by-default `pub fn` + `! {...}` effect annotations feel worth the typing overhead.

*(Reminder: **never** ask anyone to upvote your HN post.)*

---

## 4. `r/golang` — Day 9 (Go Engineering Angle)

**Title:** `I wrote a zero-dependency programming language toolchain in Go (VM, C99 backend, LSP, formatter, and WASM playground)`

Focus points:
- `go.mod` literally has zero dependencies (`module vela` / `go 1.26.1`).
- `go:embed` bundles all 15 `std/*.vela` modules into one binary.
- Flat `locals []Value` slab optimization in the VM cut `fib(28)` heap allocations from `189 MB / 2,057,055 allocs` → `126 KB / 122 allocs` (~16,860× reduction).
- `GOOS=js GOARCH=wasm` compiled the entire compiler + typechecker + VM + formatter cleanly via `resolve.LoadSource` and `vm.Options{Sandbox: true}`.
- Link to `docs/posts/02-incremental-cache-and-vm-speedups.md` (your published Dev.to link) + playground + repo.

---

## 5. X / Bluesky Thread — Day 5–6 (Attach 45–60s Screen Recording!)

- **Post 1 (attach video directly, no external link yet!):**
  > I asked an AI what its dream programming language would look like — and actually engineered it with a multi-shot VM, a Perceus C99 backend, and a zero-install WASM playground.
  >
  > Here's 8-Queens solved in ~35 lines with a custom `Choose` effect (zero backtracking stack), `486ms` incremental builds, and reproducible benchmarks vs Rust:
- **Post 2 (reply with links):**
  > Try it in your browser (5 seconds, no install): https://vig-oh.github.io/vela/
  > Source + reproducible Rust benchmark script (yes, Rust still wins 2–3× on maps & lists!): https://github.com/Vig-oh/vela
  > Deep dive on the dual VM + C99 effect backends: <Dev.to link>

---

## 6. 45–60 Second Demo Video Script (X / YouTube Shorts / `v.redd.it`)

- **0–6s:** Browser playground open on `8-Queens`. Click **Run** → prints `92` solutions. Text overlay: *"8-Queens. Zero backtracking stack. Custom algebraic effect."*
- **6–18s:** Switch dropdown to **See Pure-fn Effect Error** → click **Run** → compiler prints exact `performs IO` hint. Switch to **Effects as DI** → click **Test** → passes in-memory with zero mocking library.
- **18–32s:** Terminal split → `vela build ... --release` cold `3.2s` → edit 1 line → `486ms` (cached `vela_rt.o`) → warm `10ms`.
- **32–48s:** Run `bash tests/bench/vs_rust/run_vs_rust.sh` → point cleanly at `fib(38)` (`153ms` vs `207ms`), `84K` vs `4.5M`, *and explicitly circle* `map`/`list` where Rust wins!
- **48–55s:** Show playground URL + `github.com/Vig-oh/vela` + 1-line origin caption (*"Started as an AI's dream language — verified with LSan & differential tests"*).

---

## 7. Newsletter / Indie Creator Pitch Template (4 Sentences)

Subject: `Small OSS spotlight: Vela (algebraic effects, WASM playground, dual VM + C99)`

> Hi <Name>,
>
> I'm sharing **Vela** (`github.com/Vig-oh/vela`), an open-source language that started as a year-end "AI's dream programming language" experiment and grew into a zero-dep Go toolchain with a multi-shot VM, a Perceus-style C99 backend (`fib(38)` `153ms` vs Rust `207ms`, `84K` binary; Rust still wins 2–3× on maps/lists), and Blood-inspired incremental caching (`486ms` edit / `10ms` warm).
>
> Visitors can try it live in a sandboxed WebAssembly playground with zero install: https://vig-oh.github.io/vela/ (and reproduce the benchmarks via `tests/bench/vs_rust/run_vs_rust.sh`).
>
> No worries if it's not a fit — just thought your readers might enjoy poking at the dual-backend effect design or the honest trade-offs write-up!

Targets: Console.dev, TLDR Dev, Changelog News, smaller compiler/PLT YouTubers (5k–50k subs).

---

## 8. Publishing the VS Code Extension (Free)

- **Open VSX (Cursor, Windsurf, VSCodium, Theia):**
  1. Create an Eclipse Foundation account + link GitHub + sign Open VSX Publisher Agreement at `https://open-vsx.org`.
  2. Generate an access token in Open VSX User Settings.
  3. Run: `npx ovsx publish editors/vscode/vela-lang.vela-1.3.0.vsix -p <TOKEN>`
- **VS Code Marketplace (official VS Code):**
  1. Create a Microsoft Account + free Azure DevOps organization (`dev.azure.com`).
  2. Create a publisher ID (verify `vela-lang` is available) at `https://marketplace.visualstudio.com/manage`.
  3. Generate a PAT scoped to `Marketplace (Acquire / Manage)`.
  4. Run: `npx @vscode/vsce publish --packagePath editors/vscode/vela-lang.vela-1.3.0.vsix -p <PAT>`

*(Note: verify `editors/vscode/icon.png` is bundled by `package_vsix.py` and listed in `package.json` first!)*

---

## 9. Directories & Ecosystem Checklist

- [ ] **PLDB (`pldb.io`)** — submit Vela with repo URL, MIT license, Go implementation, algebraic effects.
- [ ] **Rosetta Code (`rosettacode.org`)** — add Vela solutions for *Hello World*, *FizzBuzz*, *Fibonacci*, *N-Queens* (using multi-shot `Choose`!).
- [ ] **Awesome lists** (`aalhour/awesome-compilers`, curated PL lists) — read each `CONTRIBUTING.md` carefully first; submit clean alphabetical PRs only where indie languages are welcomed.
- [ ] **Long-term (`lobste.rs`):** Invite-only with 70-day no-self-promo rule. Do **not** spam — focus on great technical posts (`01` / `02`) that someone might submit organically.
- [ ] **Long-term (`hanabi1224/Programming-Language-Benchmarks`):** Requires Dockerized harness + multiple benchmark problems (`binarytrees`, `nbody`, etc.) — great v1.4 PR after launch feedback.
