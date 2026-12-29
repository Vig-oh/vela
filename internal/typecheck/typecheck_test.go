package typecheck

import (
	"io/fs"
	"strings"
	"testing"

	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/std"
)

func checkSource(src string) *diag.Bag {
	var bag diag.Bag
	prog := resolve.LoadSource("test.vela", src, &bag)
	if !bag.HasErrors() {
		Check(prog, &bag)
	}
	return &bag
}

func TestTypecheckShowcase(t *testing.T) {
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
`
	bag := checkSource(src)
	if bag.HasErrors() {
		t.Fatalf("unexpected type errors:\n%s", bag.RenderAll(false))
	}
}

func TestPubFnPurityError(t *testing.T) {
	src := `effect Log:
    fn info(msg: String) -> Unit

pub fn noisy() -> Unit:
    Log.info("hi")
`
	bag := checkSource(src)
	if !bag.HasErrors() {
		t.Fatal("expected E0310 error for unannotated effectful pub fn")
	}
	out := bag.RenderAll(false)
	if !strings.Contains(out, "E0310") || !strings.Contains(out, "! Log") {
		t.Fatalf("expected E0310 with '! Log' hint, got:\n%s", out)
	}
}

func TestExhaustiveMatchError(t *testing.T) {
	src := `type Color:
    Red
    Green
    Blue

pub fn name(c: Color) -> String = match c:
    Red: "red"
    Green: "green"
`
	bag := checkSource(src)
	if !bag.HasErrors() {
		t.Fatal("expected E0320 non-exhaustive match error")
	}
	out := bag.RenderAll(false)
	if !strings.Contains(out, "E0320") || !strings.Contains(out, "Blue") {
		t.Fatalf("expected E0320 mentioning Blue, got:\n%s", out)
	}
}

func TestSpawnMutableCaptureError(t *testing.T) {
	src := `pub fn bad() -> Int:
    let mut total = 0
    scope s:
        let t = s.spawn(() =>:
            total += 1
        )
        t.join()
    total
`
	bag := checkSource(src)
	if !bag.HasErrors() {
		t.Fatal("expected E0330 mutable capture error inside spawn")
	}
	out := bag.RenderAll(false)
	if !strings.Contains(out, "E0330") {
		t.Fatalf("expected E0330, got:\n%s", out)
	}
}

func TestAllStdlibTypechecks(t *testing.T) {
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
		var bag diag.Bag
		prog := resolve.LoadSource("std/"+ent.Name(), string(data), &bag)
		if !bag.HasErrors() {
			Check(prog, &bag)
		}
		if bag.HasErrors() {
			t.Errorf("std/%s failed typecheck:\n%s", ent.Name(), bag.RenderAll(false))
		}
	}
}

func TestPartialEffectHandlerRejected(t *testing.T) {
	src := `effect Store[K, V]:
    fn get(k: K) -> Option[V]
    fn put(k: K, v: V) -> Unit

pub fn partial() -> Option[Int]:
    handle (do_store()):
        Store.get(k) => resume(Some(1))

fn do_store() -> Option[Int] ! Store[String, Int]:
    Store.put("a", 1)
    Store.get("a")
`
	bag := checkSource(src)
	if !bag.HasErrors() {
		t.Fatal("expected E0310 error because Store.put is unhandled")
	}
	if !strings.Contains(bag.RenderAll(false), "E0310") {
		t.Fatalf("expected E0310, got:\n%s", bag.RenderAll(false))
	}
}

func TestGenericRecordFieldSubstitution(t *testing.T) {
	src := `type Box[T]:
    val: T

pub fn demo() -> (Int, String):
    let bi = Box(val: 1)
    let bs = Box(val: "hi")
    (bi.val + 2, bs.val + "!")
`
	bag := checkSource(src)
	if bag.HasErrors() {
		t.Fatalf("unexpected type errors:\n%s", bag.RenderAll(false))
	}
}

func TestCompoundAssignNonNumericRejected(t *testing.T) {
	src := `pub fn bad() -> Bool:
    let mut b = true
    b += false
    b
`
	bag := checkSource(src)
	if !bag.HasErrors() || !strings.Contains(bag.RenderAll(false), "E0301") {
		t.Fatalf("expected E0301 for Bool += Bool, got:\n%s", bag.RenderAll(false))
	}
}

func TestParameterizedEffectArgsDistinct(t *testing.T) {
	src := `effect State[T]:
    fn get() -> T

pub fn wrong() -> Int:
    handle (use_str()):
        State.get() => resume(1)

fn use_str() -> Int ! State[String]:
    let s: String = State.get()
    s.len()
`
	bag := checkSource(src)
	if !bag.HasErrors() {
		t.Fatal("expected error when handling State[String] with State[Int]")
	}
}
