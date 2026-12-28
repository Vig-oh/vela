# Vela Language Specification (v1.0)

## 1. Philosophy

Vela is a statically typed, expression-oriented, indentation-scoped programming language built on four unifying principles:

1. **Readable as prose** — minimal syntax noise, pipelines (`|>`), string interpolation, `:` blocks, `=` single-expression functions.
2. **Illegal states are unrepresentable** — algebraic data types, `distinct` newtypes, no `null`, no exceptions, exhaustive pattern matching, optional `requires`/`ensures` contracts.
3. **Side effects are values & capabilities** — set-based algebraic effect rows (`! {IO, State[Int] | e}`) make purity visible, dependency injection effortless, and testing trivial.
4. **One toolchain, zero friction** — `run`, `check`, `build`, `fmt`, `test`, `doc`, `repl`, `disasm`, and `lsp` ship in one binary.

---

## 2. Lexical Structure

- Encoding: UTF-8.
- Indentation: significant spaces (4 spaces canonical in `vela fmt`; tabs are rejected with a clear diagnostic).
- Comments:
  - Line comment: `// ...`
  - Doc comment: `/// ...` attaches to the immediately following declaration.
- Delimiter & Indentation Stack:
  - Opening `(`, `[`, `{` pushes a `Paren` frame that suppresses `NEWLINE`, `INDENT`, and `DEDENT`.
  - When `:` or `=>:` is immediately followed by a newline inside a `Paren` frame, the lexer pushes a `Block` frame tracking the body's indentation until dedent, enabling clean multi-line lambdas (`map(x =>:\n    ...\n)`) and `handle` expressions inside calls.
- String interpolation:
  - `"hello {name}, total = {a + b}"` tokenizes into `STR_START`, expression tokens, `STR_MID`, ..., `STR_END`.
  - Escape sequences: `\n`, `\r`, `\t`, `\\`, `\"`, `\'`, `\{`, `\}`.
  - Raw strings: `r"no \escapes or {interp}"`.
- Character literals: `'a'`, `'\n'`, `'\''`.
- Numeric literals: decimal (`42`, `1_000_000`), hex (`0xFF`), binary (`0b1010`), float (`3.14`, `1.5e-3`). No implicit `Int`/`Float` coercion.

---

## 3. Formal Grammar (EBNF Summary)

```ebnf
Program      = { ImportDecl | TopDecl } EOF ;

ImportDecl   = "import" ModulePath [ "." "{" Ident { "," Ident } "}" | "as" Ident ] NEWLINE ;
ModulePath   = ( "std" | "." | ".." | Ident ) { "/" Ident } ;

TopDecl      = { DocComment } { Attr } [ "pub" ] ( FnDecl | TypeDecl | TraitDecl | ImplDecl | EffectDecl | LetDecl )
             | TestDecl ;

Attr         = "@" Ident [ "(" [ ArgList ] ")" ] NEWLINE ;

FnDecl       = "fn" Ident [ TypeParams ] "(" [ ParamList ] ")" [ "->" Type ] [ EffectClause ]
               { ContractClause }
               ( "=" Expr NEWLINE | ":" BlockOrExpr ) ;

EffectClause = "!" ( "{" [ EffectList [ "|" Ident ] ] "}" | EffectRef ) ;
ContractClause = ( "requires" | "ensures" ) Expr [ NEWLINE ] ;

TypeDecl     = "type" Ident [ TypeParams ]
               ( "=" "distinct" Type NEWLINE
               | "=" Type NEWLINE
               | ":" NEWLINE INDENT { FieldOrVariant } DEDENT ) ;
FieldOrVariant = { DocComment } ( LowerIdent ":" Type [ "=" Expr ] NEWLINE
                                | UpperIdent [ "(" [ VariantFields ] ")" ] NEWLINE ) ;

TraitDecl    = "trait" Ident [ TypeParams ] [ ":" SuperTraits ] ":" NEWLINE INDENT { FnDeclOrSig } DEDENT ;
ImplDecl     = "impl" [ TypeParams ] ( TypeRef "for" TypeRef | TypeRef ) ":" NEWLINE INDENT { FnDecl } DEDENT ;
EffectDecl   = "effect" Ident [ TypeParams ] ":" NEWLINE INDENT { FnSig } DEDENT ;
TestDecl     = "test" StringLit ":" Block ;

Block        = NEWLINE INDENT { Stmt } DEDENT ;
BlockOrExpr  = Block | Expr NEWLINE ;

Stmt         = "let" [ "mut" ] Pattern [ ":" Type ] "=" Expr NEWLINE
             | "for" Pattern "in" Expr ":" Block
             | "while" Expr ":" Block
             | "return" [ Expr ] NEWLINE
             | "break" [ Expr ] NEWLINE
             | "continue" NEWLINE
             | Ident AssignOp Expr NEWLINE
             | Expr NEWLINE ;

Expr         = PipeExpr ;
PipeExpr     = CoalesceExpr { "|>" CoalesceExpr } ;
CoalesceExpr = OrExpr [ "??" CoalesceExpr ] ;
OrExpr       = AndExpr { "||" AndExpr } ;
AndExpr      = CmpExpr { "&&" CmpExpr } ;
CmpExpr      = RangeExpr [ ( "==" | "!=" | "<" | "<=" | ">" | ">=" ) RangeExpr ] ;
RangeExpr    = AddExpr [ ( ".." | "..=" ) AddExpr ] ;
AddExpr      = MulExpr { ( "+" | "-" ) MulExpr } ;
MulExpr      = UnaryExpr { ( "*" | "/" | "%" ) UnaryExpr } ;
UnaryExpr    = ( "-" | "!" ) UnaryExpr | PostfixExpr ;
PostfixExpr  = Primary { "(" [ CallArgs ] ")" | "[" Expr "]" | "." Ident | "?" } ;

Primary      = Literal | Ident | "(" [ Expr { "," Expr } ] ")" | "[" [ ExprList ] "]"
             | "{" [ MapEntries ] "}" | LambdaExpr | IfExpr | MatchExpr | HandleExpr | ScopeExpr ;

LambdaExpr   = ( Ident | "(" [ ParamList ] ")" ) "=>" ( ":" Block | Expr ) ;
IfExpr       = "if" Expr ":" BlockOrInline { "else" "if" Expr ":" BlockOrInline } [ "else" ":" BlockOrInline ] ;
MatchExpr    = "match" Expr ":" NEWLINE INDENT { MatchArm } DEDENT ;
MatchArm     = Pattern [ "if" Expr ] ":" BlockOrExpr ;
HandleExpr   = "handle" Expr ":" NEWLINE INDENT { HandleArm } DEDENT ;
HandleArm    = ( "return" Ident | QualifiedOp "(" [ PatternList ] ")" ) "=>" ( Block | Expr NEWLINE ) ;
ScopeExpr    = "scope" Ident ":" Block ;
```

### Operator Precedence (lowest → highest)
1. `|>` (left-associative pipeline)
2. `??` (right-associative coalesce; RHS may be an expression or `return`/`break`/`continue`)
3. `||` (short-circuit logical OR)
4. `&&` (short-circuit logical AND)
5. `==`, `!=`, `<`, `<=`, `>`, `>=` (non-chaining)
6. `..`, `..=` (range construction)
7. `+`, `-`
8. `*`, `/`, `%`
9. Unary `-`, `!`
10. Postfix `.field`, `.method()`, `()`, `[]`, `?`

---

## 4. Type System & Effect Rows

### Primitive Types
`Int` (64-bit signed), `Float` (64-bit IEEE 754), `Bool`, `Char` (Unicode scalar), `String` (UTF-8), `Bytes`, `Unit` (`()`).

### Compound & User Types
- `List[T]`, `Map[K, V]`, `Set[T]`, `Chan[T]`, `Task[T]`
- Tuples `(A, B, ...)`
- Shorthand `T?` is syntax sugar for `Option[T]`
- `Option[T]`: `Some(T) | None`
- `Result[T, E]`: `Ok(T) | Err(E)`
- `distinct` newtypes: nominal wrapper with zero runtime overhead; constructed with `TypeName(val)` and matched with `TypeName(x)`
- Record types: constructed with `TypeName(field: val, ...)` (positional also allowed if all fields provided in order); immutable update via `TypeName(..base, field: new_val)`.

### Hindley-Milner Inference
Algorithm W with generalization levels and occurs check:
- All local bindings, lambdas, and helper functions are fully inferred.
- Explicit annotations are checked against inferred types and refine polymorphic signatures.
- Unresolved type variables are generalized at `let`/`fn` boundaries.

### Effect System (Set-Based Rémy Rows)
Every function type has the form `fn(T1, ..., Tn) -> R ! e`, where `e` is an effect row:
- Closed row: `{IO, Log}` or `{}` (pure)
- Open row: `{Log | r}` where `r` is a row variable
- Order and duplicates do not matter: `{Log, IO}` ≡ `{IO, Log}` ≡ `{Log, Log, IO}`.
- **Policy:** Private `fn`s infer their effect row automatically. `pub fn`s without `!` default to **pure (`! {}`)** so public APIs never hide side effects; if effects are used, the compiler emits the exact `! {...}` clause to add.
- Built-in ambient effects: `IO`, `Fs`, `Time`, `Rand`, `Env`, `Net`, `FFI`, `Panic`.
- Custom `effect Name[T]:` declarations can be performed via `Name.op(args)` and intercepted via `handle expr:`.
- `resume(val)` inside a handler arm resumes the delimited continuation up to the enclosing `handle`:
  - **Tail-resumptive handlers** compile to direct evidence-passing calls on the C99 backend.
  - **Aborting handlers** (never calling `resume`) compile to `setjmp`/`longjmp`.
  - **One-shot handlers** compile to `ucontext` fiber stacks on C99.
  - **Multi-shot handlers** (calling `resume` more than once) are supported natively in the Vela bytecode VM.

---

## 5. Structured Concurrency

```vela
scope s:
    let a = s.spawn(() => compute(1))
    let b = s.spawn(() => compute(2))
    a.join() + b.join()
```

- A `scope` cannot exit until all spawned tasks finish (or are cancelled).
- Capturing a `let mut` local variable inside `s.spawn(...)` is a compile-time error.
- Tasks communicate through immutable values and typed channels (`Chan[T]`).

---

## 6. Memory Model

- Logically pure value semantics; no `null`, no dangling pointers, no GC pauses in native builds.
- Native C99 backend (`vela build`):
  - Every heap object carries a reference count (non-atomic fast path for local values; atomic once shared across `spawn`).
  - Functional-But-In-Place (FBIP) reuse: operations like `list.push`, `map.insert`, and `string.concat` mutate backing storage in place when `rc == 1`.
- Foreign C functions (`@extern("c", "sym")`) are only callable from functions carrying `! FFI`.

---

## 7. Pattern Exhaustiveness

`match` expressions are verified via Maranget's usefulness matrix algorithm:
- Non-exhaustive matches are compile errors listing concrete missing patterns.
- Unreachable arms emit warnings.
- Guards (`if cond`) are treated as potentially false for exhaustiveness.

---

## 8. Contracts & Inline Tests

- `requires <Bool>` checks preconditions at function entry (with source span and failing expression).
- `ensures <Bool>` or `ensures r => <Bool>` checks postconditions before return.
- `--release` strips contract checks and `test` blocks.
- `test "name":` blocks live directly beside code and execute in parallel via `vela test`.
