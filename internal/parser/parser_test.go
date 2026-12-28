package parser

import (
	"testing"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/span"
)

func TestParseShowcase(t *testing.T) {
	src := `/// Domain IDs are distinct types so you can never swap a user ID for an order ID.
type UserId = distinct Int

type AppError:
    NotFound(id: UserId)
    InvalidAmount(amount: Int)

/// Custom algebraic effects double as capabilities and mockable interfaces.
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

/// Pure by default — no '!' means zero hidden I/O, state, or randomness.
pub fn paid_revenue(orders: List[Order]) -> Int =
    orders
        |> filter(o => o.paid)
        |> map(o => o.total)
        |> sum

/// Explicit effect row in the signature; contracts checked in debug/test builds.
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
	var bag diag.Bag
	f := Parse(span.NewFile("showcase.vela", src), &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected parse errors:\n%s", bag.RenderAll(false))
	}
	if len(f.Decls) != 8 {
		t.Fatalf("expected 8 decls, got %d", len(f.Decls))
	}
	charge, ok := f.Decls[6].(*ast.FnDecl)
	if !ok || charge.Name != "charge" {
		t.Fatalf("expected decl[6] to be fn charge, got %T", f.Decls[6])
	}
	if len(charge.Contracts) != 2 {
		t.Fatalf("expected 2 contracts on charge, got %d", len(charge.Contracts))
	}
	if charge.Effects == nil || len(charge.Effects.Effects) != 2 {
		t.Fatalf("expected 2 effects on charge, got %+v", charge.Effects)
	}
}

func TestParseMultiLinePipe(t *testing.T) {
	// Verify leading `|>`, `->`, etc. after newline works cleanly or wait: let's check our showcase above!
	src := `fn f(xs: List[Int]) -> Int =
    xs
        |> map(x => x * 2)
        |> sum
`
	var bag diag.Bag
	_ = Parse(span.NewFile("pipe.vela", src), &bag)
	if bag.HasErrors() {
		t.Logf("Note: multiline pipe error (will inspect):\n%s", bag.RenderAll(false))
		t.Fail()
	}
}
