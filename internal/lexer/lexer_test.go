package lexer

import (
	"testing"

	"vela/internal/diag"
	"vela/internal/span"
	"vela/internal/token"
)

func TestLexerIndentAndInterp(t *testing.T) {
	src := `/// Greeting
fn greet(name: String) -> String:
    let msg = "hello {name}!"
    msg
`
	var bag diag.Bag
	res := Tokenize(span.NewFile("test.vela", src), &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected lexer errors:\n%s", bag.RenderAll(false))
	}
	if len(res.Comments) != 1 || !res.Comments[0].Doc {
		t.Fatalf("expected 1 doc comment, got %+v", res.Comments)
	}
	want := []token.Kind{
		token.Fn, token.Ident, token.LParen, token.Ident, token.Colon, token.Ident, token.RParen,
		token.Arrow, token.Ident, token.Colon, token.Newline,
		token.Indent,
		token.Let, token.Ident, token.Eq, token.StrStart, token.Ident, token.StrEnd, token.Newline,
		token.Ident, token.Newline,
		token.Dedent,
		token.EOF,
	}
	if len(res.Tokens) != len(want) {
		t.Fatalf("token count mismatch: got %d, want %d\ntokens: %+v", len(res.Tokens), len(want), res.Tokens)
	}
	for i, w := range want {
		if res.Tokens[i].Kind != w {
			t.Errorf("token[%d]: got %s (%q), want %s", i, res.Tokens[i].Kind, res.Tokens[i].Raw, w)
		}
	}
}

func TestLexerNestedBlockInsideParen(t *testing.T) {
	src := `let xs = items |> map(x =>:
    let y = x * 2
    y + 1
)
`
	var bag diag.Bag
	res := Tokenize(span.NewFile("block.vela", src), &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected lexer errors:\n%s", bag.RenderAll(false))
	}
	hasIndent, hasDedent := false, false
	for _, tk := range res.Tokens {
		if tk.Kind == token.Indent {
			hasIndent = true
		}
		if tk.Kind == token.Dedent {
			hasDedent = true
		}
	}
	if !hasIndent || !hasDedent {
		t.Fatalf("expected both Indent and Dedent inside =>: paren block; tokens=%+v", res.Tokens)
	}
}

func TestLexerRangesAndMethodOnInt(t *testing.T) {
	src := "1..10\n1..=5\n42.display()\n"
	var bag diag.Bag
	res := Tokenize(span.NewFile("num.vela", src), &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected lexer errors:\n%s", bag.RenderAll(false))
	}
	want := []token.Kind{
		token.Int, token.DotDot, token.Int, token.Newline,
		token.Int, token.DotDotEq, token.Int, token.Newline,
		token.Int, token.Dot, token.Ident, token.LParen, token.RParen, token.Newline,
		token.EOF,
	}
	if len(res.Tokens) != len(want) {
		t.Fatalf("got %d tokens, want %d: %+v", len(res.Tokens), len(want), res.Tokens)
	}
	for i, w := range want {
		if res.Tokens[i].Kind != w {
			t.Errorf("tok[%d] = %s, want %s", i, res.Tokens[i].Kind, w)
		}
	}
}

func TestLexerUTF8AndEdgeCases(t *testing.T) {
	var bag diag.Bag
	res := Tokenize(span.NewFile("utf8.vela", "let čćđšž = 1\nčćđšž %= 2\n"), &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected errors for UTF-8 ident and %%=:\n%s", bag.RenderAll(false))
	}
	foundPctEq := false
	foundUTF8 := false
	for _, tk := range res.Tokens {
		if tk.Kind == token.Ident && tk.Raw == "čćđšž" {
			foundUTF8 = true
		}
		if tk.Kind == token.PercentEq {
			foundPctEq = true
		}
	}
	if !foundUTF8 || !foundPctEq {
		t.Fatalf("expected UTF-8 ident and PercentEq token; got %+v", res.Tokens)
	}

	var parenBag diag.Bag
	Tokenize(span.NewFile("unclosed.vela", "foo(1, 2\n"), &parenBag)
	if !parenBag.HasErrors() {
		t.Fatal("expected error for unclosed '('")
	}

	var expBag diag.Bag
	Tokenize(span.NewFile("badexp.vela", "let x = 1e+\n"), &expBag)
	if !expBag.HasErrors() {
		t.Fatal("expected error for exponent with no digits '1e+'")
	}
}
