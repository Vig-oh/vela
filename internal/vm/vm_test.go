package vm

import (
	"bytes"
	"encoding/gob"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"vela/internal/bytecode"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/std"
)

func runTestsInSource(t *testing.T, name, src string) {
	t.Helper()
	var bag diag.Bag
	prog := resolve.LoadSource(name, src, &bag)
	if bag.HasErrors() {
		t.Fatalf("resolve/parse errors in %s:\n%s", name, bag.RenderAll(false))
	}
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("typecheck errors in %s:\n%s", name, bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)
	if len(bc.Tests) == 0 {
		t.Fatalf("no tests found in %s", name)
	}
	for _, tc := range bc.Tests {
		var out bytes.Buffer
		v := New(bc, Options{Stdout: &out})
		if err := v.RunTest(tc); err != nil {
			t.Fatalf("test %q in %s failed: %v\nstdout:\n%s\nbytecode:\n%s", tc.Name, name, err, out.String(), bc.Disassemble())
		}
	}
}

func TestVMShowcase(t *testing.T) {
	src := `type UserId = distinct Int

type AppError:
    NotFound(id: UserId)
    InvalidAmount(amount: Int)

effect Log:
    fn info(msg: String) -> Unit

effect Store[K, V]:
    fn get(key: K) -> Option[V]
    fn put(key: K, val: V) -> Unit

@derive(Eq, Display, Debug)
type Order:
    id: Int
    total: Int
    paid: Bool

pub fn paid_revenue(orders: List[Order]) -> Int =
    orders
        |> filter(o => o.paid)
        |> map(o => o.total)
        |> sum

pub fn charge(id: UserId, amount: Int) -> Result[Int, AppError] ! {Store[UserId, Int], Log}
    requires amount > 0
    ensures r => match r:
        Ok(bal): bal >= 0
        Err(_): true
:
    let bal = Store.get(id) ?? return Err(AppError.NotFound(id))
    if amount > bal:
        return Err(AppError.InvalidAmount(amount))
    let next = bal - amount
    Store.put(id, next)
    Log.info("charged {amount} from user {id}")
    Ok(next)

test "charge updates balance and logs once":
    let mut logs: List[String] = []
    let mut db = {UserId(1): 100}
    let res = handle charge(UserId(1), 40):
        Store.get(k) => resume(db.get(k))
        Store.put(k, v) =>
            db = db.insert(k, v)
            resume(())
        Log.info(msg) =>
            logs = logs.push(msg)
            resume(())
    assert_eq(res, Ok(60))
    assert_eq(logs.len(), 1)
    assert_eq(logs[0], "charged 40 from user 1")
    assert_eq(paid_revenue([Order(id: 1, total: 20, paid: true), Order(id: 2, total: 99, paid: false), Order(id: 3, total: 35, paid: true)]), 55)
`
	runTestsInSource(t, "showcase.vela", src)
}

func TestVMMultiShotEffects(t *testing.T) {
	src := `effect Choose:
    fn flip() -> Bool

fn pick() -> Int ! Choose:
    let a = if Choose.flip(): 1 else: 0
    let b = if Choose.flip(): 10 else: 20
    a + b

test "multi-shot Choose explores all branches":
    let results = handle pick():
        Choose.flip() =>
            let left = resume(true)
            let right = resume(false)
            left.concat(right)
        return v => [v]
    assert_eq(results, [11, 21, 10, 20])
`
	runTestsInSource(t, "multishot.vela", src)
}

func TestVMAbortingEffect(t *testing.T) {
	src := `effect Abort:
    fn stop(msg: String) -> Int

fn work(x: Int) -> Int ! Abort:
    if x < 0:
        return Abort.stop("negative")
    x * 2

test "abort handler skips resume":
    let out = handle work(-5):
        Abort.stop(msg) => -999
    assert_eq(out, -999)
    let ok = handle work(21):
        Abort.stop(msg) => -999
    assert_eq(ok, 42)
`
	runTestsInSource(t, "abort.vela", src)
}

func TestVMStructuredConcurrency(t *testing.T) {
	src := `fn sq(x: Int) -> Int = x * x

test "scope spawn and chan":
    let ch = chan_new()
    let total = scope s:
        let a = s.spawn(() => sq(3))
        let b = s.spawn(() => sq(4))
        let c = s.spawn(() =>:
            ch.send(100)
            ch.recv().unwrap()
        )
        a.join() + b.join() + c.join()
    assert_eq(total, 125)
`
	runTestsInSource(t, "concurrency.vela", src)
}

func TestVMClosedChannelSemantics(t *testing.T) {
	src := `test "closed channel recv returns None and close is idempotent":
    let ch = chan_new()
    ch.send(7)
    ch.close()
    ch.close()
    assert_eq(ch.recv(), Some(7))
    assert_eq(ch.recv(), None)
    assert_eq(ch.try_recv(), None)
`
	runTestsInSource(t, "closed_chan.vela", src)

	sendSrc := `fn main():
    let ch = chan_new()
    ch.close()
    ch.send(1)
`
	var bag diag.Bag
	prog := resolve.LoadSource("send_closed.vela", sendSrc, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected errors:\n%s", bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)
	v := New(bc, Options{})
	_, err := v.RunMain()
	if err == nil || !strings.Contains(err.Error(), "send on closed channel") {
		t.Fatalf("expected send on closed channel error, got %v", err)
	}
}

func TestVMContractViolation(t *testing.T) {
	src := `pub fn pos(x: Int) -> Int
    requires x > 0
:
    x

fn main():
    let _ = pos(-1)
`
	var bag diag.Bag
	prog := resolve.LoadSource("contract.vela", src, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected errors:\n%s", bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)
	v := New(bc, Options{})
	_, err := v.RunMain()
	if err == nil || !strings.Contains(err.Error(), "requires contract failed") {
		t.Fatalf("expected requires contract failure, got %v", err)
	}
}

func TestVMAllStdlibTests(t *testing.T) {
	entries, err := fs.ReadDir(std.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".vela") {
			continue
		}
		data, err := fs.ReadFile(std.FS, ent.Name())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "test \"") {
			continue
		}
		t.Run(ent.Name(), func(t *testing.T) {
			runTestsInSource(t, "std/"+ent.Name(), string(data))
		})
	}
}

func TestVMFlatLocalsCapturedFlagAndGob(t *testing.T) {
	src := `fn pure_flat(n: Int) -> Int:
    let mut acc = 0
    for i in 0..n:
        acc += i
    acc

fn outer_captures() -> Int:
    let x = 10
    let mid = () =>:
        let y = 5
        let inner = () => x + y
        inner()
    mid()

fn only_forwards() -> Int:
    let x = 1
    let a = () =>:
        let b = () => x
        b()
    a()

fn test_handle_capture() -> Int:
    let z = 7
    handle 1:
        return v => v + z

fn main() -> Int:
    pure_flat(10) + outer_captures() + only_forwards() + test_handle_capture()
`
	var bag diag.Bag
	prog := resolve.LoadSource("captured.vela", src, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected errors:\n%s", bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)

	checkFlag := func(p *bytecode.Program, name string, want bool) {
		t.Helper()
		idx, ok := p.FnByName[name]
		if !ok {
			t.Fatalf("function %q not found", name)
		}
		if got := p.Fns[idx].HasCapturedLocals; got != want {
			t.Fatalf("%s.HasCapturedLocals = %v, want %v", name, got, want)
		}
	}
	checkFlag(bc, "pure_flat", false)
	checkFlag(bc, "outer_captures", true)
	checkFlag(bc, "only_forwards", true)
	checkFlag(bc, "test_handle_capture", true)

	// Confirm a forwarding lambda (Upvalues with IsLocal:true referencing parent) stays flat.
	foundForwarder := false
	for _, fn := range bc.Fns {
		if fn.Name == "$lambda" && len(fn.Upvalues) == 1 && fn.Upvalues[0].IsLocal && !fn.HasCapturedLocals {
			foundForwarder = true
		}
	}
	if !foundForwarder {
		t.Fatalf("expected forwarding lambda with IsLocal upvalue and HasCapturedLocals=false")
	}

	// Verify gob round-trip preserves HasCapturedLocals and executes identically.
	var buf bytes.Buffer
	if err := gobEncode(bc, &buf); err != nil {
		t.Fatalf("gob encode: %v", err)
	}
	decoded, err := gobDecode(&buf)
	if err != nil {
		t.Fatalf("gob decode: %v", err)
	}
	checkFlag(decoded, "pure_flat", false)
	checkFlag(decoded, "outer_captures", true)
	checkFlag(decoded, "only_forwards", true)
	checkFlag(decoded, "test_handle_capture", true)

	v := New(decoded, Options{})
	got, err := v.RunMain()
	if err != nil {
		t.Fatalf("RunMain failed: %v", err)
	}
	if got.Kind != KindInt || got.Int != 45+15+1+8 {
		t.Fatalf("got %s, want 69", got.Debug())
	}
	assertLocalsCleared(t, v)
}

func TestVMFlatLocalsMultiShotIsolation(t *testing.T) {
	src := `effect Choose:
    fn flip() -> Bool

effect Tag:
    fn get() -> Int

fn helper_flat() -> Int ! Choose:
    let mut count = 1
    if Choose.flip():
        count += 10
    else:
        count += 100
    if Choose.flip():
        count += 1
    else:
        count += 2
    count

fn mixed_frames() -> Int ! Choose:
    let base = 1000
    let call_mid = () =>:
        let mut local_mid = base
        let r = helper_flat()
        local_mid += r
        if Choose.flip():
            local_mid
        else:
            -local_mid
    call_mid()

fn nested_inner() -> Int ! {Choose, Tag}:
    let mut x = 1
    if Choose.flip():
        x += 10
    else:
        x += 20
    let t = Tag.get()
    x + t

fn nested_handlers() -> List[Int]:
    handle (handle nested_inner():
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]):
        Tag.get() =>
            let a = resume(100)
            let b = resume(200)
            a.concat(b)

test "multi-shot isolates flat locals across direct, mixed, and nested handlers":
    let direct = handle helper_flat():
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]
    assert_eq(direct, [12, 13, 102, 103])

    let mixed = handle mixed_frames():
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]
    assert_eq(mixed, [1012, -1012, 1013, -1013, 1102, -1102, 1103, -1103])

    assert_eq(nested_handlers(), [111, 121, 111, 221, 211, 121, 211, 221])
`
	runTestsInSource(t, "multishot_flat.vela", src)
}

func TestVMFlatLocalsSlabGrowthAndClearing(t *testing.T) {
	src := `effect Abort:
    fn stop() -> Int

fn sum_rec(n: Int, tag: String) -> Int:
    let local_str = tag + "_" + to_string(n)
    if n <= 0:
        local_str.len() * 0
    else:
        n + sum_rec(n - 1, tag)

fn early_return_in_handle() -> String:
    let keep = "inside_handle_outer"
    let r = handle (match true:
        true: return "inside_handle_outer"
        false: "normal"):
        Abort.stop() => "abort"
    keep + r

fn abort_helper(a: String, b: List[Int]) -> Int ! Abort:
    let c = a + to_string(b.len())
    let _ = Abort.stop()
    c.len()

fn abort_with_locals() -> Int:
    let a = "hello"
    let b = [1, 2, 3]
    handle abort_helper(a, b):
        Abort.stop() => 99

fn main() -> Int:
    let s = sum_rec(350, "x")
    let e = early_return_in_handle()
    let ab = abort_with_locals()
    s + e.len() + ab
`
	var bag diag.Bag
	prog := resolve.LoadSource("slab_gc.vela", src, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected errors:\n%s", bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)
	if idx, ok := bc.FnByName["early_return_in_handle"]; !ok || bc.Fns[idx].HasCapturedLocals {
		t.Fatalf("expected early_return_in_handle to stay flat (HasCapturedLocals=false)")
	}
	v := New(bc, Options{})
	if cap(v.frames) < 64 || cap(v.stack) < 256 || cap(v.locals) < 256 {
		t.Fatalf("expected pre-sized capacities, got frames=%d stack=%d locals=%d", cap(v.frames), cap(v.stack), cap(v.locals))
	}
	got, err := v.RunMain()
	if err != nil {
		t.Fatalf("RunMain failed: %v", err)
	}
	want := int64(350*351/2 + len("inside_handle_outer") + 99)
	if got.Kind != KindInt || got.Int != want {
		t.Fatalf("got %s, want %d", got.Debug(), want)
	}
	assertLocalsCleared(t, v)

	// Verify slab grew past initial 256 capacity.
	if cap(v.locals) <= 256 {
		t.Fatalf("expected v.locals to grow past 256, got cap=%d", cap(v.locals))
	}
}

func TestVMFlatLocalsImplicitReturnClears(t *testing.T) {
	fn := &bytecode.Function{
		Name:      "implicit",
		Arity:     1,
		NumLocals: 2,
		Code: []bytecode.Instr{
			{Op: bytecode.OpConst, A: 0},
			{Op: bytecode.OpSetLocal, A: 1},
		},
	}
	bc := &bytecode.Program{
		Consts: []bytecode.Const{{Kind: bytecode.ConstString, Str: "secret"}},
		Fns:    []*bytecode.Function{fn},
		MainFn: 0,
	}
	v := New(bc, Options{})
	got, err := v.callClosure(&Closure{Fn: fn}, []Value{StrVal("arg0")})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Kind != KindUnit {
		t.Fatalf("got %s, want ()", got.Debug())
	}
	assertLocalsCleared(t, v)
}

func TestVMFlatLocalsConcurrentRace(t *testing.T) {
	src := `fn fib(n: Int) -> Int:
    if n < 2: n else: fib(n - 1) + fib(n - 2)

test "concurrent flat frames":
    let total = scope s:
        let a = s.spawn(() => fib(14))
        let b = s.spawn(() => fib(14))
        let c = s.spawn(() => fib(14))
        let d = s.spawn(() => fib(14))
        a.join() + b.join() + c.join() + d.join()
    assert_eq(total, 377 * 4)
`
	runTestsInSource(t, "concurrent_flat.vela", src)
}

func gobEncode(p *bytecode.Program, buf *bytes.Buffer) error {
	return gob.NewEncoder(buf).Encode(p)
}

func gobDecode(buf *bytes.Buffer) (*bytecode.Program, error) {
	var p bytecode.Program
	if err := gob.NewDecoder(buf).Decode(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

func compileTestProg(t *testing.T, name, src string) *bytecode.Program {
	t.Helper()
	var bag diag.Bag
	prog := resolve.LoadSource(name, src, &bag)
	if bag.HasErrors() {
		t.Fatalf("resolve/parse errors in %s:\n%s", name, bag.RenderAll(false))
	}
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("typecheck errors in %s:\n%s", name, bag.RenderAll(false))
	}
	return bytecode.Compile(prog, checked, false)
}

func TestVMOuterEffectInsideResumedContinuation(t *testing.T) {
	t.Run("preserves_top_retarm_and_clears_stack", func(t *testing.T) {
		src := `effect Inner:
    fn flip() -> Bool

effect Outer:
    fn get() -> Int

effect Top:
    fn ping() -> Int

fn work() -> Int ! {Inner, Outer}:
    let mut x = 1
    if Inner.flip():
        x += 10
    else:
        x += 20
    x + Outer.get()

fn mid() -> Int ! Outer:
    handle work():
        Inner.flip() =>
            let a = resume(true)
            a + 100
        return v => v * 2

fn outer_fn() -> Int ! Top:
    handle mid():
        Outer.get() => resume(5)
        return v => v + 1000

fn main() -> Int:
    handle outer_fn():
        Top.ping() => resume(0)
        return v => v + 10000
`
		bc := compileTestProg(t, "top_retarm.vela", src)
		v := New(bc, Options{})
		got, err := v.RunMain()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Kind != KindInt || got.Int != 11132 {
			t.Fatalf("got %s, want 11132", got.Debug())
		}
		if len(v.stack) != 0 || len(v.handlers) != 0 {
			t.Fatalf("leaked VM state: stack=%d handlers=%d", len(v.stack), len(v.handlers))
		}
		assertLocalsCleared(t, v)
	})

	t.Run("nested_resumes_abort_to_outer_no_stack_leak", func(t *testing.T) {
		src := `effect E1:
    fn a() -> Int

effect E2:
    fn b() -> Int

effect Abort:
    fn stop(msg: String) -> Int

effect Wrap:
    fn noop() -> Int

fn work() -> Int ! {E1, E2, Abort}:
    let x = E1.a()
    let y = E2.b()
    Abort.stop("boom") + x + y

fn h2() -> Int ! {E1, Abort}:
    let s = "h2_secret"
    handle work():
        E2.b() =>
            let r = resume(20)
            r + s.len()

fn h1() -> Int ! Abort:
    let s = "h1_secret"
    handle h2():
        E1.a() =>
            let r = resume(10)
            r + s.len()

fn aborter() -> Int ! Wrap:
    let s = "aborter_secret"
    handle h1():
        Abort.stop(msg) => msg.len() + s.len()

fn main() -> Int:
    handle aborter():
        Wrap.noop() => resume(0)
        return v => v + 100
`
		bc := compileTestProg(t, "nested_resume_abort.vela", src)
		v := New(bc, Options{})
		got, err := v.RunMain()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := int64(len("boom") + len("aborter_secret") + 100)
		if got.Kind != KindInt || got.Int != want {
			t.Fatalf("got %s, want %d", got.Debug(), want)
		}
		if len(v.stack) != 0 || len(v.handlers) != 0 {
			t.Fatalf("leaked VM state: stack=%d handlers=%d", len(v.stack), len(v.handlers))
		}
		assertLocalsCleared(t, v)
	})
}

func TestVMFlatLocalsAdvancedEdges(t *testing.T) {
	t.Run("multishot_slab_growth_and_list_helpers", func(t *testing.T) {
		src := `effect Choose:
    fn flip() -> Bool

effect Step:
    fn pick() -> Int

fn grow(n: Int, tag: String) -> Int:
    let s = tag + "_" + to_string(n)
    if n <= 0: s.len() * 0 else: 1 + grow(n - 1, tag)

fn work_grow() -> Int ! Choose:
    let a = 10
    let b = "keep"
    let r = if Choose.flip(): grow(400, b) else: a + b.len()
    r + a + b.len()

fn work_three() -> Int ! Step:
    let mut x = 1
    let a = Step.pick()
    x += a
    let b = Step.pick()
    x * 10 + b

fn main() -> Int:
    let grown = handle work_grow():
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]
    assert_eq(grown, [414, 28])

    let xs = [1, 2]
    let mapped = handle xs.map(x => if Choose.flip(): x else: -x):
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]
    assert_eq(mapped, [[1, 2], [1, -2], [-1, 2], [-1, -2]])

    let ys = [1, 2, 3]
    let filt = handle ys.filter(x => Choose.flip()):
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]
    assert_eq(filt.len(), 8)

    let folded = handle ys.fold(0, (acc, x) => if Choose.flip(): acc + x else: acc - x):
        Choose.flip() =>
            let l = resume(true)
            let r = resume(false)
            l.concat(r)
        return v => [v]
    assert_eq(folded, [6, 0, 2, -4, 4, -2, 0, -6])

    let three = handle work_three():
        Step.pick() =>
            let r1 = resume(1)
            let r2 = resume(2)
            let r3 = resume(3)
            r1.concat(r2).concat(r3)
        return v => [v]
    assert_eq(three, [21, 22, 23, 31, 32, 33, 41, 42, 43])
    three.len()
`
		bc := compileTestProg(t, "adv_edges.vela", src)
		v := New(bc, Options{})
		got, err := v.RunMain()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Int != 9 {
			t.Fatalf("got %s, want 9", got.Debug())
		}
		if cap(v.locals) <= 256 {
			t.Fatalf("expected v.locals to grow past 256, got cap=%d", cap(v.locals))
		}
		assertLocalsCleared(t, v)
	})

	t.Run("retarm_outer_effect_lambda_resume_and_nested_retfn", func(t *testing.T) {
		src := `effect Inner:
    fn noop() -> Int

effect Outer:
    fn add(n: Int) -> Int

effect Choose:
    fn flip() -> Bool

effect Abort:
    fn stop() -> String

fn work_ret() -> Int ! {Inner, Outer}:
    let a = 10
    a + Inner.noop()

fn mid_ret() -> Int ! Outer:
    let b = 5
    handle work_ret():
        Inner.noop() => resume(2)
        return v => v + Outer.add(b)

fn work_lam() -> Int ! Choose:
    let mut x = 1
    if Choose.flip():
        x += 10
    else:
        x += 20
    x

fn nested_retfn() -> String:
    let a = "flat_a"
    handle (match true:
        true:
            let b = "cap_b"
            let g = () => b
            handle (match true:
                true: return a + "_" + g()
                false: "x"):
                Abort.stop() => "inner"
        false: "y"):
        Abort.stop() => "outer"

fn main() -> Int:
    let ret_out = handle mid_ret():
        Outer.add(n) =>
            let x = resume(n * 10)
            let y = resume(n * 100)
            x.concat(y)
        return v => [v]
    assert_eq(ret_out, [62, 512])

    let lam_out = handle work_lam():
        Choose.flip() =>
            let run = b => resume(b)
            run(true).concat(run(false))
        return v => [v]
    assert_eq(lam_out, [11, 21])

    let s = nested_retfn()
    assert_eq(s, "flat_a_cap_b")
    s.len()
`
		bc := compileTestProg(t, "adv_edges2.vela", src)
		v := New(bc, Options{})
		got, err := v.RunMain()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Int != int64(len("flat_a_cap_b")) {
			t.Fatalf("got %s, want %d", got.Debug(), len("flat_a_cap_b"))
		}
		assertLocalsCleared(t, v)
	})

	t.Run("captured_zero_locals_and_implicit_resume_return", func(t *testing.T) {
		effectZero := &bytecode.Function{
			Name:              "eff_zero",
			HasCapturedLocals: true,
			NumLocals:         0,
			Code: []bytecode.Instr{
				{Op: bytecode.OpPerform, A: 0, B: 0},
				{Op: bytecode.OpReturn},
			},
		}
		effectImp := &bytecode.Function{
			Name:      "eff_imp",
			NumLocals: 2,
			Code: []bytecode.Instr{
				{Op: bytecode.OpConst, A: 1},
				{Op: bytecode.OpSetLocal, A: 0},
				{Op: bytecode.OpPerform, A: 0, B: 0},
				{Op: bytecode.OpSetLocal, A: 1},
			},
		}
		armFn := &bytecode.Function{
			Name:      "arm",
			Arity:     1,
			NumLocals: 1,
			Code: []bytecode.Instr{
				{Op: bytecode.OpConst, A: 1},
				{Op: bytecode.OpGetLocal, A: 0},
				{Op: bytecode.OpCall, A: 1},
				{Op: bytecode.OpPop},
				{Op: bytecode.OpConst, A: 2},
				{Op: bytecode.OpGetLocal, A: 0},
				{Op: bytecode.OpCall, A: 1},
				{Op: bytecode.OpReturn},
			},
		}
		runCase := func(effFn *bytecode.Function, wantKind Kind, wantStr string) {
			mainFn := &bytecode.Function{
				Name:      "main",
				NumLocals: 0,
				Code: []bytecode.Instr{
					{Op: bytecode.OpClosure, A: 0},
					{Op: bytecode.OpConst, A: 0},
					{Op: bytecode.OpClosure, A: 1},
					{Op: bytecode.OpPushHandle, A: 1, B: 0},
					{Op: bytecode.OpReturn},
				},
			}
			bc := &bytecode.Program{
				Consts: []bytecode.Const{
					{Kind: bytecode.ConstString, Str: "E.op"},
					{Kind: bytecode.ConstString, Str: "secret_a"},
					{Kind: bytecode.ConstString, Str: "secret_b"},
				},
				Fns:    []*bytecode.Function{effFn, armFn, mainFn},
				MainFn: 2,
			}
			v := New(bc, Options{})
			got, err := v.RunMain()
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", effFn.Name, err)
			}
			if got.Kind != wantKind || got.Str != wantStr {
				t.Fatalf("%s: got %s, want kind=%v str=%q", effFn.Name, got.Debug(), wantKind, wantStr)
			}
			assertLocalsCleared(t, v)
		}
		runCase(effectZero, KindString, "secret_b")
		runCase(effectImp, KindUnit, "")
	})
}

func assertLocalsCleared(t *testing.T, v *VM) {
	t.Helper()
	if len(v.locals) != 0 {
		t.Fatalf("expected len(v.locals)==0 after return, got %d", len(v.locals))
	}
	full := v.locals[:cap(v.locals)]
	for i, slot := range full {
		if !reflect.ValueOf(slot).IsZero() {
			t.Fatalf("v.locals[%d] not cleared: %+v", i, slot)
		}
	}
}
