// Package typecheck implements bidirectional Hindley-Milner type inference,
// set-based algebraic effect checking, trait/impl lookup, @derive validation,
// contract checking, Maranget exhaustiveness, and concurrency capture checks.
package typecheck

import (
	"vela/internal/ast"
	"vela/internal/span"
	"vela/internal/types"
)

// TypeDef describes a declared algebraic type, record, alias, or distinct newtype.
type TypeDef struct {
	Name       string
	ModID      string
	TypeParams []string
	Kind       ast.TypeKind
	Target     types.Type // for TypeAlias / TypeDistinct
	Fields     []FieldDef // for TypeRecord
	Variants   []CtorDef  // for TypeSum
	Derives    map[string]bool
	Doc        string
	Span       span.Span
	Pub        bool
}

// FieldDef describes a record or variant field.
type FieldDef struct {
	Name string
	Type types.Type
}

// CtorDef describes a sum variant constructor.
type CtorDef struct {
	Name     string // e.g. "Some"
	TypeName string // e.g. "Option"
	Fields   []FieldDef
	Scheme   *types.Scheme
	Span     span.Span
}

// EffectDef describes a declared algebraic effect and its operations.
type EffectDef struct {
	Name       string
	ModID      string
	TypeParams []string
	Ops        map[string]*OpDef
	Doc        string
	Span       span.Span
	Pub        bool
}

// OpDef describes one operation inside an effect declaration.
type OpDef struct {
	Name       string
	EffectName string
	TypeParams []string // effect type params
	Params     []types.Type
	Ret        types.Type
	Doc        string
	Span       span.Span
}

// TraitDef describes a trait declaration.
type TraitDef struct {
	Name    string
	Methods map[string]*types.Scheme
	Doc     string
	Span    span.Span
	Pub     bool
}

// FnInfo describes a checked function (top-level or method).
type FnInfo struct {
	Name     string
	QualName string // e.g. "std/list.map" or "Order.display"
	ModID    string
	Scheme   *types.Scheme
	Effects  *types.Row
	Pub      bool
	IsExtern bool
	ExternC  string
	Decl     *ast.FnDecl
	Doc      string
	Span     span.Span
}

// SymbolInfo records metadata for hover/go-to-definition (used by LSP and docgen).
type SymbolInfo struct {
	Name    string
	Type    types.Type
	Effects *types.Row
	Doc     string
	DefSpan span.Span
}

// CheckResult holds all resolved semantic information produced by type checking.
type CheckResult struct {
	Env          *types.Env
	Types        map[string]*TypeDef
	Ctors        map[string]*CtorDef     // qualified "Type.Variant" and unqualified "Variant"
	Effects      map[string]*EffectDef
	Traits       map[string]*TraitDef
	Functions    map[string]*FnInfo      // qualified modID.name -> info
	Methods      map[string]*FnInfo      // "TypeName.method" -> info
	ExprTypes    map[ast.Expr]types.Type // inferred type per expression node
	SymbolsByPos map[span.Span]SymbolInfo
	ModExports   map[string]*ModEnv      // modID -> exported bindings
	AllFns       []*FnInfo
	Tests        []*ast.TestDecl
	Globals      map[string]*ast.LetDecl
}

// ModEnv stores bindings defined within or imported into a module.
type ModEnv struct {
	ModID   string
	Vars    map[string]Binding
	Types   map[string]*TypeDef
	Ctors   map[string]*CtorDef
	Effects map[string]*EffectDef
	Traits  map[string]*TraitDef
	Aliases map[string]string // module alias -> target modID
}

// Binding is a lexical variable/function entry.
type Binding struct {
	Name        string
	Scheme      *types.Scheme
	Mut         bool
	IsFn        bool
	CapturesMut bool // true if closure mutates a captured outer variable
	Fn          *FnInfo
	DefSpan     span.Span
	Doc         string
}

type effUse struct {
	eff types.Effect
	op  string // specific operation name if direct perform, "" for whole row merge
	sp  span.Span
}

type scope struct {
	parent       *scope
	vars         map[string]Binding
	inLoop       bool
	inSpawn      bool
	spawnVars    map[string]bool // vars declared inside this spawn closure
	inFn         bool
	inHandleBody bool
	fnRet        types.Type
	fnEff        *types.Row
	fnDecl       *ast.FnDecl
	effUsed      []types.Effect // concrete effects observed in this fn body
	effUses      []effUse       // detailed (effect, op) uses for precise handle discharging
	inHandler    bool
	resumeTy     *types.Fn
	inScope      bool
	tpMap        map[string]*types.Var
}

func newScope(parent *scope) *scope {
	return &scope{parent: parent, vars: map[string]Binding{}}
}

func (s *scope) lookup(name string) (Binding, *scope, bool) {
	for cur := s; cur != nil; cur = cur.parent {
		if b, ok := cur.vars[name]; ok {
			return b, cur, true
		}
	}
	return Binding{}, nil, false
}

func (s *scope) allNames() []string {
	seen := map[string]bool{}
	var out []string
	for cur := s; cur != nil; cur = cur.parent {
		for k := range cur.vars {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

func newModEnv(modID string) *ModEnv {
	return &ModEnv{
		ModID:   modID,
		Vars:    map[string]Binding{},
		Types:   map[string]*TypeDef{},
		Ctors:   map[string]*CtorDef{},
		Effects: map[string]*EffectDef{},
		Traits:  map[string]*TraitDef{},
		Aliases: map[string]string{},
	}
}

func newCheckResult() *CheckResult {
	return &CheckResult{
		Env:          &types.Env{},
		Types:        map[string]*TypeDef{},
		Ctors:        map[string]*CtorDef{},
		Effects:      map[string]*EffectDef{},
		Traits:       map[string]*TraitDef{},
		Functions:    map[string]*FnInfo{},
		Methods:      map[string]*FnInfo{},
		ExprTypes:    map[ast.Expr]types.Type{},
		SymbolsByPos: map[span.Span]SymbolInfo{},
		ModExports:   map[string]*ModEnv{},
		Globals:      map[string]*ast.LetDecl{},
	}
}

func (c *Checker) registerBuiltins() {
	tv := func(name string) *types.Var {
		v := c.res.Env.FreshVar(0)
		v.Name = name
		return v
	}
	rv := func(name string) *types.RowVar {
		r := c.res.Env.FreshRowVar(0)
		r.Name = name
		return r
	}
	ioEff := types.ClosedRow(types.Effect{Name: "IO"})

	a := tv("a")
	b := tv("b")
	e := rv("e")

	builtins := []struct {
		name   string
		scheme *types.Scheme
		doc    string
	}{
		{"print", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{a}, Ret: types.Unit, Effects: ioEff}}, "Prints a value without a trailing newline."},
		{"println", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{a}, Ret: types.Unit, Effects: ioEff}}, "Prints a value followed by a newline."},
		{"assert", types.Mono(&types.Fn{Params: []types.Type{types.Bool}, Ret: types.Unit, Effects: types.PureRow()}), "Fails the test or panics if condition is false."},
		{"assert_eq", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{a, a}, Ret: types.Unit, Effects: types.PureRow()}}, "Asserts that two values are equal."},
		{"panic", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{types.String}, Ret: a, Effects: types.PureRow()}}, "Aborts execution with an error message."},
		{"todo", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{types.String}, Ret: a, Effects: types.PureRow()}}, "Marks unimplemented code."},
		{"to_string", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{a}, Ret: types.String, Effects: types.PureRow()}}, "Formats any value as a string."},
		{"parse_int", types.Mono(&types.Fn{Params: []types.Type{types.String}, Ret: types.ResultOf(types.Int, types.String), Effects: types.PureRow()}), "Parses a base-10 integer string."},
		{"parse_float", types.Mono(&types.Fn{Params: []types.Type{types.String}, Ret: types.ResultOf(types.Float, types.String), Effects: types.PureRow()}), "Parses a floating-point string."},
		{"int_to_float", types.Mono(&types.Fn{Params: []types.Type{types.Int}, Ret: types.Float, Effects: types.PureRow()}), "Converts an Int to a Float."},
		{"float_to_int", types.Mono(&types.Fn{Params: []types.Type{types.Float}, Ret: types.Int, Effects: types.PureRow()}), "Truncates a Float to an Int."},
		{"char_code", types.Mono(&types.Fn{Params: []types.Type{types.String}, Ret: types.Int, Effects: types.PureRow()}), "Returns the Unicode code point of the first character."},
		{"from_char_code", types.Mono(&types.Fn{Params: []types.Type{types.Int}, Ret: types.String, Effects: types.PureRow()}), "Returns a single-character string for a Unicode code point."},
		{"range", types.Mono(&types.Fn{Params: []types.Type{types.Int, types.Int}, Ret: types.ListOf(types.Int), Effects: types.PureRow()}), "Returns [start, start+1, ..., end-1]."},
		{"chan_new", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: nil, Ret: types.ChanOf(a), Effects: types.PureRow()}}, "Creates a new typed concurrent channel."},
		{"chan_buffered", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{types.Int}, Ret: types.ChanOf(a), Effects: types.PureRow()}}, "Creates a bounded buffered channel."},
		{"len", &types.Scheme{Vars: []*types.Var{a}, Body: &types.Fn{Params: []types.Type{a}, Ret: types.Int, Effects: types.PureRow()}}, "Returns length of a string, list, map, or set."},
		// Common effect-polymorphic collection helpers also available directly when unqualified via std/list or prelude
		{"map", &types.Scheme{Vars: []*types.Var{a, b}, RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{types.ListOf(a), &types.Fn{Params: []types.Type{a}, Ret: b, Effects: &types.Row{Tail: e}}}, Ret: types.ListOf(b), Effects: &types.Row{Tail: e}}}, "Maps a function over a list, preserving effects."},
		{"filter", &types.Scheme{Vars: []*types.Var{a}, RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{types.ListOf(a), &types.Fn{Params: []types.Type{a}, Ret: types.Bool, Effects: &types.Row{Tail: e}}}, Ret: types.ListOf(a), Effects: &types.Row{Tail: e}}}, "Filters a list by predicate, preserving effects."},
		{"fold", &types.Scheme{Vars: []*types.Var{a, b}, RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{types.ListOf(a), b, &types.Fn{Params: []types.Type{b, a}, Ret: b, Effects: &types.Row{Tail: e}}}, Ret: b, Effects: &types.Row{Tail: e}}}, "Folds a list left-to-right."},
		{"sum", types.Mono(&types.Fn{Params: []types.Type{types.ListOf(types.Int)}, Ret: types.Int, Effects: types.PureRow()}), "Sums a list of integers."},
	}
	for _, bi := range builtins {
		c.builtins[bi.name] = Binding{
			Name:   bi.name,
			Scheme: bi.scheme,
			IsFn:   true,
			Doc:    bi.doc,
		}
	}
	// Built-in ambient effects (also declared in std/prelude.vela; keep FFI registered natively).
	c.res.Effects["FFI"] = &EffectDef{Name: "FFI", Ops: map[string]*OpDef{}}
}

func (c *Checker) builtinMethodScheme(recv types.Type, method string) (*types.Scheme, bool) {
	recv = types.Prune(recv)
	tv := func(name string) *types.Var {
		v := c.res.Env.FreshVar(0)
		v.Name = name
		return v
	}
	rv := func(name string) *types.RowVar {
		r := c.res.Env.FreshRowVar(0)
		r.Name = name
		return r
	}

	// Universal trait-like methods
	switch method {
	case "display", "debug", "to_string":
		return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.String, Effects: types.PureRow()}), true
	}

	con, ok := recv.(*types.Con)
	if !ok {
		return nil, false
	}

	switch con.Name {
	case "List":
		if len(con.Args) < 1 {
			return nil, false
		}
		elem := con.Args[0]
		b := tv("b")
		e := rv("e")
		switch method {
		case "len":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Int, Effects: types.PureRow()}), true
		case "is_empty":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "push":
			return types.Mono(&types.Fn{Params: []types.Type{recv, elem}, Ret: recv, Effects: types.PureRow()}), true
		case "pop":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.OptionOf(elem), Effects: types.PureRow()}), true
		case "get":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.Int}, Ret: types.OptionOf(elem), Effects: types.PureRow()}), true
		case "concat":
			return types.Mono(&types.Fn{Params: []types.Type{recv, recv}, Ret: recv, Effects: types.PureRow()}), true
		case "slice":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.Int, types.Int}, Ret: recv, Effects: types.PureRow()}), true
		case "reverse":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: recv, Effects: types.PureRow()}), true
		case "join":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.String}, Ret: types.String, Effects: types.PureRow()}), true
		case "map":
			return &types.Scheme{Vars: []*types.Var{b}, RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{recv, &types.Fn{Params: []types.Type{elem}, Ret: b, Effects: &types.Row{Tail: e}}}, Ret: types.ListOf(b), Effects: &types.Row{Tail: e}}}, true
		case "filter":
			return &types.Scheme{RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{recv, &types.Fn{Params: []types.Type{elem}, Ret: types.Bool, Effects: &types.Row{Tail: e}}}, Ret: recv, Effects: &types.Row{Tail: e}}}, true
		case "fold":
			return &types.Scheme{Vars: []*types.Var{b}, RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{recv, b, &types.Fn{Params: []types.Type{b, elem}, Ret: b, Effects: &types.Row{Tail: e}}}, Ret: b, Effects: &types.Row{Tail: e}}}, true
		case "sum":
			return types.Mono(&types.Fn{Params: []types.Type{types.ListOf(types.Int)}, Ret: types.Int, Effects: types.PureRow()}), true
		case "contains":
			return types.Mono(&types.Fn{Params: []types.Type{recv, elem}, Ret: types.Bool, Effects: types.PureRow()}), true
		}
	case "Map":
		if len(con.Args) < 2 {
			return nil, false
		}
		k, v := con.Args[0], con.Args[1]
		switch method {
		case "len":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Int, Effects: types.PureRow()}), true
		case "is_empty":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "get":
			return types.Mono(&types.Fn{Params: []types.Type{recv, k}, Ret: types.OptionOf(v), Effects: types.PureRow()}), true
		case "insert":
			return types.Mono(&types.Fn{Params: []types.Type{recv, k, v}, Ret: recv, Effects: types.PureRow()}), true
		case "remove":
			return types.Mono(&types.Fn{Params: []types.Type{recv, k}, Ret: recv, Effects: types.PureRow()}), true
		case "contains":
			return types.Mono(&types.Fn{Params: []types.Type{recv, k}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "keys":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.ListOf(k), Effects: types.PureRow()}), true
		case "values":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.ListOf(v), Effects: types.PureRow()}), true
		}
	case "String":
		switch method {
		case "len":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Int, Effects: types.PureRow()}), true
		case "is_empty":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "char_at":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.Int}, Ret: types.String, Effects: types.PureRow()}), true
		case "byte_at":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.Int}, Ret: types.Int, Effects: types.PureRow()}), true
		case "slice":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.Int, types.Int}, Ret: types.String, Effects: types.PureRow()}), true
		case "split":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.String}, Ret: types.ListOf(types.String), Effects: types.PureRow()}), true
		case "trim", "lower", "upper":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.String, Effects: types.PureRow()}), true
		case "starts_with", "ends_with", "contains":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.String}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "replace":
			return types.Mono(&types.Fn{Params: []types.Type{recv, types.String, types.String}, Ret: types.String, Effects: types.PureRow()}), true
		case "chars":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.ListOf(types.String), Effects: types.PureRow()}), true
		case "to_int":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.ResultOf(types.Int, types.String), Effects: types.PureRow()}), true
		case "to_float":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.ResultOf(types.Float, types.String), Effects: types.PureRow()}), true
		}
	case "Option":
		if len(con.Args) < 1 {
			return nil, false
		}
		inner := con.Args[0]
		switch method {
		case "is_some", "is_none":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "unwrap_or":
			return types.Mono(&types.Fn{Params: []types.Type{recv, inner}, Ret: inner, Effects: types.PureRow()}), true
		case "unwrap":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: inner, Effects: types.PureRow()}), true
		}
	case "Result":
		if len(con.Args) < 1 {
			return nil, false
		}
		okT := con.Args[0]
		switch method {
		case "is_ok", "is_err":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Bool, Effects: types.PureRow()}), true
		case "unwrap_or":
			return types.Mono(&types.Fn{Params: []types.Type{recv, okT}, Ret: okT, Effects: types.PureRow()}), true
		case "unwrap":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: okT, Effects: types.PureRow()}), true
		}
	case "Scope":
		if method == "spawn" {
			t := tv("t")
			e := rv("e")
			fnTy := &types.Fn{Params: nil, Ret: t, Effects: &types.Row{Tail: e}}
			return &types.Scheme{Vars: []*types.Var{t}, RowVars: []*types.RowVar{e}, Body: &types.Fn{Params: []types.Type{recv, fnTy}, Ret: types.TaskOf(t), Effects: &types.Row{Tail: e}}}, true
		}
	case "Task":
		if len(con.Args) < 1 {
			return nil, false
		}
		if method == "join" {
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: con.Args[0], Effects: types.PureRow()}), true
		}
	case "Chan":
		if len(con.Args) < 1 {
			return nil, false
		}
		elem := con.Args[0]
		switch method {
		case "send":
			return types.Mono(&types.Fn{Params: []types.Type{recv, elem}, Ret: types.Unit, Effects: types.PureRow()}), true
		case "recv":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.OptionOf(elem), Effects: types.PureRow()}), true
		case "try_recv":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.OptionOf(elem), Effects: types.PureRow()}), true
		case "close":
			return types.Mono(&types.Fn{Params: []types.Type{recv}, Ret: types.Unit, Effects: types.PureRow()}), true
		}
	case "Int":
		switch method {
		case "abs":
			return types.Mono(&types.Fn{Params: []types.Type{types.Int}, Ret: types.Int, Effects: types.PureRow()}), true
		case "to_float":
			return types.Mono(&types.Fn{Params: []types.Type{types.Int}, Ret: types.Float, Effects: types.PureRow()}), true
		}
	case "Float":
		switch method {
		case "to_int":
			return types.Mono(&types.Fn{Params: []types.Type{types.Float}, Ret: types.Int, Effects: types.PureRow()}), true
		}
	}
	return nil, false
}
