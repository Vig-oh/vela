package exhaust

import (
	"testing"

	"vela/internal/ast"
	"vela/internal/types"
)

func optionBoolLookup(t types.Type) ([]CtorInfo, bool) {
	con, ok := types.Prune(t).(*types.Con)
	if !ok || con.Name != "Option" {
		return nil, false
	}
	var elem types.Type = types.Bool
	if len(con.Args) > 0 {
		elem = con.Args[0]
	}
	return []CtorInfo{
		{Name: "Option.Some", Arity: 1, FieldTypes: []types.Type{elem}},
		{Name: "Option.None", Arity: 0},
	}, true
}

func TestNestedOptionBoolExhaustive(t *testing.T) {
	arms := []ast.MatchArm{
		{Pat: &ast.CtorPat{Name: "Some", Fields: []ast.FieldPat{{Pat: &ast.LitPat{Value: &ast.BoolLit{Value: true}}}}}},
		{Pat: &ast.CtorPat{Name: "Some", Fields: []ast.FieldPat{{Pat: &ast.LitPat{Value: &ast.BoolLit{Value: false}}}}}},
		{Pat: &ast.CtorPat{Name: "None"}},
	}
	res := Check(types.OptionOf(types.Bool), arms, optionBoolLookup)
	if !res.Exhaustive {
		t.Fatalf("expected exhaustive nested Option[Bool] match, missing=%q", res.Missing)
	}
}

func TestNestedOptionBoolMissingFalse(t *testing.T) {
	arms := []ast.MatchArm{
		{Pat: &ast.CtorPat{Name: "Some", Fields: []ast.FieldPat{{Pat: &ast.LitPat{Value: &ast.BoolLit{Value: true}}}}}},
		{Pat: &ast.CtorPat{Name: "None"}},
	}
	res := Check(types.OptionOf(types.Bool), arms, optionBoolLookup)
	if res.Exhaustive {
		t.Fatal("expected non-exhaustive match when Some(false) is missing")
	}
}

func TestListNilAndConsExhaustive(t *testing.T) {
	arms := []ast.MatchArm{
		{Pat: &ast.ListPat{}},
		{Pat: &ast.ListPat{Elems: []ast.Pattern{&ast.VarPat{Name: "x"}}, HasRest: true, Rest: "xs"}},
	}
	res := Check(types.ListOf(types.Int), arms, optionBoolLookup)
	if !res.Exhaustive {
		t.Fatalf("expected [] and [x, ..xs] to be exhaustive, missing=%q", res.Missing)
	}
}
