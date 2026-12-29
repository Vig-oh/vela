package fmt

import (
	"io/fs"
	"strings"
	"testing"

	"vela/std"
)

func TestFmtIdempotentOnStdlib(t *testing.T) {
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
		first, bag1 := Format(ent.Name(), string(data))
		if bag1.HasErrors() {
			t.Fatalf("%s parse error:\n%s", ent.Name(), bag1.RenderAll(false))
		}
		second, bag2 := Format(ent.Name(), first)
		if bag2.HasErrors() {
			t.Fatalf("%s formatted output failed re-parse:\n%s\noutput:\n%s", ent.Name(), bag2.RenderAll(false), first)
		}
		if first != second {
			t.Errorf("%s formatter is not idempotent!\n--- FIRST ---\n%s\n--- SECOND ---\n%s", ent.Name(), first, second)
		}
	}
}

func TestFmtPreservesPrecedenceParens(t *testing.T) {
	src := `fn f(a: Int, b: Int, c: Int) -> Int:
    let x = (a + b) * c
    let y = a - (b + c)
    x + y
`
	got, bag := Format("prec.vela", src)
	if bag.HasErrors() {
		t.Fatalf("unexpected parse error:\n%s", bag.RenderAll(false))
	}
	if !strings.Contains(got, "(a + b) * c") {
		t.Errorf("lost parens in (a + b) * c:\n%s", got)
	}
	if !strings.Contains(got, "a - (b + c)") {
		t.Errorf("lost parens in a - (b + c):\n%s", got)
	}
}

func TestFmtPreservesCommentsAndContracts(t *testing.T) {
	src := `/// Module header

type Pair:
    // first field
    a: Int  // inline
    b: Int

fn f(x: Int) -> Int
    requires x > 0
= x + 1

fn g(x: Option[Int]) -> Int:
    match x:
        // matched some
        Some(v): v  // keep inline
        None: 0
`
	got, bag := Format("comments.vela", src)
	if bag.HasErrors() {
		t.Fatalf("unexpected parse error:\n%s", bag.RenderAll(false))
	}
	for _, want := range []string{"/// Module header", "// first field", "// inline", "// matched some", "// keep inline", "requires x > 0\n = x + 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted output missing %q:\n%s", want, got)
		}
	}
}
