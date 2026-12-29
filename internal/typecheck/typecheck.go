package typecheck

import (
	"fmt"
	"strings"
	"unicode"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/exhaust"
	"vela/internal/resolve"
	"vela/internal/span"
	"vela/internal/types"
)

// Checker performs module-level and expression-level type & effect checking.
type Checker struct {
	prog      *resolve.Program
	diags     *diag.Bag
	res       *CheckResult
	builtins  map[string]Binding
	modEnvs   map[string]*ModEnv
	curMod    *ModEnv
	curScope  *scope
	level     int
	lambdaMut map[ast.Expr]bool
}

// Check type-checks an entire resolved Program, appending diagnostics to diags.
func Check(prog *resolve.Program, diags *diag.Bag) *CheckResult {
	if prog == nil {
		return nil
	}
	c := &Checker{
		prog:      prog,
		diags:     diags,
		res:       newCheckResult(),
		builtins:  map[string]Binding{},
		modEnvs:   map[string]*ModEnv{},
		lambdaMut: map[ast.Expr]bool{},
	}
	c.registerBuiltins()

	// Initialize module environments.
	for _, mod := range prog.Modules {
		me := newModEnv(mod.ID)
		for alias, targetID := range mod.Imports {
			me.Aliases[alias] = targetID
		}
		c.modEnvs[mod.ID] = me
		c.res.ModExports[mod.ID] = me
	}

	// Pass 1a: register type, effect, and trait names so forward refs work.
	for _, mod := range prog.Modules {
		c.curMod = c.modEnvs[mod.ID]
		c.importPrelude(mod)
		c.declareHeaders(mod)
	}

	// Pass 1b: populate type fields/variants, effect op signatures, trait methods, and fn signatures.
	for _, mod := range prog.Modules {
		c.curMod = c.modEnvs[mod.ID]
		c.populateDecls(mod)
	}

	// Wire imported symbols into each module's environment.
	for _, mod := range prog.Modules {
		c.curMod = c.modEnvs[mod.ID]
		c.applyImports(mod)
	}

	// Pass 2: type-check globals, function bodies, impl methods, contracts, and tests.
	for _, mod := range prog.Modules {
		c.curMod = c.modEnvs[mod.ID]
		c.checkModuleBodies(mod)
	}

	return c.res
}

func (c *Checker) importPrelude(mod *resolve.Module) {
	if mod.ID == "std/prelude" {
		return
	}
	pre := c.modEnvs["std/prelude"]
	if pre == nil {
		return
	}
	// Note: prelude is populated before other modules because Modules is topologically sorted.
	c.copyPublic(pre, c.curMod, nil)
}

func (c *Checker) copyPublic(from, to *ModEnv, filter []string) {
	allow := func(name string) bool {
		if len(filter) == 0 {
			return true
		}
		for _, f := range filter {
			if f == name {
				return true
			}
		}
		return false
	}
	for k, v := range from.Types {
		if v.Pub && allow(k) {
			to.Types[k] = v
		}
	}
	for k, v := range from.Ctors {
		if allow(v.TypeName) || allow(v.Name) || allow(k) {
			if td, ok := from.Types[v.TypeName]; ok && td.Pub {
				to.Ctors[k] = v
			}
		}
	}
	for k, v := range from.Effects {
		if v.Pub && allow(k) {
			to.Effects[k] = v
		}
	}
	for k, v := range from.Traits {
		if v.Pub && allow(k) {
			to.Traits[k] = v
		}
	}
	for k, v := range from.Vars {
		if v.IsFn && v.Fn != nil && v.Fn.Pub && allow(k) {
			to.Vars[k] = v
		}
	}
}

func (c *Checker) applyImports(mod *resolve.Module) {
	for _, imp := range mod.AST.Imports {
		alias := imp.Alias
		if alias == "" {
			parts := strings.Split(imp.Path, "/")
			alias = strings.TrimSuffix(parts[len(parts)-1], ".vela")
		}
		targetID, ok := c.curMod.Aliases[alias]
		if !ok {
			continue
		}
		targetEnv := c.modEnvs[targetID]
		if targetEnv == nil {
			continue
		}
		if len(imp.Items) > 0 {
			c.copyPublic(targetEnv, c.curMod, imp.Items)
		} else if imp.Alias == "" {
			// Also bring public items directly into scope for convenient pipeline/script ergonomics.
			c.copyPublic(targetEnv, c.curMod, nil)
		}
	}
}

func (c *Checker) declareHeaders(mod *resolve.Module) {
	for _, decl := range mod.AST.Decls {
		switch d := decl.(type) {
		case *ast.TypeDecl:
			td := &TypeDef{
				Name:       d.Name,
				ModID:      mod.ID,
				TypeParams: d.TypeParams,
				Kind:       d.Kind,
				Derives:    extractDerives(d.Attrs),
				Doc:        d.Doc,
				Span:       d.Span,
				Pub:        d.Pub,
			}
			c.curMod.Types[d.Name] = td
			c.res.Types[d.Name] = td
		case *ast.EffectDecl:
			ed := &EffectDef{
				Name:       d.Name,
				ModID:      mod.ID,
				TypeParams: d.TypeParams,
				Ops:        map[string]*OpDef{},
				Doc:        d.Doc,
				Span:       d.Span,
				Pub:        d.Pub,
			}
			c.curMod.Effects[d.Name] = ed
			c.res.Effects[d.Name] = ed
		case *ast.TraitDecl:
			tr := &TraitDef{
				Name:    d.Name,
				Methods: map[string]*types.Scheme{},
				Doc:     d.Doc,
				Span:    d.Span,
				Pub:     d.Pub,
			}
			c.curMod.Traits[d.Name] = tr
			c.res.Traits[d.Name] = tr
		}
	}
}

func extractDerives(attrs []*ast.Attr) map[string]bool {
	out := map[string]bool{}
	for _, a := range attrs {
		if a.Name == "derive" {
			for _, arg := range a.Args {
				if id, ok := arg.(*ast.IdentExpr); ok {
					out[id.Name] = true
				}
			}
		}
	}
	return out
}

func extractExtern(attrs []*ast.Attr) (string, bool) {
	for _, a := range attrs {
		if a.Name == "extern" && len(a.Args) >= 2 {
			if sym, ok := a.Args[1].(*ast.StringLit); ok {
				return sym.Value, true
			}
		}
	}
	return "", false
}

func (c *Checker) populateDecls(mod *resolve.Module) {
	if mod.ID != "std/prelude" {
		if pre := c.modEnvs["std/prelude"]; pre != nil {
			c.copyPublic(pre, c.curMod, nil)
		}
	}

	// Types
	for _, decl := range mod.AST.Decls {
		tdAST, ok := decl.(*ast.TypeDecl)
		if !ok {
			continue
		}
		td := c.curMod.Types[tdAST.Name]
		tpMap := c.makeTypeParamMap(tdAST.TypeParams)
		var tpVars []*types.Var
		var tpTypes []types.Type
		for _, name := range tdAST.TypeParams {
			v := tpMap[name]
			tpVars = append(tpVars, v)
			tpTypes = append(tpTypes, v)
		}
		selfType := &types.Con{Name: td.Name, Args: tpTypes}

		switch tdAST.Kind {
		case ast.TypeAlias, ast.TypeDistinct:
			td.Target = c.resolveTypeExpr(tdAST.Target, tpMap, nil)
			if tdAST.Kind == ast.TypeDistinct {
				ctor := &CtorDef{
					Name:     td.Name,
					TypeName: td.Name,
					Fields:   []FieldDef{{Name: "value", Type: td.Target}},
					Scheme: &types.Scheme{
						Vars: tpVars,
						Body: &types.Fn{Params: []types.Type{td.Target}, Ret: selfType, Effects: types.PureRow()},
					},
					Span: tdAST.Span,
				}
				c.curMod.Ctors[td.Name] = ctor
				c.res.Ctors[td.Name] = ctor
				c.curMod.Vars[td.Name] = Binding{Name: td.Name, Scheme: ctor.Scheme, DefSpan: tdAST.Span, Doc: tdAST.Doc}
			}
		case ast.TypeRecord:
			var params []types.Type
			for _, f := range tdAST.Fields {
				ft := c.resolveTypeExpr(f.Type, tpMap, nil)
				td.Fields = append(td.Fields, FieldDef{Name: f.Name, Type: ft})
				params = append(params, ft)
			}
			ctor := &CtorDef{
				Name:     td.Name,
				TypeName: td.Name,
				Fields:   td.Fields,
				Scheme: &types.Scheme{
					Vars: tpVars,
					Body: &types.Fn{Params: params, Ret: selfType, Effects: types.PureRow()},
				},
				Span: tdAST.Span,
			}
			c.curMod.Ctors[td.Name] = ctor
			c.res.Ctors[td.Name] = ctor
			c.curMod.Vars[td.Name] = Binding{Name: td.Name, Scheme: ctor.Scheme, DefSpan: tdAST.Span, Doc: tdAST.Doc}
		case ast.TypeSum:
			for _, v := range tdAST.Variants {
				var fields []FieldDef
				var params []types.Type
				for _, f := range v.Fields {
					ft := c.resolveTypeExpr(f.Type, tpMap, nil)
					fields = append(fields, FieldDef{Name: f.Name, Type: ft})
					params = append(params, ft)
				}
				var scheme *types.Scheme
				if len(params) == 0 {
					scheme = &types.Scheme{Vars: tpVars, Body: selfType}
				} else {
					scheme = &types.Scheme{
						Vars: tpVars,
						Body: &types.Fn{Params: params, Ret: selfType, Effects: types.PureRow()},
					}
				}
				cd := &CtorDef{
					Name:     v.Name,
					TypeName: td.Name,
					Fields:   fields,
					Scheme:   scheme,
					Span:     v.Span,
				}
				td.Variants = append(td.Variants, *cd)
				c.curMod.Ctors[td.Name+"."+v.Name] = cd
				c.res.Ctors[td.Name+"."+v.Name] = cd
				// Also register unqualified variant constructor for ergonomics (Some, None, Ok, Err, etc.).
				c.curMod.Ctors[v.Name] = cd
				c.res.Ctors[v.Name] = cd
				c.curMod.Vars[v.Name] = Binding{Name: v.Name, Scheme: scheme, DefSpan: v.Span, Doc: v.Doc}
			}
		}
	}

	// Effects
	for _, decl := range mod.AST.Decls {
		edAST, ok := decl.(*ast.EffectDecl)
		if !ok {
			continue
		}
		ed := c.curMod.Effects[edAST.Name]
		tpMap := c.makeTypeParamMap(edAST.TypeParams)
		for _, op := range edAST.Ops {
			var params []types.Type
			for _, p := range op.Params {
				params = append(params, c.resolveTypeExpr(p.Type, tpMap, nil))
			}
			var ret types.Type = types.Unit
			if op.ReturnType != nil {
				ret = c.resolveTypeExpr(op.ReturnType, tpMap, nil)
			}
			ed.Ops[op.Name] = &OpDef{
				Name:       op.Name,
				EffectName: ed.Name,
				TypeParams: edAST.TypeParams,
				Params:     params,
				Ret:        ret,
				Doc:        op.Doc,
				Span:       op.Span,
			}
		}
	}

	// Traits
	for _, decl := range mod.AST.Decls {
		trAST, ok := decl.(*ast.TraitDecl)
		if !ok {
			continue
		}
		tr := c.curMod.Traits[trAST.Name]
		for _, m := range trAST.Methods {
			tr.Methods[m.Name] = c.buildFnScheme(m, nil)
		}
	}

	// Functions & Impls
	for _, decl := range mod.AST.Decls {
		switch d := decl.(type) {
		case *ast.FnDecl:
			info := c.registerFn(mod, d, "")
			c.curMod.Vars[d.Name] = Binding{
				Name:    d.Name,
				Scheme:  info.Scheme,
				IsFn:    true,
				Fn:      info,
				DefSpan: d.Span,
				Doc:     d.Doc,
			}
		case *ast.ImplDecl:
			targetName := typeExprName(d.Target)
			for _, m := range d.Methods {
				info := c.registerFn(mod, m, targetName)
				c.res.Methods[targetName+"."+m.Name] = info
			}
		case *ast.LetDecl:
			c.res.Globals[d.Name] = d
			var gty types.Type
			if d.Type != nil {
				gty = c.resolveTypeExpr(d.Type, nil, nil)
			} else {
				gty = c.res.Env.FreshVar(1)
			}
			c.curMod.Vars[d.Name] = Binding{Name: d.Name, Scheme: types.Mono(gty), DefSpan: d.Span, Doc: d.Doc}
		case *ast.TestDecl:
			c.res.Tests = append(c.res.Tests, d)
		}
	}
}

func (c *Checker) registerFn(mod *resolve.Module, d *ast.FnDecl, receiverType string) *FnInfo {
	qual := mod.ID + "." + d.Name
	if receiverType != "" {
		qual = receiverType + "." + d.Name
	}
	extSym, isExt := extractExtern(d.Attrs)
	scheme := c.buildFnScheme(d, receiverTypeName(receiverType))
	if isExt && d.Effects == nil {
		// Extern C functions implicitly require FFI effect.
		if fnTy, ok := scheme.Body.(*types.Fn); ok {
			fnTy.Effects = types.ClosedRow(types.Effect{Name: "FFI"})
		}
	}
	var eff *types.Row
	if fnTy, ok := scheme.Body.(*types.Fn); ok {
		eff = fnTy.Effects
	}
	info := &FnInfo{
		Name:     d.Name,
		QualName: qual,
		ModID:    mod.ID,
		Scheme:   scheme,
		Effects:  eff,
		Pub:      d.Pub,
		IsExtern: isExt,
		ExternC:  extSym,
		Decl:     d,
		Doc:      d.Doc,
		Span:     d.Span,
	}
	c.res.Functions[qual] = info
	c.res.AllFns = append(c.res.AllFns, info)
	c.res.SymbolsByPos[d.Span] = SymbolInfo{
		Name:    d.Name,
		Type:    scheme.Body,
		Effects: eff,
		Doc:     d.Doc,
		DefSpan: d.Span,
	}
	return info
}

func receiverTypeName(name string) types.Type {
	if name == "" {
		return nil
	}
	return &types.Con{Name: name}
}

func typeExprName(te ast.TypeExpr) string {
	if n, ok := te.(*ast.NamedType); ok {
		return n.Name
	}
	return ""
}

func (c *Checker) makeTypeParamMap(names []string) map[string]*types.Var {
	m := make(map[string]*types.Var, len(names))
	for _, n := range names {
		v := c.res.Env.FreshVar(c.level + 1)
		v.Name = n
		m[n] = v
	}
	return m
}

func (c *Checker) buildFnScheme(d *ast.FnDecl, selfType types.Type) *types.Scheme {
	tpMap := c.makeTypeParamMap(d.TypeParams)
	rvMap := map[string]*types.RowVar{}
	if d.Effects != nil && d.Effects.Rest != "" {
		rv := c.res.Env.FreshRowVar(c.level + 1)
		rv.Name = d.Effects.Rest
		rvMap[d.Effects.Rest] = rv
	}
	// Implicitly allow row variables named inside parameter/return fn types.
	ensureRowVar := func(name string) *types.RowVar {
		if rv, ok := rvMap[name]; ok {
			return rv
		}
		rv := c.res.Env.FreshRowVar(c.level + 1)
		rv.Name = name
		rvMap[name] = rv
		return rv
	}
	var tvList []*types.Var
	for _, tp := range d.TypeParams {
		tvList = append(tvList, tpMap[tp])
	}

	params := make([]types.Type, len(d.Params))
	for i, p := range d.Params {
		if p.Type != nil {
			// If a type param name appears as an effect row var in param fn type, track it.
			params[i] = c.resolveTypeExprWithRows(p.Type, tpMap, ensureRowVar)
		} else if p.Name == "self" && selfType != nil {
			params[i] = selfType
		} else {
			v := c.res.Env.FreshVar(c.level + 1)
			params[i] = v
			tvList = append(tvList, v)
		}
	}

	var ret types.Type
	if d.ReturnType != nil {
		ret = c.resolveTypeExprWithRows(d.ReturnType, tpMap, ensureRowVar)
	} else {
		v := c.res.Env.FreshVar(c.level + 1)
		ret = v
		tvList = append(tvList, v)
	}

	var effRow *types.Row
	var rvList []*types.RowVar
	if d.Effects != nil {
		effRow = c.resolveEffectRow(d.Effects, tpMap, ensureRowVar)
	} else if d.Pub && d.Name != "main" {
		// Design pillar: pub fn without explicit `!` defaults to pure.
		effRow = types.PureRow()
	} else if d.Name == "main" {
		// Script entry point allows ambient root effects.
		effRow = types.ClosedRow(
			types.Effect{Name: "IO"},
			types.Effect{Name: "Fs"},
			types.Effect{Name: "Clock"},
			types.Effect{Name: "Rand"},
			types.Effect{Name: "Env"},
			types.Effect{Name: "FFI"},
		)
	} else {
		rv := c.res.Env.FreshRowVar(c.level + 1)
		effRow = &types.Row{Tail: rv}
		rvList = append(rvList, rv)
	}
	for _, rv := range rvMap {
		rvList = append(rvList, rv)
	}
	// Remove any type params that were actually used only as effect row variables.
	filteredTV := make([]*types.Var, 0, len(tvList))
	for _, v := range tvList {
		if v.Name != "" {
			if _, isRow := rvMap[v.Name]; isRow {
				continue
			}
		}
		filteredTV = append(filteredTV, v)
	}
	return &types.Scheme{
		Vars:    filteredTV,
		RowVars: rvList,
		Body:    &types.Fn{Params: params, Ret: ret, Effects: effRow},
	}
}

func (c *Checker) resolveTypeExpr(te ast.TypeExpr, tpMap map[string]*types.Var, rowFn func(string) *types.RowVar) types.Type {
	return c.resolveTypeExprWithRows(te, tpMap, rowFn)
}

func (c *Checker) resolveTypeExprWithRows(te ast.TypeExpr, tpMap map[string]*types.Var, rowFn func(string) *types.RowVar) types.Type {
	if te == nil {
		return c.res.Env.FreshVar(c.level + 1)
	}
	switch x := te.(type) {
	case *ast.NamedType:
		if len(x.Args) == 0 {
			if v, ok := tpMap[x.Name]; ok {
				return v
			}
		}
		// Resolve type alias
		if td, ok := c.lookupType(x.Name); ok && td.Kind == ast.TypeAlias && len(td.TypeParams) == 0 && td.Target != nil {
			return td.Target
		}
		args := make([]types.Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = c.resolveTypeExprWithRows(a, tpMap, rowFn)
		}
		return &types.Con{Name: x.Name, Args: args}
	case *ast.OptType:
		return types.OptionOf(c.resolveTypeExprWithRows(x.Inner, tpMap, rowFn))
	case *ast.TupleType:
		elems := make([]types.Type, len(x.Elems))
		for i, el := range x.Elems {
			elems[i] = c.resolveTypeExprWithRows(el, tpMap, rowFn)
		}
		return &types.Tuple{Elems: elems}
	case *ast.FnType:
		params := make([]types.Type, len(x.Params))
		for i, p := range x.Params {
			params[i] = c.resolveTypeExprWithRows(p, tpMap, rowFn)
		}
		ret := c.resolveTypeExprWithRows(x.Ret, tpMap, rowFn)
		eff := types.PureRow()
		if x.Effects != nil {
			eff = c.resolveEffectRow(x.Effects, tpMap, rowFn)
		}
		return &types.Fn{Params: params, Ret: ret, Effects: eff}
	}
	return c.res.Env.FreshVar(c.level + 1)
}

func (c *Checker) resolveEffectRow(er *ast.EffectRow, tpMap map[string]*types.Var, rowFn func(string) *types.RowVar) *types.Row {
	var effs []types.Effect
	var tail *types.RowVar
	for _, ref := range er.Effects {
		if len(ref.Args) == 0 && rowFn != nil && !isUpperStart(ref.Name) {
			// Single lowercase effect variable like `! e`
			tail = rowFn(ref.Name)
			continue
		}
		args := make([]types.Type, len(ref.Args))
		for i, a := range ref.Args {
			args[i] = c.resolveTypeExprWithRows(a, tpMap, rowFn)
		}
		effs = append(effs, types.Effect{Name: ref.Name, Args: args})
	}
	if er.Rest != "" && rowFn != nil {
		tail = rowFn(er.Rest)
	}
	return &types.Row{Effects: effs, Tail: tail}
}

func (c *Checker) lookupType(name string) (*TypeDef, bool) {
	if td, ok := c.curMod.Types[name]; ok {
		return td, true
	}
	if td, ok := c.res.Types[name]; ok {
		return td, true
	}
	return nil, false
}

func (c *Checker) lookupEffect(name string) (*EffectDef, bool) {
	if ed, ok := c.curMod.Effects[name]; ok {
		return ed, true
	}
	if ed, ok := c.res.Effects[name]; ok {
		return ed, true
	}
	return nil, false
}

func (c *Checker) lookupCtor(qual, name string) (*CtorDef, bool) {
	if qual != "" {
		if cd, ok := c.curMod.Ctors[qual+"."+name]; ok {
			return cd, true
		}
		if cd, ok := c.res.Ctors[qual+"."+name]; ok {
			return cd, true
		}
		return nil, false
	}
	if cd, ok := c.curMod.Ctors[name]; ok {
		return cd, true
	}
	return nil, false
}

// --- Pass 2: Body Checking ---

func (c *Checker) checkModuleBodies(mod *resolve.Module) {
	baseScope := newScope(nil)
	for k, b := range c.builtins {
		baseScope.vars[k] = b
	}
	for k, b := range c.curMod.Vars {
		baseScope.vars[k] = b
	}

	for _, decl := range mod.AST.Decls {
		switch d := decl.(type) {
		case *ast.LetDecl:
			c.curScope = newScope(baseScope)
			c.level = 1
			valTy := c.inferExpr(d.Value)
			if existing, ok := c.curMod.Vars[d.Name]; ok && existing.Scheme != nil {
				c.expectType(d.Value.GetSpan(), existing.Scheme.Body, valTy, "in constant '"+d.Name+"'")
				valTy = types.Prune(existing.Scheme.Body)
			} else if d.Type != nil {
				annTy := c.resolveTypeExpr(d.Type, nil, nil)
				c.expectType(d.Value.GetSpan(), annTy, valTy, "in constant '"+d.Name+"'")
				valTy = annTy
			}
			baseScope.vars[d.Name] = Binding{Name: d.Name, Scheme: types.Mono(valTy), DefSpan: d.Span, Doc: d.Doc}
			c.curMod.Vars[d.Name] = baseScope.vars[d.Name]
		case *ast.FnDecl:
			if d.Body == nil {
				continue
			}
			info := c.res.Functions[mod.ID+"."+d.Name]
			c.checkFnBody(baseScope, d, info)
		case *ast.ImplDecl:
			targetName := typeExprName(d.Target)
			for _, m := range d.Methods {
				if m.Body == nil {
					continue
				}
				info := c.res.Methods[targetName+"."+m.Name]
				c.checkFnBody(baseScope, m, info)
			}
		case *ast.TestDecl:
			c.curScope = newScope(baseScope)
			c.curScope.inFn = true
			c.curScope.fnRet = types.Unit
			c.curScope.fnEff = types.ClosedRow(
				types.Effect{Name: "IO"},
				types.Effect{Name: "Fs"},
				types.Effect{Name: "Clock"},
				types.Effect{Name: "Rand"},
				types.Effect{Name: "Env"},
				types.Effect{Name: "FFI"},
			)
			c.level = 1
			c.inferExpr(d.Body)
		}
	}
}

func (c *Checker) checkFnBody(baseScope *scope, d *ast.FnDecl, info *FnInfo) {
	fnTy := info.Scheme.Body.(*types.Fn)
	s := newScope(baseScope)
	s.inFn = true
	s.fnRet = fnTy.Ret
	s.fnEff = fnTy.Effects
	s.fnDecl = d
	s.tpMap = map[string]*types.Var{}
	for _, v := range info.Scheme.Vars {
		if v.Name != "" {
			s.tpMap[v.Name] = v
		}
	}
	for i, p := range d.Params {
		s.vars[p.Name] = Binding{Name: p.Name, Scheme: types.Mono(fnTy.Params[i]), DefSpan: p.Span}
	}
	c.curScope = s
	c.level = 1

	// Type-check contracts against params (and return value for ensures).
	for _, con := range d.Contracts {
		if !con.IsEnsures {
			cty := c.inferExpr(con.Expr)
			c.expectType(con.Span, types.Bool, cty, "in 'requires' contract")
		} else {
			if lam, isLam := con.Expr.(*ast.LambdaExpr); isLam && len(lam.Params) == 1 {
				hint := &types.Fn{Params: []types.Type{fnTy.Ret}, Ret: types.Bool}
				cty := c.inferLambdaWithHint(lam, false, hint)
				c.res.ExprTypes[lam] = cty
				if ft, ok := types.Prune(cty).(*types.Fn); ok && len(ft.Params) == 1 {
					c.expectType(con.Span, fnTy.Ret, ft.Params[0], "in 'ensures' contract parameter")
					c.expectType(con.Span, types.Bool, ft.Ret, "in 'ensures' contract result")
				}
			} else {
				cty := c.inferExpr(con.Expr)
				c.expectType(con.Span, types.Bool, cty, "in 'ensures' contract")
			}
		}
	}

	bodyTy := c.inferExpr(d.Body)
	if !isUnit(fnTy.Ret) {
		c.expectType(d.Body.GetSpan(), fnTy.Ret, bodyTy, "in return value of '"+d.Name+"'")
	} else {
		// Allow non-Unit trailing expression only if fn return type wasn't explicitly annotated Unit?
		// Keep explicit Unit strict only if return type was declared Unit.
		if d.ReturnType == nil {
			_ = c.res.Env.Unify(fnTy.Ret, bodyTy)
		}
	}

	// If pub fn was declared pure and body collected undeclared effects, suggest exact `! {...}`!
	if d.Pub && d.Effects == nil && d.Name != "main" && len(s.effUsed) > 0 {
		sug := types.FormatEffectsAnnotation(s.effUsed)
		c.diags.Add(diag.Diagnostic{
			Severity: diag.Error,
			Code:     "E0310",
			Message:  fmt.Sprintf("public function '%s' performs effect(s) but has no effect annotation (defaults to pure)", d.Name),
			Labels:   []diag.Label{{Span: d.Span, Message: "performs " + strings.TrimPrefix(sug, "! "), Primary: true}},
			Hint:     fmt.Sprintf("add '%s' to the signature of '%s'", sug, d.Name),
		})
	}
}

func isUnit(t types.Type) bool {
	if con, ok := types.Prune(t).(*types.Con); ok && con.Name == "Unit" {
		return true
	}
	return false
}

func (c *Checker) recordEffect(eff types.Effect, sp span.Span) {
	fnScope := c.enclosingEffScope()
	if fnScope == nil {
		return
	}
	effRow := types.ClosedRow(eff)
	if err := c.res.Env.UnifyRow(fnScope.fnEff, effRow); err != nil {
		fnScope.effUsed = append(fnScope.effUsed, eff)
		fnScope.effUses = append(fnScope.effUses, effUse{eff: eff, op: "", sp: sp})
		if fnScope.fnDecl != nil && fnScope.fnDecl.Pub && fnScope.fnDecl.Effects == nil {
			return
		}
		c.diags.Add(diag.Diagnostic{
			Severity: diag.Error,
			Code:     "E0311",
			Message:  fmt.Sprintf("unhandled effect '%s': %v", eff.Key(), err),
			Labels:   []diag.Label{{Span: sp, Message: "requires " + eff.Key(), Primary: true}},
			Hint:     "handle it with `handle ...:` or add `! " + eff.Key() + "` to the enclosing function",
		})
		return
	}
	fnScope.effUsed = append(fnScope.effUsed, eff)
	fnScope.effUses = append(fnScope.effUses, effUse{eff: eff, op: "", sp: sp})
}

func (c *Checker) mergeEffectRow(row *types.Row, sp span.Span) {
	if row == nil {
		return
	}
	r := types.PruneRow(row)
	if len(r.Effects) == 0 && r.Tail == nil {
		return
	}
	effScope := c.enclosingEffScope()
	if effScope == nil {
		return
	}
	for _, eff := range r.Effects {
		c.mergeSingleEffectOp(effScope, eff, "", sp)
	}
}

func (c *Checker) mergeSingleEffect(fnScope *scope, eff types.Effect, sp span.Span) {
	c.mergeSingleEffectOp(fnScope, eff, "", sp)
}

func (c *Checker) mergeSingleEffectOp(fnScope *scope, eff types.Effect, op string, sp span.Span) {
	target := types.PruneRow(fnScope.fnEff)
	for _, existing := range target.Effects {
		if existing.Name == eff.Name && len(existing.Args) == len(eff.Args) {
			ok := true
			for i := range existing.Args {
				if err := c.res.Env.Unify(existing.Args[i], eff.Args[i]); err != nil {
					ok = false
					break
				}
			}
			if ok {
				if fnScope.inHandleBody {
					fnScope.effUsed = append(fnScope.effUsed, eff)
					fnScope.effUses = append(fnScope.effUses, effUse{eff: eff, op: op, sp: sp})
				}
				return
			}
		}
	}
	if target.Tail != nil {
		nv := c.res.Env.FreshRowVar(target.Tail.Level)
		target.Tail.Link = &types.Row{Effects: []types.Effect{eff}, Tail: nv}
		fnScope.effUsed = append(fnScope.effUsed, eff)
		fnScope.effUses = append(fnScope.effUses, effUse{eff: eff, op: op, sp: sp})
		return
	}
	fnScope.effUsed = append(fnScope.effUsed, eff)
	fnScope.effUses = append(fnScope.effUses, effUse{eff: eff, op: op, sp: sp})
	if fnScope.fnDecl != nil && fnScope.fnDecl.Pub && fnScope.fnDecl.Effects == nil {
		return
	}
	c.diags.Add(diag.Diagnostic{
		Severity: diag.Error,
		Code:     "E0311",
		Message:  fmt.Sprintf("effect '%s' is not declared or handled in this function", eff.Key()),
		Labels:   []diag.Label{{Span: sp, Message: "performs " + eff.Key(), Primary: true}},
		Hint:     fmt.Sprintf("handle '%s' with `handle ...:` or declare `! %s`", eff.Name, eff.Key()),
	})
}

func (c *Checker) enclosingFnScope() *scope {
	for s := c.curScope; s != nil; s = s.parent {
		if s.inFn {
			return s
		}
	}
	return nil
}

func (c *Checker) enclosingEffScope() *scope {
	for s := c.curScope; s != nil; s = s.parent {
		if s.inFn || s.inHandleBody {
			return s
		}
	}
	return nil
}

func (c *Checker) expectType(sp span.Span, want, got types.Type, ctx string) {
	if err := c.res.Env.Unify(want, got); err != nil {
		msg := err.Error()
		if ctx != "" {
			msg = fmt.Sprintf("type mismatch %s: %s", ctx, msg)
		}
		c.diags.ErrorWithLabel(sp, "E0301", msg, "found "+types.Pretty(got))
	}
}

func (c *Checker) inferExpr(e ast.Expr) types.Type {
	if e == nil {
		return types.Unit
	}
	ty := c.inferExprInner(e)
	c.res.ExprTypes[e] = ty
	return ty
}

func (c *Checker) inferExprInner(e ast.Expr) types.Type {
	switch x := e.(type) {
	case *ast.IntLit:
		return types.Int
	case *ast.FloatLit:
		return types.Float
	case *ast.BoolLit:
		return types.Bool
	case *ast.CharLit:
		return types.Char
	case *ast.StringLit:
		return types.String
	case *ast.UnitLit:
		return types.Unit
	case *ast.InterpStringExpr:
		for _, p := range x.Parts {
			if p.IsExpr {
				c.inferExpr(p.Expr)
			}
		}
		return types.String
	case *ast.ListExpr:
		elem := c.res.Env.FreshVar(c.level)
		for _, el := range x.Elems {
			et := c.inferExpr(el)
			c.expectType(el.GetSpan(), elem, et, "in list element")
		}
		return types.ListOf(elem)
	case *ast.MapExpr:
		kt := c.res.Env.FreshVar(c.level)
		vt := c.res.Env.FreshVar(c.level)
		for _, ent := range x.Entries {
			c.expectType(ent.Key.GetSpan(), kt, c.inferExpr(ent.Key), "in map key")
			c.expectType(ent.Value.GetSpan(), vt, c.inferExpr(ent.Value), "in map value")
		}
		return types.MapOf(kt, vt)
	case *ast.TupleExpr:
		elems := make([]types.Type, len(x.Elems))
		for i, el := range x.Elems {
			elems[i] = c.inferExpr(el)
		}
		return &types.Tuple{Elems: elems}
	case *ast.IdentExpr:
		if x.Name == "resume" {
			if hs := c.enclosingHandlerScope(); hs != nil && hs.resumeTy != nil {
				return hs.resumeTy
			}
		}
		if b, _, ok := c.curScope.lookup(x.Name); ok {
			ty := c.res.Env.Instantiate(b.Scheme, c.level)
			c.res.SymbolsByPos[x.Span] = SymbolInfo{Name: x.Name, Type: ty, Doc: b.Doc, DefSpan: b.DefSpan}
			return ty
		}
		if cd, ok := c.lookupCtor("", x.Name); ok {
			return c.res.Env.Instantiate(cd.Scheme, c.level)
		}
		// Module alias reference is valid as receiver of qualified access.
		if _, ok := c.curMod.Aliases[x.Name]; ok {
			return &types.Con{Name: "$module:" + x.Name}
		}
		if _, ok := c.lookupEffect(x.Name); ok {
			return &types.Con{Name: "$effect:" + x.Name}
		}
		if _, ok := c.lookupType(x.Name); ok {
			return &types.Con{Name: "$type:" + x.Name}
		}
		d := diag.Diagnostic{
			Severity: diag.Error,
			Code:     "E0302",
			Message:  fmt.Sprintf("unknown name '%s'", x.Name),
			Labels:   []diag.Label{{Span: x.Span, Message: "not found in this scope", Primary: true}},
		}
		if sug := diag.Suggest(x.Name, c.curScope.allNames()); sug != "" {
			d.Hint = fmt.Sprintf("did you mean '%s'?", sug)
		}
		c.diags.Add(d)
		return c.res.Env.FreshVar(c.level)

	case *ast.BlockExpr:
		return c.inferBlock(x)

	case *ast.UnaryExpr:
		opTy := c.inferExpr(x.Expr)
		switch x.Op {
		case "!":
			c.expectType(x.Expr.GetSpan(), types.Bool, opTy, "in unary '!'")
			return types.Bool
		case "-":
			pruned := types.Prune(opTy)
			if con, ok := pruned.(*types.Con); ok && con.Name == "Float" {
				return types.Float
			}
			c.expectType(x.Expr.GetSpan(), types.Int, opTy, "in unary '-'")
			return types.Int
		}
		return opTy

	case *ast.BinaryExpr:
		return c.inferBinary(x)

	case *ast.CallExpr:
		return c.inferCall(x)

	case *ast.FieldExpr:
		return c.inferField(x)

	case *ast.IndexExpr:
		objTy := types.Prune(c.inferExpr(x.Obj))
		idxTy := c.inferExpr(x.Index)
		if con, ok := objTy.(*types.Con); ok {
			switch con.Name {
			case "List":
				c.expectType(x.Index.GetSpan(), types.Int, idxTy, "in list index")
				return con.Args[0]
			case "Map":
				c.expectType(x.Index.GetSpan(), con.Args[0], idxTy, "in map index")
				return types.OptionOf(con.Args[1])
			case "String":
				c.expectType(x.Index.GetSpan(), types.Int, idxTy, "in string index")
				return types.String
			}
		}
		c.expectType(x.Index.GetSpan(), types.Int, idxTy, "in index expression")
		return c.res.Env.FreshVar(c.level)

	case *ast.TryExpr:
		inner := types.Prune(c.inferExpr(x.Expr))
		fnScope := c.enclosingFnScope()
		if con, ok := inner.(*types.Con); ok {
			switch con.Name {
			case "Option":
				if fnScope != nil {
					res := c.res.Env.FreshVar(c.level)
					c.expectType(x.Span, types.OptionOf(res), fnScope.fnRet, "when using '?' on Option")
				}
				return con.Args[0]
			case "Result":
				if fnScope != nil {
					res := c.res.Env.FreshVar(c.level)
					c.expectType(x.Span, types.ResultOf(res, con.Args[1]), fnScope.fnRet, "when using '?' on Result")
				}
				return con.Args[0]
			}
		}
		c.diags.ErrorWithLabel(x.Span, "E0303", "'?' requires Option[T] or Result[T, E]", "found "+types.Pretty(inner))
		return c.res.Env.FreshVar(c.level)

	case *ast.ReturnExpr:
		fnScope := c.enclosingFnScope()
		if x.Value != nil {
			vt := c.inferExpr(x.Value)
			if fnScope != nil {
				c.expectType(x.Value.GetSpan(), fnScope.fnRet, vt, "in return statement")
			}
		} else if fnScope != nil {
			c.expectType(x.Span, fnScope.fnRet, types.Unit, "in bare return")
		}
		return c.res.Env.FreshVar(c.level) // diverging

	case *ast.BreakExpr:
		if x.Value != nil {
			c.inferExpr(x.Value)
		}
		return c.res.Env.FreshVar(c.level)

	case *ast.ContinueExpr:
		return c.res.Env.FreshVar(c.level)

	case *ast.LambdaExpr:
		return c.inferLambda(x, false)

	case *ast.IfExpr:
		ct := c.inferExpr(x.Cond)
		c.expectType(x.Cond.GetSpan(), types.Bool, ct, "in if condition")
		tt := c.inferExpr(x.Then)
		if x.Else != nil {
			et := c.inferExpr(x.Else)
			c.expectType(x.Else.GetSpan(), tt, et, "in else branch")
			return tt
		}
		return types.Unit

	case *ast.MatchExpr:
		return c.inferMatch(x)

	case *ast.HandleExpr:
		return c.inferHandle(x)

	case *ast.ScopeExpr:
		s := newScope(c.curScope)
		s.inScope = true
		s.vars[x.Name] = Binding{Name: x.Name, Scheme: types.Mono(types.ScopeType()), DefSpan: x.Span}
		prev := c.curScope
		c.curScope = s
		ty := c.inferBlock(x.Body)
		c.curScope = prev
		return ty
	}
	return c.res.Env.FreshVar(c.level)
}

func (c *Checker) inferBlock(b *ast.BlockExpr) types.Type {
	prev := c.curScope
	s := newScope(prev)
	c.curScope = s
	defer func() { c.curScope = prev }()

	var last types.Type = types.Unit
	for _, st := range b.Stmts {
		switch stmt := st.(type) {
		case *ast.LetStmt:
			valTy := c.inferExpr(stmt.Value)
			if stmt.Type != nil {
				ann := c.resolveTypeExpr(stmt.Type, c.activeTPMap(), nil)
				c.expectType(stmt.Value.GetSpan(), ann, valTy, "in let binding")
				valTy = ann
			}
			c.bindPattern(stmt.Pat, valTy, stmt.Mut)
			if vp, ok := stmt.Pat.(*ast.VarPat); ok && c.lambdaMut[stmt.Value] {
				if b, found := c.curScope.vars[vp.Name]; found {
					b.CapturesMut = true
					c.curScope.vars[vp.Name] = b
				}
			}
			last = types.Unit
		case *ast.AssignStmt:
			b, declScope, ok := c.curScope.lookup(stmt.Target)
			if !ok {
				c.diags.Errorf(stmt.Span, "E0302", "cannot assign to unknown variable '%s'", stmt.Target)
			} else {
				if !b.Mut {
					c.diags.Add(diag.Diagnostic{
						Severity: diag.Error,
						Code:     "E0304",
						Message:  fmt.Sprintf("cannot reassign immutable binding '%s'", stmt.Target),
						Labels:   []diag.Label{{Span: stmt.Span, Message: "reassigned here", Primary: true}},
						Hint:     fmt.Sprintf("declare it as 'let mut %s = ...'", stmt.Target),
					})
				}
				// Concurrency safety check: forbid mutating outer variables inside spawn closure.
				if c.isCapturedAcrossSpawn(declScope) {
					c.diags.Add(diag.Diagnostic{
						Severity: diag.Error,
						Code:     "E0330",
						Message:  fmt.Sprintf("cannot mutate captured variable '%s' inside concurrent 'spawn' task", stmt.Target),
						Labels:   []diag.Label{{Span: stmt.Span, Message: "would race across threads", Primary: true}},
						Hint:     "send updates through a typed Chan[T] or return a value and call .join()",
					})
				}
				c.markLambdaMutCapture(declScope)
				vt := c.inferExpr(stmt.Value)
				c.expectType(stmt.Value.GetSpan(), b.Scheme.Body, vt, "in assignment to '"+stmt.Target+"'")
				if stmt.Op != "=" {
					targetTy := types.Prune(b.Scheme.Body)
					switch stmt.Op {
					case "+=":
						if con, ok := targetTy.(*types.Con); ok && (con.Name == "String" || con.Name == "Float" || con.Name == "Int") {
							// valid
						} else if _, isVar := targetTy.(*types.Var); !isVar {
							c.diags.ErrorWithLabel(stmt.Span, "E0301", fmt.Sprintf("operator '+=' is not supported on type %s", types.Pretty(targetTy)), "invalid compound assignment")
						}
					case "-=", "*=", "/=":
						if con, ok := targetTy.(*types.Con); ok && (con.Name == "Float" || con.Name == "Int") {
							// valid
						} else if _, isVar := targetTy.(*types.Var); !isVar {
							c.diags.ErrorWithLabel(stmt.Span, "E0301", fmt.Sprintf("operator '%s' is not supported on type %s", stmt.Op, types.Pretty(targetTy)), "invalid compound assignment")
						}
					case "%=":
						c.expectType(stmt.Span, types.Int, targetTy, "in '%='")
					}
				}
			}
			last = types.Unit
		case *ast.ForStmt:
			iterTy := types.Prune(c.inferExpr(stmt.Iter))
			var elemTy types.Type = c.res.Env.FreshVar(c.level)
			if con, ok := iterTy.(*types.Con); ok {
				switch con.Name {
				case "List", "Range", "Set":
					if len(con.Args) == 1 {
						elemTy = con.Args[0]
					}
				case "String":
					elemTy = types.String
				}
			}
			fs := newScope(c.curScope)
			fs.inLoop = true
			old := c.curScope
			c.curScope = fs
			c.bindPattern(stmt.Pat, elemTy, false)
			c.inferBlock(stmt.Body)
			c.curScope = old
			last = types.Unit
		case *ast.WhileStmt:
			ct := c.inferExpr(stmt.Cond)
			c.expectType(stmt.Cond.GetSpan(), types.Bool, ct, "in while condition")
			ws := newScope(c.curScope)
			ws.inLoop = true
			old := c.curScope
			c.curScope = ws
			c.inferBlock(stmt.Body)
			c.curScope = old
			last = types.Unit
		case *ast.ExprStmt:
			last = c.inferExpr(stmt.Expr)
		}
	}
	return last
}

func (c *Checker) markLambdaMutCapture(declScope *scope) {
	for s := c.curScope; s != nil && s != declScope; s = s.parent {
		if s.inFn && s.fnDecl == nil {
			s.vars["$captures_mut"] = Binding{Name: "$captures_mut", CapturesMut: true}
		}
	}
}

func (c *Checker) isCapturedAcrossSpawn(declScope *scope) bool {
	seenSpawn := false
	for s := c.curScope; s != nil; s = s.parent {
		if s == declScope {
			return seenSpawn
		}
		if s.inSpawn {
			seenSpawn = true
		}
	}
	return false
}

func (c *Checker) inferBinary(x *ast.BinaryExpr) types.Type {
	if x.Op == "|>" {
		// Desugar typing of `left |> f(args)` as `f(left, args)` and `left |> f` as `f(left)`.
		if call, ok := x.Right.(*ast.CallExpr); ok {
			newArgs := make([]ast.CallArg, 0, len(call.Args)+1)
			newArgs = append(newArgs, ast.CallArg{Value: x.Left, Span: x.Left.GetSpan()})
			newArgs = append(newArgs, call.Args...)
			return c.inferCall(&ast.CallExpr{Callee: call.Callee, Args: newArgs, Span: x.Span})
		}
		return c.inferCall(&ast.CallExpr{Callee: x.Right, Args: []ast.CallArg{{Value: x.Left, Span: x.Left.GetSpan()}}, Span: x.Span})
	}
	if x.Op == "??" {
		lt := types.Prune(c.inferExpr(x.Left))
		rt := c.inferExpr(x.Right)
		if con, ok := lt.(*types.Con); ok && (con.Name == "Option" || con.Name == "Result") && len(con.Args) >= 1 {
			c.expectType(x.Right.GetSpan(), con.Args[0], rt, "in '??' fallback")
			return con.Args[0]
		}
		c.expectType(x.Left.GetSpan(), types.OptionOf(rt), lt, "in '??' left-hand side")
		return rt
	}
	lt := types.Prune(c.inferExpr(x.Left))
	rt := types.Prune(c.inferExpr(x.Right))
	switch x.Op {
	case "&&", "||":
		c.expectType(x.Left.GetSpan(), types.Bool, lt, "in '"+x.Op+"'")
		c.expectType(x.Right.GetSpan(), types.Bool, rt, "in '"+x.Op+"'")
		return types.Bool
	case "==", "!=":
		c.expectType(x.Right.GetSpan(), lt, rt, "in '"+x.Op+"'")
		return types.Bool
	case "<", "<=", ">", ">=":
		c.expectType(x.Right.GetSpan(), lt, rt, "in '"+x.Op+"'")
		return types.Bool
	case "..", "..=":
		c.expectType(x.Left.GetSpan(), types.Int, lt, "in range start")
		c.expectType(x.Right.GetSpan(), types.Int, rt, "in range end")
		return types.ListOf(types.Int)
	case "+", "-", "*", "/", "%":
		if x.Op == "+" {
			if con, ok := lt.(*types.Con); ok && con.Name == "String" {
				c.expectType(x.Right.GetSpan(), types.String, rt, "in string concatenation")
				return types.String
			}
			if _, isVar := lt.(*types.Var); isVar {
				if con, ok := rt.(*types.Con); ok && con.Name == "String" {
					c.expectType(x.Left.GetSpan(), types.String, lt, "in string concatenation")
					return types.String
				}
			}
		}
		if con, ok := lt.(*types.Con); ok && con.Name == "Float" {
			c.expectType(x.Right.GetSpan(), types.Float, rt, "in float '"+x.Op+"'")
			return types.Float
		}
		if _, isVar := lt.(*types.Var); isVar {
			if con, ok := rt.(*types.Con); ok && con.Name == "Float" {
				c.expectType(x.Left.GetSpan(), types.Float, lt, "in float '"+x.Op+"'")
				return types.Float
			}
		}
		c.expectType(x.Left.GetSpan(), types.Int, lt, "in '"+x.Op+"'")
		c.expectType(x.Right.GetSpan(), types.Int, rt, "in '"+x.Op+"'")
		return types.Int
	}
	return lt
}

func (c *Checker) inferCall(x *ast.CallExpr) types.Type {
	// Case 1: Qualified call on Effect, Module, or Sum Type Constructor: `Store.get(id)`, `math.abs(-1)`, `AppError.NotFound(id)`
	if fe, ok := x.Callee.(*ast.FieldExpr); ok {
		if id, ok := fe.Obj.(*ast.IdentExpr); ok {
			// Effect operation perform: Eff.op(args)
			if ed, ok := c.lookupEffect(id.Name); ok {
				if op, ok := ed.Ops[fe.Field]; ok {
					tpMap := c.makeTypeParamMap(ed.TypeParams)
					argTypes := make([]types.Type, len(op.Params))
					for i, p := range op.Params {
						argTypes[i] = substNamedVars(p, tpMap)
					}
					retType := substNamedVars(op.Ret, tpMap)
					if len(x.Args) != len(argTypes) {
						c.diags.Errorf(x.Span, "E0305", "effect operation %s.%s expects %d argument(s), got %d", ed.Name, op.Name, len(argTypes), len(x.Args))
					} else {
						for i, arg := range x.Args {
							at := c.inferExpr(arg.Value)
							c.expectType(arg.Span, argTypes[i], at, fmt.Sprintf("in argument %d of %s.%s", i+1, ed.Name, op.Name))
						}
					}
					effArgs := make([]types.Type, len(ed.TypeParams))
					for i, tp := range ed.TypeParams {
						effArgs[i] = tpMap[tp]
					}
					c.mergeSingleEffectOp(c.enclosingFnScopeOrDummy(), types.Effect{Name: ed.Name, Args: effArgs}, op.Name, x.Span)
					return retType
				}
			}
			// Qualified sum variant constructor: AppError.NotFound(id)
			if cd, ok := c.lookupCtor(id.Name, fe.Field); ok {
				return c.checkCtorCall(cd, x)
			}
			// Module-qualified call: m.foo(args)
			if targetID, ok := c.curMod.Aliases[id.Name]; ok {
				if targetEnv := c.modEnvs[targetID]; targetEnv != nil {
					if b, ok := targetEnv.Vars[fe.Field]; ok {
						return c.checkSchemeCall(b.Scheme, x.Args, x.Span, id.Name+"."+fe.Field, false)
					}
				}
			}
		}

		// Case 2: Method call on value (built-in, impl, or UFCS)
		recvTy := c.inferExpr(fe.Obj)
		if isScopeSpawn(recvTy, fe.Field) && len(x.Args) == 1 {
			if lam, ok := x.Args[0].Value.(*ast.LambdaExpr); ok {
				lamTy := c.inferLambda(lam, true)
				if ft, ok := types.Prune(lamTy).(*types.Fn); ok {
					c.mergeEffectRow(ft.Effects, x.Span)
					return types.TaskOf(ft.Ret)
				}
			} else if id, ok := x.Args[0].Value.(*ast.IdentExpr); ok {
				if b, _, found := c.curScope.lookup(id.Name); found && b.CapturesMut {
					c.diags.Add(diag.Diagnostic{
						Severity: diag.Error,
						Code:     "E0330",
						Message:  fmt.Sprintf("cannot spawn closure '%s' that mutates a captured outer variable", id.Name),
						Labels:   []diag.Label{{Span: x.Args[0].Span, Message: "would race across threads", Primary: true}},
						Hint:     "send updates through a typed Chan[T] or return a value and call .join()",
					})
				}
			}
		}
		allArgs := append([]ast.CallArg{{Value: fe.Obj, Span: fe.Obj.GetSpan()}}, x.Args...)
		if sc, ok := c.builtinMethodScheme(recvTy, fe.Field); ok {
			return c.checkMethodCall(sc, recvTy, x.Args, x.Span, fe.Field)
		}
		if con, ok := types.Prune(recvTy).(*types.Con); ok {
			if mi, ok := c.res.Methods[con.Name+"."+fe.Field]; ok {
				return c.checkMethodCall(mi.Scheme, recvTy, x.Args, x.Span, con.Name+"."+fe.Field)
			}
		}
		// UFCS fallback to in-scope function `fe.Field(recv, args...)`
		if b, _, ok := c.curScope.lookup(fe.Field); ok && b.IsFn {
			return c.checkMethodCall(b.Scheme, recvTy, x.Args, x.Span, fe.Field)
		}
		_ = allArgs
		c.diags.ErrorWithLabel(x.Span, "E0306", fmt.Sprintf("type '%s' has no method '%s'", types.Pretty(recvTy), fe.Field), "unknown method")
		return c.res.Env.FreshVar(c.level)
	}

	// Case 3: Direct record/distinct/variant constructor call
	if id, ok := x.Callee.(*ast.IdentExpr); ok {
		if cd, ok := c.lookupCtor("", id.Name); ok {
			if _, _, hasLocal := c.curScope.lookup(id.Name); !hasLocal || !isLowerStart(id.Name) {
				return c.checkCtorCall(cd, x)
			}
		}
	}

	calleeTy := types.Prune(c.inferExpr(x.Callee))
	argTypes := make([]types.Type, len(x.Args))
	var calleeFn *types.Fn
	if fn, ok := calleeTy.(*types.Fn); ok && len(fn.Params) == len(x.Args) {
		calleeFn = fn
	}
	// Pass 1: infer non-lambda arguments and unify with expected parameter types so lambdas see resolved types.
	for i, arg := range x.Args {
		if _, isLam := arg.Value.(*ast.LambdaExpr); isLam {
			continue
		}
		at := c.inferExpr(arg.Value)
		argTypes[i] = at
		if calleeFn != nil {
			c.expectType(arg.Span, calleeFn.Params[i], at, fmt.Sprintf("in argument %d", i+1))
		}
	}
	// Pass 2: infer lambda arguments with bidirectional parameter hints.
	for i, arg := range x.Args {
		lam, isLam := arg.Value.(*ast.LambdaExpr)
		if !isLam {
			continue
		}
		var hint *types.Fn
		if calleeFn != nil {
			if pf, ok := types.Prune(calleeFn.Params[i]).(*types.Fn); ok {
				hint = pf
			}
		}
		at := c.inferLambdaWithHint(lam, false, hint)
		c.res.ExprTypes[lam] = at
		argTypes[i] = at
		if calleeFn != nil {
			c.expectType(arg.Span, calleeFn.Params[i], at, fmt.Sprintf("in argument %d", i+1))
		}
	}
	// Reject len() on concrete non-container primitive types.
	if id, ok := x.Callee.(*ast.IdentExpr); ok && id.Name == "len" && len(argTypes) == 1 {
		if con, ok := types.Prune(argTypes[0]).(*types.Con); ok {
			switch con.Name {
			case "Int", "Float", "Bool", "Char", "Unit":
				c.diags.ErrorWithLabel(x.Args[0].Span, "E0301", fmt.Sprintf("len() is not supported on type %s", con.Name), "expected String, List, Map, or Set")
			}
		}
	}
	if calleeFn != nil {
		c.mergeEffectRow(calleeFn.Effects, x.Span)
		return calleeFn.Ret
	}
	ret := c.res.Env.FreshVar(c.level)
	effRow := c.res.Env.FreshOpenRow(c.level)
	expectedFn := &types.Fn{Params: argTypes, Ret: ret, Effects: effRow}
	c.expectType(x.Span, expectedFn, calleeTy, "in function call")
	if fn, ok := types.Prune(calleeTy).(*types.Fn); ok {
		c.mergeEffectRow(fn.Effects, x.Span)
	}
	return ret
}

func (c *Checker) activeTPMap() map[string]*types.Var {
	for s := c.curScope; s != nil; s = s.parent {
		if len(s.tpMap) > 0 {
			return s.tpMap
		}
	}
	return nil
}

func (c *Checker) enclosingFnScopeOrDummy() *scope {
	if s := c.enclosingEffScope(); s != nil {
		return s
	}
	return &scope{inFn: true, fnEff: c.res.Env.FreshOpenRow(c.level)}
}

func isScopeSpawn(recv types.Type, method string) bool {
	con, ok := types.Prune(recv).(*types.Con)
	return ok && con.Name == "Scope" && method == "spawn"
}

func (c *Checker) checkCtorCall(cd *CtorDef, x *ast.CallExpr) types.Type {
	inst := c.res.Env.Instantiate(cd.Scheme, c.level)
	fnTy, ok := inst.(*types.Fn)
	if !ok {
		return inst
	}
	hasSpread := false
	posIdx := 0
	for _, arg := range x.Args {
		if arg.Spread {
			hasSpread = true
			bt := c.inferExpr(arg.Value)
			c.expectType(arg.Span, fnTy.Ret, bt, "in record update spread '..'")
			continue
		}
		if arg.Name != "" {
			idx := -1
			for i, f := range cd.Fields {
				if f.Name == arg.Name {
					idx = i
					break
				}
			}
			if idx < 0 {
				c.diags.Errorf(arg.Span, "E0307", "type '%s' has no field '%s'", cd.TypeName, arg.Name)
				c.inferExpr(arg.Value)
			} else {
				at := c.inferExpr(arg.Value)
				c.expectType(arg.Span, fnTy.Params[idx], at, "in field '"+arg.Name+"'")
			}
		} else {
			at := c.inferExpr(arg.Value)
			if posIdx < len(fnTy.Params) {
				c.expectType(arg.Span, fnTy.Params[posIdx], at, fmt.Sprintf("in argument %d of '%s'", posIdx+1, cd.Name))
			} else {
				c.diags.Errorf(arg.Span, "E0305", "constructor '%s' expects at most %d argument(s)", cd.Name, len(fnTy.Params))
			}
			posIdx++
		}
	}
	hasNamed := false
	for _, arg := range x.Args {
		if arg.Name != "" {
			hasNamed = true
		}
	}
	if !hasSpread && !hasNamed && len(x.Args) != len(fnTy.Params) {
		c.diags.Errorf(x.Span, "E0305", "constructor '%s' expects %d argument(s), got %d", cd.Name, len(fnTy.Params), len(x.Args))
	}
	return fnTy.Ret
}

func (c *Checker) checkSchemeCall(sc *types.Scheme, args []ast.CallArg, sp span.Span, name string, skipSelf bool) types.Type {
	inst := c.res.Env.Instantiate(sc, c.level)
	fnTy, ok := inst.(*types.Fn)
	if !ok {
		return inst
	}
	expected := len(fnTy.Params)
	if skipSelf {
		expected--
	}
	if len(args) != expected {
		c.diags.Errorf(sp, "E0305", "'%s' expects %d argument(s), got %d", name, expected, len(args))
		return fnTy.Ret
	}
	offset := 0
	if skipSelf {
		offset = 1
	}
	for i, arg := range args {
		at := c.inferExpr(arg.Value)
		c.expectType(arg.Span, fnTy.Params[i+offset], at, fmt.Sprintf("in argument %d of '%s'", i+1, name))
	}
	c.mergeEffectRow(fnTy.Effects, sp)
	return fnTy.Ret
}

func (c *Checker) checkMethodCall(sc *types.Scheme, recvTy types.Type, args []ast.CallArg, sp span.Span, name string) types.Type {
	inst := c.res.Env.Instantiate(sc, c.level)
	fnTy, ok := inst.(*types.Fn)
	if !ok {
		return inst
	}
	if len(fnTy.Params) == 0 {
		return fnTy.Ret
	}
	c.expectType(sp, fnTy.Params[0], recvTy, "in receiver of '"+name+"'")
	if len(args) != len(fnTy.Params)-1 {
		c.diags.Errorf(sp, "E0305", "method '%s' expects %d argument(s), got %d", name, len(fnTy.Params)-1, len(args))
		return fnTy.Ret
	}
	for i, arg := range args {
		at := c.inferExpr(arg.Value)
		c.expectType(arg.Span, fnTy.Params[i+1], at, fmt.Sprintf("in argument %d of '%s'", i+1, name))
	}
	c.mergeEffectRow(fnTy.Effects, sp)
	return fnTy.Ret
}

func (c *Checker) inferField(x *ast.FieldExpr) types.Type {
	if id, ok := x.Obj.(*ast.IdentExpr); ok {
		if cd, ok := c.lookupCtor(id.Name, x.Field); ok {
			return c.res.Env.Instantiate(cd.Scheme, c.level)
		}
		if ed, ok := c.lookupEffect(id.Name); ok {
			if _, ok := ed.Ops[x.Field]; ok {
				return &types.Con{Name: "$op:" + id.Name + "." + x.Field}
			}
		}
		if targetID, ok := c.curMod.Aliases[id.Name]; ok {
			if targetEnv := c.modEnvs[targetID]; targetEnv != nil {
				if b, ok := targetEnv.Vars[x.Field]; ok {
					return c.res.Env.Instantiate(b.Scheme, c.level)
				}
			}
		}
	}
	objTy := types.Prune(c.inferExpr(x.Obj))
	if con, ok := objTy.(*types.Con); ok {
		if td, ok := c.lookupType(con.Name); ok {
			tpMap := map[string]*types.Var{}
			typeArgMap := map[string]types.Type{}
			for i, tp := range td.TypeParams {
				if i < len(con.Args) {
					typeArgMap[tp] = con.Args[i]
				} else {
					fv := c.res.Env.FreshVar(c.level)
					tpMap[tp] = fv
					typeArgMap[tp] = fv
				}
			}
			_ = tpMap
			if td.Kind == ast.TypeRecord {
				for _, f := range td.Fields {
					if f.Name == x.Field {
						return substNamedTypes(f.Type, typeArgMap)
					}
				}
			}
			if td.Kind == ast.TypeDistinct && x.Field == "value" {
				return substNamedTypes(td.Target, typeArgMap)
			}
		}
	}
	if tup, ok := objTy.(*types.Tuple); ok {
		if len(x.Field) == 1 && x.Field[0] >= '0' && x.Field[0] <= '9' {
			idx := int(x.Field[0] - '0')
			if idx < len(tup.Elems) {
				return tup.Elems[idx]
			}
		}
	}
	c.diags.ErrorWithLabel(x.Span, "E0307", fmt.Sprintf("type '%s' has no field '%s'", types.Pretty(objTy), x.Field), "unknown field")
	return c.res.Env.FreshVar(c.level)
}

func (c *Checker) inferLambda(x *ast.LambdaExpr, isSpawn bool) types.Type {
	return c.inferLambdaWithHint(x, isSpawn, nil)
}

func (c *Checker) inferLambdaWithHint(x *ast.LambdaExpr, isSpawn bool, hint *types.Fn) types.Type {
	s := newScope(c.curScope)
	s.inSpawn = isSpawn
	s.inFn = true
	s.fnEff = c.res.Env.FreshOpenRow(c.level)
	params := make([]types.Type, len(x.Params))
	for i, p := range x.Params {
		var pt types.Type
		if p.Type != nil {
			pt = c.resolveTypeExpr(p.Type, c.activeTPMap(), nil)
		} else if hint != nil && i < len(hint.Params) {
			pt = types.Prune(hint.Params[i])
		} else {
			pt = c.res.Env.FreshVar(c.level)
		}
		params[i] = pt
		s.vars[p.Name] = Binding{Name: p.Name, Scheme: types.Mono(pt), DefSpan: p.Span}
	}
	ret := c.res.Env.FreshVar(c.level)
	s.fnRet = ret

	prev := c.curScope
	c.curScope = s
	bodyTy := c.inferExpr(x.Body)
	c.curScope = prev
	c.expectType(x.Body.GetSpan(), ret, bodyTy, "in lambda body")
	if _, cm := s.vars["$captures_mut"]; cm {
		c.lambdaMut[x] = true
	}
	return &types.Fn{Params: params, Ret: ret, Effects: s.fnEff}
}

func (c *Checker) inferMatch(x *ast.MatchExpr) types.Type {
	scrutTy := c.inferExpr(x.Scrutinee)
	resTy := c.res.Env.FreshVar(c.level)
	for _, arm := range x.Arms {
		ms := newScope(c.curScope)
		prev := c.curScope
		c.curScope = ms
		c.bindPattern(arm.Pat, scrutTy, false)
		if arm.Guard != nil {
			gt := c.inferExpr(arm.Guard)
			c.expectType(arm.Guard.GetSpan(), types.Bool, gt, "in match guard")
		}
		bt := c.inferExpr(arm.Body)
		c.curScope = prev
		c.expectType(arm.Body.GetSpan(), resTy, bt, "in match arm")
	}

	// Maranget exhaustiveness & unreachable arm check.
	exRes := exhaust.Check(scrutTy, x.Arms, c.lookupCtorsForExhaust)
	if !exRes.Exhaustive {
		c.diags.Add(diag.Diagnostic{
			Severity: diag.Error,
			Code:     "E0320",
			Message:  fmt.Sprintf("non-exhaustive match on '%s'", types.Pretty(scrutTy)),
			Labels:   []diag.Label{{Span: x.Scrutinee.GetSpan(), Message: "missing pattern: " + exRes.Missing, Primary: true}},
			Hint:     fmt.Sprintf("add a match arm for '%s:' or a wildcard '_:'", exRes.Missing),
		})
	}
	for _, idx := range exRes.Unreachable {
		if idx < len(x.Arms) {
			c.diags.Warnf(x.Arms[idx].Span, "W0321", "unreachable match arm")
		}
	}
	return resTy
}

func (c *Checker) lookupCtorsForExhaust(t types.Type) ([]exhaust.CtorInfo, bool) {
	con, ok := types.Prune(t).(*types.Con)
	if !ok {
		return nil, false
	}
	td, ok := c.lookupType(con.Name)
	if !ok || td.Kind != ast.TypeSum {
		return nil, false
	}
	typeArgMap := map[string]types.Type{}
	for i, tp := range td.TypeParams {
		if i < len(con.Args) {
			typeArgMap[tp] = con.Args[i]
		} else {
			typeArgMap[tp] = c.res.Env.FreshVar(c.level)
		}
	}
	out := make([]exhaust.CtorInfo, len(td.Variants))
	for i, v := range td.Variants {
		fnames := make([]string, len(v.Fields))
		ftypes := make([]types.Type, len(v.Fields))
		for j, f := range v.Fields {
			fnames[j] = f.Name
			ftypes[j] = substNamedTypes(f.Type, typeArgMap)
		}
		out[i] = exhaust.CtorInfo{
			Name:       td.Name + "." + v.Name,
			Arity:      len(v.Fields),
			FieldNames: fnames,
			FieldTypes: ftypes,
		}
	}
	return out, true
}

func (c *Checker) inferHandle(x *ast.HandleExpr) types.Type {
	// Evaluate handled expression under a fresh open effect row WITHOUT shadowing enclosing fnRet!
	hs := newScope(c.curScope)
	hs.inHandleBody = true
	hs.fnEff = c.res.Env.FreshOpenRow(c.level)
	prev := c.curScope
	c.curScope = hs
	exprTy := c.inferExpr(x.Expr)
	c.curScope = prev

	handledOps := map[string]map[string]bool{}
	handledEffArgs := map[string][]types.Type{}
	resTy := exprTy
	hasReturn := false
	for _, arm := range x.Arms {
		if arm.IsReturn {
			hasReturn = true
			resTy = c.res.Env.FreshVar(c.level)
			as := newScope(c.curScope)
			c.curScope = as
			if len(arm.Params) > 0 {
				c.bindPattern(arm.Params[0], exprTy, false)
			}
			bt := c.inferExpr(arm.Body)
			c.curScope = prev
			c.expectType(arm.Body.GetSpan(), resTy, bt, "in handle return arm")
		}
	}
	if !hasReturn {
		resTy = exprTy
	}

	outerEff := c.enclosingFnScopeOrDummy().fnEff
	for _, arm := range x.Arms {
		if arm.IsReturn {
			continue
		}
		if handledOps[arm.Effect] == nil {
			handledOps[arm.Effect] = map[string]bool{}
		}
		handledOps[arm.Effect][arm.Op] = true
		as := newScope(c.curScope)
		as.inHandler = true
		var opRet types.Type = c.res.Env.FreshVar(c.level)
		if ed, ok := c.lookupEffect(arm.Effect); ok {
			tpMap, exists := map[string]*types.Var{}, false
			if prevArgs, seen := handledEffArgs[arm.Effect]; seen && len(prevArgs) == len(ed.TypeParams) {
				exists = true
				for i, tp := range ed.TypeParams {
					if v, ok := prevArgs[i].(*types.Var); ok {
						tpMap[tp] = v
					}
				}
			}
			if !exists {
				tpMap = c.makeTypeParamMap(ed.TypeParams)
				effArgs := make([]types.Type, len(ed.TypeParams))
				for i, tp := range ed.TypeParams {
					effArgs[i] = tpMap[tp]
				}
				handledEffArgs[arm.Effect] = effArgs
			}
			if op, ok := ed.Ops[arm.Op]; ok {
				opRet = substNamedVars(op.Ret, tpMap)
				c.curScope = as
				for i, p := range arm.Params {
					var pt types.Type = c.res.Env.FreshVar(c.level)
					if i < len(op.Params) {
						pt = substNamedVars(op.Params[i], tpMap)
					}
					c.bindPattern(p, pt, false)
				}
			} else {
				c.diags.Errorf(arm.Span, "E0312", "effect '%s' has no operation '%s'", arm.Effect, arm.Op)
				c.curScope = as
				for _, p := range arm.Params {
					c.bindPattern(p, c.res.Env.FreshVar(c.level), false)
				}
			}
		} else {
			c.diags.Errorf(arm.Span, "E0312", "unknown effect '%s' in handle arm", arm.Effect)
			c.curScope = as
			for _, p := range arm.Params {
				c.bindPattern(p, c.res.Env.FreshVar(c.level), false)
			}
		}
		as.resumeTy = &types.Fn{Params: []types.Type{opRet}, Ret: resTy, Effects: outerEff}
		bt := c.inferExpr(arm.Body)
		c.curScope = prev
		c.expectType(arm.Body.GetSpan(), resTy, bt, "in handler arm "+arm.Effect+"."+arm.Op)
	}

	// Propagate unhandled effects (and partially-handled effects missing an op!) to enclosing scope.
	for _, use := range hs.effUses {
		ops, hasEff := handledOps[use.eff.Name]
		if !hasEff {
			c.mergeSingleEffectOp(c.enclosingFnScopeOrDummy(), use.eff, use.op, use.sp)
			continue
		}
		// Check that ALL declared operations of this effect are handled when a whole effect row
		// is merged (use.op == ""), or that the specific performed operation use.op is handled.
		allCovered := true
		if use.op != "" {
			allCovered = ops[use.op]
		} else if ed, ok := c.lookupEffect(use.eff.Name); ok && len(ed.Ops) > 0 {
			for opName := range ed.Ops {
				if !ops[opName] {
					allCovered = false
					break
				}
			}
		}
		if !allCovered {
			c.mergeSingleEffectOp(c.enclosingFnScopeOrDummy(), use.eff, use.op, use.sp)
			continue
		}
		// Unify parameterized effect type arguments between performed effect and handler arm.
		if hArgs, ok := handledEffArgs[use.eff.Name]; ok && len(hArgs) == len(use.eff.Args) {
			for i := range hArgs {
				if err := c.res.Env.Unify(hArgs[i], use.eff.Args[i]); err != nil {
					c.mergeSingleEffectOp(c.enclosingFnScopeOrDummy(), use.eff, use.op, use.sp)
					break
				}
			}
		}
	}
	return resTy
}

func (c *Checker) enclosingHandlerScope() *scope {
	for s := c.curScope; s != nil; s = s.parent {
		if s.inHandler {
			return s
		}
	}
	return nil
}

func (c *Checker) bindPattern(p ast.Pattern, ty types.Type, mut bool) {
	if p == nil {
		return
	}
	switch x := p.(type) {
	case *ast.WildPat, *ast.LitPat:
		return
	case *ast.VarPat:
		c.curScope.vars[x.Name] = Binding{Name: x.Name, Scheme: types.Mono(ty), Mut: mut, DefSpan: x.Span}
	case *ast.AsPat:
		c.curScope.vars[x.Name] = Binding{Name: x.Name, Scheme: types.Mono(ty), Mut: mut, DefSpan: x.Span}
		c.bindPattern(x.Pat, ty, mut)
	case *ast.OrPat:
		c.bindPattern(x.Left, ty, mut)
		c.bindPattern(x.Right, ty, mut)
	case *ast.TuplePat:
		var elemTys []types.Type
		if tup, ok := types.Prune(ty).(*types.Tuple); ok && len(tup.Elems) == len(x.Elems) {
			elemTys = tup.Elems
		} else {
			elemTys = make([]types.Type, len(x.Elems))
			for i := range elemTys {
				elemTys[i] = c.res.Env.FreshVar(c.level)
			}
			c.expectType(x.Span, &types.Tuple{Elems: elemTys}, ty, "in tuple pattern")
		}
		for i, el := range x.Elems {
			c.bindPattern(el, elemTys[i], mut)
		}
	case *ast.ListPat:
		elem := c.res.Env.FreshVar(c.level)
		c.expectType(x.Span, types.ListOf(elem), ty, "in list pattern")
		for _, el := range x.Elems {
			c.bindPattern(el, elem, mut)
		}
		if x.HasRest && x.Rest != "_" {
			c.curScope.vars[x.Rest] = Binding{Name: x.Rest, Scheme: types.Mono(types.ListOf(elem)), Mut: mut, DefSpan: x.Span}
		}
	case *ast.CtorPat:
		cd, ok := c.lookupCtor(x.Qual, x.Name)
		if !ok {
			c.diags.Errorf(x.Span, "E0302", "unknown constructor '%s' in pattern", x.Name)
			for _, f := range x.Fields {
				c.bindPattern(f.Pat, c.res.Env.FreshVar(c.level), mut)
			}
			return
		}
		inst := c.res.Env.Instantiate(cd.Scheme, c.level)
		var paramTys []types.Type
		var retTy types.Type
		if fn, ok := inst.(*types.Fn); ok {
			paramTys = fn.Params
			retTy = fn.Ret
		} else {
			retTy = inst
		}
		c.expectType(x.Span, retTy, ty, "in pattern '"+x.Name+"'")
		for i, f := range x.Fields {
			var ft types.Type = c.res.Env.FreshVar(c.level)
			if f.Name != "" {
				for j, cf := range cd.Fields {
					if cf.Name == f.Name && j < len(paramTys) {
						ft = paramTys[j]
						break
					}
				}
			} else if i < len(paramTys) {
				ft = paramTys[i]
			}
			c.bindPattern(f.Pat, ft, mut)
		}
	}
}

func substNamedTypes(t types.Type, typeArgMap map[string]types.Type) types.Type {
	if len(typeArgMap) == 0 {
		return t
	}
	t = types.Prune(t)
	switch x := t.(type) {
	case *types.Var:
		if rep, ok := typeArgMap[x.Name]; ok {
			return rep
		}
		return x
	case *types.Con:
		if len(x.Args) == 0 {
			return x
		}
		args := make([]types.Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = substNamedTypes(a, typeArgMap)
		}
		return &types.Con{Name: x.Name, Args: args}
	case *types.Tuple:
		elems := make([]types.Type, len(x.Elems))
		for i, a := range x.Elems {
			elems[i] = substNamedTypes(a, typeArgMap)
		}
		return &types.Tuple{Elems: elems}
	case *types.Fn:
		params := make([]types.Type, len(x.Params))
		for i, p := range x.Params {
			params[i] = substNamedTypes(p, typeArgMap)
		}
		return &types.Fn{Params: params, Ret: substNamedTypes(x.Ret, typeArgMap), Effects: x.Effects}
	}
	return t
}

func substNamedVars(t types.Type, tpMap map[string]*types.Var) types.Type {
	t = types.Prune(t)
	switch x := t.(type) {
	case *types.Var:
		if v, ok := tpMap[x.Name]; ok {
			return v
		}
		return x
	case *types.Con:
		if len(x.Args) == 0 {
			return x
		}
		args := make([]types.Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = substNamedVars(a, tpMap)
		}
		return &types.Con{Name: x.Name, Args: args}
	case *types.Tuple:
		elems := make([]types.Type, len(x.Elems))
		for i, a := range x.Elems {
			elems[i] = substNamedVars(a, tpMap)
		}
		return &types.Tuple{Elems: elems}
	case *types.Fn:
		params := make([]types.Type, len(x.Params))
		for i, p := range x.Params {
			params[i] = substNamedVars(p, tpMap)
		}
		return &types.Fn{Params: params, Ret: substNamedVars(x.Ret, tpMap), Effects: x.Effects}
	}
	return t
}

func isUpperStart(s string) bool {
	for _, r := range s {
		return unicode.IsUpper(r)
	}
	return false
}

func isLowerStart(s string) bool {
	for _, r := range s {
		return unicode.IsLower(r) || r == '_'
	}
	return false
}
