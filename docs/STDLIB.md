# Vela Standard Library Reference

Generated directly with `vela doc` from the 15 embedded modules in [`std/`](../std/).

All modules are embedded directly into the `vela` binary via `//go:embed`, so imports like `import std/json` work from any directory. `std/prelude` is auto-imported into every Vela file.

## Modules

- [`std/prelude.vela`](#module-stdpreludevela)
- [`std/list.vela`](#module-stdlistvela)
- [`std/map.vela`](#module-stdmapvela)
- [`std/set.vela`](#module-stdsetvela)
- [`std/string.vela`](#module-stdstringvela)
- [`std/math.vela`](#module-stdmathvela)
- [`std/iter.vela`](#module-stditervela)
- [`std/json.vela`](#module-stdjsonvela)
- [`std/io.vela`](#module-stdiovela)
- [`std/fs.vela`](#module-stdfsvela)
- [`std/time.vela`](#module-stdtimevela)
- [`std/rand.vela`](#module-stdrandvela)
- [`std/env.vela`](#module-stdenvvela)
- [`std/args.vela`](#module-stdargsvela)
- [`std/test.vela`](#module-stdtestvela)

---

## Module `std/prelude.vela`

### Types

#### `type Option`

Optional value representing presence (`Some`) or absence (`None`).

```vela
type Option:
    Some(T)
    None
```

#### `type Result`

Result value representing success (`Ok`) or typed failure (`Err`).

```vela
type Result:
    Ok(T)
    Err(E)
```

#### `type Ordering`

Ordering relation returned by `Ord.cmp`.

```vela
type Ordering:
    Less
    Equal
    Greater
```

### Effects

#### `effect IO`

Console I/O capability effect.

```vela
effect IO:
    fn print(s: String) -> Unit
    fn println(s: String) -> Unit
    fn read_line() -> String
```

#### `effect Fs`

Filesystem capability effect.

```vela
effect Fs:
    fn read_text(path: String) -> Result[String, String]
    fn write_text(path: String, data: String) -> Result[Unit, String]
    fn exists(path: String) -> Bool
```

#### `effect Clock`

Clock / time capability effect.

```vela
effect Clock:
    fn now_ms() -> Int
    fn sleep_ms(ms: Int) -> Unit
```

#### `effect Rand`

Randomness capability effect.

```vela
effect Rand:
    fn int(max: Int) -> Int
```

#### `effect Env`

Environment / CLI args capability effect.

```vela
effect Env:
    fn get(key: String) -> Option[String]
    fn args() -> List[String]
```

### Traits

#### `trait Display`

Human-readable string formatting.

#### `trait Debug`

Developer-oriented debug formatting.

#### `trait Eq`

Structural equality.

#### `trait Ord`

Total ordering.

#### `trait Hash`

Hashing for maps and sets.

### Functions

#### `is_some`

```vela
pub fn is_some[T](opt: Option[T]) -> Bool
```

Returns true if the option holds a value.

#### `is_none`

```vela
pub fn is_none[T](opt: Option[T]) -> Bool
```

Returns true if the option is `None`.

#### `unwrap_or`

```vela
pub fn unwrap_or[T](opt: Option[T], fallback: T) -> T
```

Unwraps an `Option` or returns the supplied fallback value.

#### `opt_map`

```vela
pub fn opt_map[T, U, e](opt: Option[T], f: fn(T) -> U) -> Option[U] ! e
```

Transforms the value inside `Some` if present.

#### `res_map`

```vela
pub fn res_map[T, U, E, e](res: Result[T, E], f: fn(T) -> U) -> Result[U, E] ! e
```

Transforms the value inside `Ok` if successful.

#### `min_int`

```vela
pub fn min_int(a: Int, b: Int) -> Int
```

Returns the smaller of two integers.

#### `max_int`

```vela
pub fn max_int(a: Int, b: Int) -> Int
```

Returns the larger of two integers.

#### `clamp`

```vela
pub fn clamp(x: Int, lo: Int, hi: Int) -> Int
```

Clamps an integer to the inclusive range `[lo, hi]`.

---

## Module `std/list.vela`

### Functions

#### `map`

```vela
pub fn map[A, B, e](xs: List[A], f: fn(A) -> B) -> List[B] ! e
```

Maps each element through `f`, preserving `f`'s effect row.

#### `filter`

```vela
pub fn filter[A, e](xs: List[A], pred: fn(A) -> Bool) -> List[A] ! e
```

Keeps only elements satisfying `pred`, preserving `pred`'s effect row.

#### `fold`

```vela
pub fn fold[A, B, e](xs: List[A], init: B, f: fn(B, A) -> B) -> B ! e
```

Folds a list left-to-right starting from `init`.

#### `sum`

```vela
pub fn sum(xs: List[Int]) -> Int
```

Returns the sum of all integers in `xs`.

#### `find`

```vela
pub fn find[A, e](xs: List[A], pred: fn(A) -> Bool) -> Option[A] ! e
```

Returns the first element matching `pred`, or `None`.

#### `any`

```vela
pub fn any[A, e](xs: List[A], pred: fn(A) -> Bool) -> Bool ! e
```

Returns true if any element satisfies `pred`.

#### `all`

```vela
pub fn all[A, e](xs: List[A], pred: fn(A) -> Bool) -> Bool ! e
```

Returns true if every element satisfies `pred`.

#### `reverse`

```vela
pub fn reverse[A](xs: List[A]) -> List[A]
```

Reverses a list without mutating the original.

#### `first`

```vela
pub fn first[A](xs: List[A]) -> Option[A]
```

Returns the first element or `None` if empty.

#### `flatten`

```vela
pub fn flatten[A](xss: List[List[A]]) -> List[A]
```

Flattens a list of lists one level deep.

---

## Module `std/map.vela`

### Functions

#### `get_or`

```vela
pub fn get_or[K, V](m: Map[K, V], key: K, fallback: V) -> V
```

Returns the value for `key`, or `fallback` if absent.

#### `has`

```vela
pub fn has[K, V](m: Map[K, V], key: K) -> Bool
```

Returns true if `key` exists in `m`.

#### `bump`

```vela
pub fn bump[K](m: Map[K, Int], key: K, delta: Int) -> Map[K, Int]
```

Increments an integer counter stored under `key`.

---

## Module `std/set.vela`

### Functions

#### `unique`

```vela
pub fn unique[T](xs: List[T]) -> List[T]
```

Converts a list into a deduplicated list preserving first-seen order.

---

## Module `std/string.vela`

### Functions

#### `is_empty`

```vela
pub fn is_empty(s: String) -> Bool
```

Returns true if `s` is empty.

#### `repeat`

```vela
pub fn repeat(s: String, n: Int) -> String
```

Repeats `s` `n` times.

#### `join`

```vela
pub fn join(parts: List[String], sep: String) -> String
```

Joins a list of strings with `sep`.

#### `split`

```vela
pub fn split(s: String, sep: String) -> List[String]
```

Splits `s` on single-character or substring separator `sep`.

#### `trim`

```vela
pub fn trim(s: String) -> String
```

Trims leading and trailing ASCII whitespace.

#### `lower`

```vela
pub fn lower(s: String) -> String
```

Converts ASCII letters to lowercase.

#### `upper`

```vela
pub fn upper(s: String) -> String
```

Converts ASCII letters to uppercase.

---

## Module `std/math.vela`

### Functions

#### `abs`

```vela
pub fn abs(x: Int) -> Int
```

Returns the absolute value of an integer.

#### `pow_int`

```vela
pub fn pow_int(base: Int, exp: Int) -> Int
```

Raises integer `base` to non-negative exponent `exp`.

#### `gcd`

```vela
pub fn gcd(a: Int, b: Int) -> Int
```

Computes greatest common divisor via Euclid's algorithm.

#### `is_prime`

```vela
pub fn is_prime(n: Int) -> Bool
```

Returns true if `n` is a prime integer.

---

## Module `std/iter.vela`

### Functions

#### `times`

```vela
pub fn times[A, e](n: Int, f: fn(Int) -> A) -> List[A] ! e
```

Calls `f(i)` for each integer `i` in `0..n` and collects the results.

#### `zip`

```vela
pub fn zip[A, B](xs: List[A], ys: List[B]) -> List[(A, B)]
```

Zips two lists into pairs up to the shorter length.

---

## Module `std/json.vela`

### Types

#### `type Json`

Represents any valid JSON value.

```vela
type Json:
    Null
    Bool(Bool)
    Num(Float)
    Str(String)
    Arr(List[Json])
    Obj(Map[String, Json])
```

### Functions

#### `parse`

```vela
pub fn parse(src: String) -> Result[Json, String]
```

Parses a JSON document string into a typed `Json` value.

#### `stringify`

```vela
pub fn stringify(val: Json) -> String
```

Serializes a `Json` value to a compact JSON string.

---

## Module `std/io.vela`

### Functions

#### `write_line`

```vela
pub fn write_line(s: String) -> Unit ! IO
```

Writes text followed by newline via the `IO` effect.

#### `write`

```vela
pub fn write(s: String) -> Unit ! IO
```

Writes text without newline via the `IO` effect.

#### `read_line`

```vela
pub fn read_line() -> String ! IO
```

Reads a single line from standard input via the `IO` effect.

---

## Module `std/fs.vela`

### Functions

#### `read_text`

```vela
pub fn read_text(path: String) -> Result[String, String] ! Fs
```

Reads an entire UTF-8 text file via `Fs`.

#### `write_text`

```vela
pub fn write_text(path: String, data: String) -> Result[Unit, String] ! Fs
```

Writes UTF-8 text to `path` via `Fs`.

#### `exists`

```vela
pub fn exists(path: String) -> Bool ! Fs
```

Returns true if `path` exists via `Fs`.

---

## Module `std/time.vela`

### Functions

#### `now_ms`

```vela
pub fn now_ms() -> Int ! Clock
```

Returns current Unix time in milliseconds.

#### `sleep_ms`

```vela
pub fn sleep_ms(ms: Int) -> Unit ! Clock
```

Suspends the current task for `ms` milliseconds.

---

## Module `std/rand.vela`

### Functions

#### `int`

```vela
pub fn int(max: Int) -> Int ! Rand
```

Returns a pseudo-random integer in `[0, max)`.

#### `lcg_next`

```vela
pub fn lcg_next(seed: Int) -> Int
```

Returns a deterministic LCG next seed (pure, great for reproducible property checks).

---

## Module `std/env.vela`

### Functions

#### `get`

```vela
pub fn get(key: String) -> Option[String] ! Env
```

Reads an environment variable by key.

#### `get_or`

```vela
pub fn get_or(key: String, fallback: String) -> String ! Env
```

Reads an environment variable or returns `fallback`.

---

## Module `std/args.vela`

### Functions

#### `all`

```vela
pub fn all() -> List[String] ! Env
```

Returns the process CLI arguments (excluding the program binary path).

---

## Module `std/test.vela`

### Functions

#### `forall_int`

```vela
pub fn forall_int(trials: Int, max: Int, prop: fn(Int) -> Bool) -> Unit
```

Runs `prop` for `trials` pseudo-random integers drawn from a fixed seed.

