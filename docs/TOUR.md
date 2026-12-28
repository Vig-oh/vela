# A Quick Tour of Vela

Welcome to **Vela** (`.vela`) — designed to read like clear prose while letting the compiler guard your invariants.

## 1. Hello World

```vela
fn main():
    println("Hello, world!")
```

Run it on the VM or compile straight to a native executable:

```bash
vela run hello.vela
vela build hello.vela -o hello --release && ./hello
```

## 2. Functions, Pipelines, and Immutability

```vela
import std/list.{map, filter, sum}

pub fn paid_total(amounts: List[Int]) -> Int =
    amounts
        |> filter(x => x > 0)
        |> map(x => x * 2)
        |> sum
```

- Immutable by default (`let x = 1`); opt into local mutability with `let mut x = 1`.
- No semicolons, no brace clutter, no `null`, no exceptions, no implicit `Int`/`Float` coercion.

## 3. Loops & Timers

```vela
// For loop over exclusive (0..5) or inclusive (0..=5) ranges, lists, or strings
for i in 0..5:
    println(i)

// While loop with local mutability and Stopwatch via built-in Clock effect
fn main():
    let start = Clock.now_ms()
    let mut i = 0
    while i < 1000:
        i += 1
    let elapsed_s = int_to_float(Clock.now_ms() - start) / 1000.0
    println("Done in {elapsed_s}s")
```

## 4. Sum Types, Records, and Exhaustive Matching

```vela
type UserId = distinct Int

type Shape:
    Circle(radius: Float)
    Rect(width: Float, height: Float)
    Point

pub fn describe(s: Shape) -> String = match s:
    Circle(radius: r): "circle r={r}"
    Rect(width: w, height: h): "rect {w}x{h}"
    Point: "point"
```

Miss a variant and Vela fails at compile time with the exact missing pattern!

## 5. First-Class Algebraic Effects (`! {Eff}`)

Private functions infer effects automatically; `pub fn` defaults to **pure** unless you declare `! {Eff1, Eff2}`:

```vela
effect Log:
    fn info(msg: String) -> Unit

pub fn greet(name: String) -> String ! Log:
    Log.info("greeting {name}")
    "Hello, {name}!"

test "greet logs cleanly":
    let mut logs: List[String] = []
    let out = handle greet("Ada"):
        Log.info(msg) =>
            logs = logs.push(msg)
            resume(())
    assert_eq(out, "Hello, Ada!")
    assert_eq(logs, ["greeting Ada"])
```

On the Vela VM (`vela run`), handlers can call `resume` **multiple times** for backtracking and search — see [`examples/backtrack_nqueens.vela`](../examples/backtrack_nqueens.vela)!

## 6. Fearless Structured Concurrency

```vela
let total = scope s:
    let a = s.spawn(() => compute(1))
    let b = s.spawn(() => compute(2))
    a.join() + b.join()
```

No `async`/`await` coloring, no leaked tasks, and mutating an outer `let mut` inside `s.spawn(...)` is a compile-time error.

## 7. Next Steps
- [Language Specification (`docs/SPEC.md`)](SPEC.md)
- [Architecture Overview (`docs/ARCHITECTURE.md`)](ARCHITECTURE.md)
- [Standard Library Reference (`docs/STDLIB.md`)](STDLIB.md)
- [CLI & VS Code Setup (`docs/CLI_AND_EDITOR.md`)](CLI_AND_EDITOR.md)
