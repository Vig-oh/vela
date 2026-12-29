package vm

import (
	"bytes"
	"io/fs"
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
