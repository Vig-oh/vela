package cgen

import (
	"fmt"
	"strings"

	"vela/internal/ast"
)

type primKind int

const (
	primNone primKind = iota
	primInt
	primFloat
	primBool
)

func (p primKind) cType() string {
	switch p {
	case primInt:
		return "int64_t"
	case primFloat:
		return "double"
	case primBool:
		return "bool"
	default:
		return ""
	}
}

func (p primKind) box(expr string) string {
	switch p {
	case primInt:
		return fmt.Sprintf("vela_int(%s)", expr)
	case primFloat:
		return fmt.Sprintf("vela_float(%s)", expr)
	case primBool:
		return fmt.Sprintf("vela_bool(%s)", expr)
	default:
		return expr
	}
}

func (p primKind) unbox(expr string) string {
	switch p {
	case primInt:
		return fmt.Sprintf("(%s).as.i", expr)
	case primFloat:
		return fmt.Sprintf("(%s).as.f", expr)
	case primBool:
		return fmt.Sprintf("((%s).as.b != 0)", expr)
	default:
		return expr
	}
}

func astPrimKind(t ast.TypeExpr) primKind {
	nt, ok := t.(*ast.NamedType)
	if !ok || len(nt.Args) > 0 {
		return primNone
	}
	switch nt.Name {
	case "Int":
		return primInt
	case "Float":
		return primFloat
	case "Bool":
		return primBool
	default:
		return primNone
	}
}

type unboxedSig struct {
	cName    string // e.g. "vfu_main_fib"
	velaName string
	params   []primKind
	ret      primKind
	decl     *ast.FnDecl
}

// analyzeUnboxed performs a fixed-point pass to discover pure monomorphic
// functions that operate exclusively on Int, Float, and Bool values.
func analyzeUnboxed(items []struct {
	name  string
	cName string
	decl  *ast.FnDecl
}) map[string]*unboxedSig {
	sigs := map[string]*unboxedSig{}
	for _, it := range items {
		d := it.decl
		if d.Body == nil || len(d.TypeParams) > 0 || len(d.Contracts) > 0 || d.Effects != nil || d.ReturnType == nil {
			continue
		}
		ret := astPrimKind(d.ReturnType)
		if ret == primNone {
			continue
		}
		params := make([]primKind, len(d.Params))
		ok := true
		for i, p := range d.Params {
			pk := astPrimKind(p.Type)
			if pk == primNone {
				ok = false
				break
			}
			params[i] = pk
		}
		if !ok {
			continue
		}
		uName := "vfu_" + strings.TrimPrefix(it.cName, "vf_")
		sigs[it.name] = &unboxedSig{
			cName:    uName,
			velaName: it.name,
			params:   params,
			ret:      ret,
			decl:     d,
		}
	}

	// Fixed-point pruning: drop any candidate whose body fails unboxed verification.
	changed := true
	for changed {
		changed = false
		for name, sig := range sigs {
			env := map[string]primKind{}
			for i, p := range sig.decl.Params {
				env[p.Name] = sig.params[i]
			}
			got, ok := checkUnboxedExpr(sig.decl.Body, env, sigs)
			if !ok || got != sig.ret {
				delete(sigs, name)
				changed = true
			}
		}
	}
	return sigs
}

func checkUnboxedExpr(e ast.Expr, env map[string]primKind, sigs map[string]*unboxedSig) (primKind, bool) {
	if e == nil {
		return primNone, false
	}
	switch x := e.(type) {
	case *ast.IntLit:
		return primInt, true
	case *ast.FloatLit:
		return primFloat, true
	case *ast.BoolLit:
		return primBool, true
	case *ast.IdentExpr:
		pk, ok := env[x.Name]
		return pk, ok
	case *ast.UnaryExpr:
		pk, ok := checkUnboxedExpr(x.Expr, env, sigs)
		if !ok {
			return primNone, false
		}
		if x.Op == "!" && pk == primBool {
			return primBool, true
		}
		if x.Op == "-" && (pk == primInt || pk == primFloat) {
			return pk, true
		}
		return primNone, false
	case *ast.BinaryExpr:
		lt, ok1 := checkUnboxedExpr(x.Left, env, sigs)
		rt, ok2 := checkUnboxedExpr(x.Right, env, sigs)
		if !ok1 || !ok2 || lt != rt {
			return primNone, false
		}
		switch x.Op {
		case "+", "-", "*", "/":
			if lt == primInt || lt == primFloat {
				return lt, true
			}
		case "%":
			if lt == primInt {
				return primInt, true
			}
		case "==", "!=", "<", "<=", ">", ">=":
			return primBool, true
		case "&&", "||":
			if lt == primBool {
				return primBool, true
			}
		}
		return primNone, false
	case *ast.IfExpr:
		ct, ok := checkUnboxedExpr(x.Cond, env, sigs)
		if !ok || ct != primBool {
			return primNone, false
		}
		tt, ok1 := checkUnboxedExpr(x.Then, env, sigs)
		if x.Else == nil {
			// Statement-form if without else inside block is checked in checkUnboxedBlock.
			return primNone, ok1
		}
		et, ok2 := checkUnboxedExpr(x.Else, env, sigs)
		if !ok1 || !ok2 || tt != et {
			return primNone, false
		}
		return tt, true
	case *ast.ReturnExpr:
		if x.Value == nil {
			return primNone, false
		}
		return checkUnboxedExpr(x.Value, env, sigs)
	case *ast.CallExpr:
		id, ok := x.Callee.(*ast.IdentExpr)
		if !ok {
			return primNone, false
		}
		sig, exists := sigs[id.Name]
		if !exists || len(x.Args) != len(sig.params) {
			return primNone, false
		}
		for i, arg := range x.Args {
			if arg.Spread || arg.Name != "" {
				return primNone, false
			}
			ak, ok := checkUnboxedExpr(arg.Value, env, sigs)
			if !ok || ak != sig.params[i] {
				return primNone, false
			}
		}
		return sig.ret, true
	case *ast.BlockExpr:
		return checkUnboxedBlock(x, env, sigs)
	}
	return primNone, false
}

func checkUnboxedBlock(b *ast.BlockExpr, outer map[string]primKind, sigs map[string]*unboxedSig) (primKind, bool) {
	env := make(map[string]primKind, len(outer))
	for k, v := range outer {
		env[k] = v
	}
	var last primKind
	for i, st := range b.Stmts {
		isLast := i == len(b.Stmts)-1
		switch s := st.(type) {
		case *ast.LetStmt:
			vp, ok := s.Pat.(*ast.VarPat)
			if !ok {
				return primNone, false
			}
			vt, ok := checkUnboxedExpr(s.Value, env, sigs)
			if !ok {
				return primNone, false
			}
			if s.Type != nil && astPrimKind(s.Type) != vt {
				return primNone, false
			}
			env[vp.Name] = vt
			last = primNone
		case *ast.AssignStmt:
			cur, exists := env[s.Target]
			if !exists {
				return primNone, false
			}
			vt, ok := checkUnboxedExpr(s.Value, env, sigs)
			if !ok || vt != cur {
				return primNone, false
			}
			if s.Op != "=" && cur == primBool {
				return primNone, false
			}
			last = primNone
		case *ast.WhileStmt:
			ct, ok := checkUnboxedExpr(s.Cond, env, sigs)
			if !ok || ct != primBool {
				return primNone, false
			}
			if !checkUnboxedStmtBlock(s.Body, env, sigs) {
				return primNone, false
			}
			last = primNone
		case *ast.ExprStmt:
			if !isLast {
				if !checkUnboxedStmtExpr(s.Expr, env, sigs) {
					return primNone, false
				}
				last = primNone
			} else {
				pk, ok := checkUnboxedExpr(s.Expr, env, sigs)
				if !ok {
					return primNone, false
				}
				last = pk
			}
		default:
			return primNone, false
		}
	}
	return last, last != primNone
}

func checkUnboxedStmtBlock(b *ast.BlockExpr, outer map[string]primKind, sigs map[string]*unboxedSig) bool {
	env := make(map[string]primKind, len(outer))
	for k, v := range outer {
		env[k] = v
	}
	for _, st := range b.Stmts {
		switch s := st.(type) {
		case *ast.LetStmt:
			vp, ok := s.Pat.(*ast.VarPat)
			if !ok {
				return false
			}
			vt, ok := checkUnboxedExpr(s.Value, env, sigs)
			if !ok {
				return false
			}
			env[vp.Name] = vt
		case *ast.AssignStmt:
			cur, ok := env[s.Target]
			if !ok {
				return false
			}
			vt, ok := checkUnboxedExpr(s.Value, env, sigs)
			if !ok || vt != cur {
				return false
			}
		case *ast.WhileStmt:
			ct, ok := checkUnboxedExpr(s.Cond, env, sigs)
			if !ok || ct != primBool || !checkUnboxedStmtBlock(s.Body, env, sigs) {
				return false
			}
		case *ast.ExprStmt:
			if !checkUnboxedStmtExpr(s.Expr, env, sigs) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func checkUnboxedStmtExpr(e ast.Expr, env map[string]primKind, sigs map[string]*unboxedSig) bool {
	switch x := e.(type) {
	case *ast.IfExpr:
		ct, ok := checkUnboxedExpr(x.Cond, env, sigs)
		if !ok || ct != primBool {
			return false
		}
		if !checkUnboxedStmtBlockOrExpr(x.Then, env, sigs) {
			return false
		}
		if x.Else != nil && !checkUnboxedStmtBlockOrExpr(x.Else, env, sigs) {
			return false
		}
		return true
	case *ast.ReturnExpr:
		if x.Value == nil {
			return false
		}
		_, ok := checkUnboxedExpr(x.Value, env, sigs)
		return ok
	case *ast.BreakExpr, *ast.ContinueExpr:
		return true
	default:
		_, ok := checkUnboxedExpr(e, env, sigs)
		return ok
	}
}

func checkUnboxedStmtBlockOrExpr(e ast.Expr, env map[string]primKind, sigs map[string]*unboxedSig) bool {
	if blk, ok := e.(*ast.BlockExpr); ok {
		return checkUnboxedStmtBlock(blk, env, sigs)
	}
	return checkUnboxedStmtExpr(e, env, sigs)
}

type unboxedEmitter struct {
	sigs   map[string]*unboxedSig
	nextID int
}

func (u *unboxedEmitter) emitProto(w *strings.Builder, sig *unboxedSig) {
	var ps []string
	for i, p := range sig.decl.Params {
		ps = append(ps, fmt.Sprintf("%s u_%s", sig.params[i].cType(), sanitize(p.Name)))
	}
	fmt.Fprintf(w, "static %s %s(%s);\n", sig.ret.cType(), sig.cName, strings.Join(ps, ", "))
}

func (u *unboxedEmitter) emitDef(w *strings.Builder, sig *unboxedSig) {
	var ps []string
	env := map[string]string{}
	for i, p := range sig.decl.Params {
		cname := "u_" + sanitize(p.Name)
		ps = append(ps, fmt.Sprintf("%s %s", sig.params[i].cType(), cname))
		env[p.Name] = cname
	}
	var body strings.Builder
	res := u.emitExpr(&body, sig.decl.Body, env, sig.ret)
	fmt.Fprintf(w, "static %s %s(%s) {\n%s    return %s;\n}\n\n", sig.ret.cType(), sig.cName, strings.Join(ps, ", "), body.String(), res)
}

func (u *unboxedEmitter) tmp() string {
	u.nextID++
	return fmt.Sprintf("_u%d", u.nextID)
}

func (u *unboxedEmitter) emitExpr(sb *strings.Builder, e ast.Expr, env map[string]string, retKind primKind) string {
	switch x := e.(type) {
	case *ast.IntLit:
		return fmt.Sprintf("%dLL", x.Value)
	case *ast.FloatLit:
		return fmt.Sprintf("%g", x.Value)
	case *ast.BoolLit:
		if x.Value {
			return "true"
		}
		return "false"
	case *ast.IdentExpr:
		return env[x.Name]
	case *ast.UnaryExpr:
		return fmt.Sprintf("(%s(%s))", x.Op, u.emitExpr(sb, x.Expr, env, retKind))
	case *ast.BinaryExpr:
		return fmt.Sprintf("((%s) %s (%s))", u.emitExpr(sb, x.Left, env, retKind), x.Op, u.emitExpr(sb, x.Right, env, retKind))
	case *ast.CallExpr:
		id := x.Callee.(*ast.IdentExpr)
		sig := u.sigs[id.Name]
		var args []string
		for _, a := range x.Args {
			args = append(args, u.emitExpr(sb, a.Value, env, sig.ret))
		}
		return fmt.Sprintf("%s(%s)", sig.cName, strings.Join(args, ", "))
	case *ast.IfExpr:
		c := u.emitExpr(sb, x.Cond, env, primBool)
		if x.Else != nil {
			res := u.tmp()
			fmt.Fprintf(sb, "    %s %s;\n", retKind.cType(), res)
			fmt.Fprintf(sb, "    if (%s) {\n", c)
			tv := u.emitExpr(sb, x.Then, env, retKind)
			fmt.Fprintf(sb, "        %s = %s;\n    } else {\n", res, tv)
			ev := u.emitExpr(sb, x.Else, env, retKind)
			fmt.Fprintf(sb, "        %s = %s;\n    }\n", res, ev)
			return res
		}
		fmt.Fprintf(sb, "    if (%s) {\n", c)
		u.emitStmtBlockOrExpr(sb, x.Then, env, retKind)
		sb.WriteString("    }\n")
		return "0"
	case *ast.ReturnExpr:
		v := u.emitExpr(sb, x.Value, env, retKind)
		fmt.Fprintf(sb, "    return %s;\n", v)
		return "0"
	case *ast.BreakExpr:
		sb.WriteString("    break;\n")
		return "0"
	case *ast.ContinueExpr:
		sb.WriteString("    continue;\n")
		return "0"
	case *ast.BlockExpr:
		return u.emitBlock(sb, x, env, retKind)
	}
	return "0"
}

func (u *unboxedEmitter) emitBlock(sb *strings.Builder, b *ast.BlockExpr, outer map[string]string, retKind primKind) string {
	env := make(map[string]string, len(outer))
	for k, v := range outer {
		env[k] = v
	}
	last := "0"
	for i, st := range b.Stmts {
		isLast := i == len(b.Stmts)-1
		switch s := st.(type) {
		case *ast.LetStmt:
			vp := s.Pat.(*ast.VarPat)
			cname := "u_" + sanitize(vp.Name) + u.tmp()
			val := u.emitExpr(sb, s.Value, env, retKind)
			ctype := "int64_t"
			if s.Type != nil {
				ctype = astPrimKind(s.Type).cType()
			} else {
				ctype = inferExprPrim(s.Value, env, u.sigs).cType()
			}
			if ctype == "" {
				ctype = "int64_t"
			}
			fmt.Fprintf(sb, "    %s %s = %s;\n", ctype, cname, val)
			env[vp.Name] = cname
		case *ast.AssignStmt:
			val := u.emitExpr(sb, s.Value, env, retKind)
			fmt.Fprintf(sb, "    %s %s %s;\n", env[s.Target], s.Op, val)
		case *ast.WhileStmt:
			sb.WriteString("    while (1) {\n")
			c := u.emitExpr(sb, s.Cond, env, primBool)
			fmt.Fprintf(sb, "        if (!(%s)) break;\n", c)
			u.emitStmtBlockOrExpr(sb, s.Body, env, retKind)
			sb.WriteString("    }\n")
		case *ast.ExprStmt:
			if !isLast {
				u.emitStmtBlockOrExpr(sb, s.Expr, env, retKind)
			} else {
				last = u.emitExpr(sb, s.Expr, env, retKind)
			}
		}
	}
	return last
}

func (u *unboxedEmitter) emitStmtBlockOrExpr(sb *strings.Builder, e ast.Expr, outer map[string]string, retKind primKind) {
	if blk, ok := e.(*ast.BlockExpr); ok {
		env := make(map[string]string, len(outer))
		for k, v := range outer {
			env[k] = v
		}
		for _, st := range blk.Stmts {
			switch s := st.(type) {
			case *ast.LetStmt:
				vp := s.Pat.(*ast.VarPat)
				cname := "u_" + sanitize(vp.Name) + u.tmp()
				val := u.emitExpr(sb, s.Value, env, retKind)
				pk := inferExprPrim(s.Value, env, u.sigs)
				if s.Type != nil {
					if tpk := astPrimKind(s.Type); tpk != primNone {
						pk = tpk
					}
				}
				fmt.Fprintf(sb, "    %s %s = %s;\n", pk.cType(), cname, val)
				env[vp.Name] = cname
			case *ast.AssignStmt:
				val := u.emitExpr(sb, s.Value, env, retKind)
				fmt.Fprintf(sb, "    %s %s %s;\n", env[s.Target], s.Op, val)
			case *ast.WhileStmt:
				sb.WriteString("    while (1) {\n")
				c := u.emitExpr(sb, s.Cond, env, primBool)
				fmt.Fprintf(sb, "        if (!(%s)) break;\n", c)
				u.emitStmtBlockOrExpr(sb, s.Body, env, retKind)
				sb.WriteString("    }\n")
			case *ast.ExprStmt:
				u.emitStmtBlockOrExpr(sb, s.Expr, env, retKind)
			}
		}
		return
	}
	v := u.emitExpr(sb, e, outer, retKind)
	if _, isIf := e.(*ast.IfExpr); !isIf {
		if _, isRet := e.(*ast.ReturnExpr); !isRet {
			if _, isBrk := e.(*ast.BreakExpr); !isBrk {
				if _, isCont := e.(*ast.ContinueExpr); !isCont {
					fmt.Fprintf(sb, "    (void)(%s);\n", v)
				}
			}
		}
	}
}

func inferExprPrim(e ast.Expr, env map[string]string, sigs map[string]*unboxedSig) primKind {
	switch x := e.(type) {
	case *ast.IntLit:
		return primInt
	case *ast.FloatLit:
		return primFloat
	case *ast.BoolLit:
		return primBool
	case *ast.BinaryExpr:
		switch x.Op {
		case "==", "!=", "<", "<=", ">", ">=", "&&", "||":
			return primBool
		default:
			return inferExprPrim(x.Left, env, sigs)
		}
	case *ast.CallExpr:
		if id, ok := x.Callee.(*ast.IdentExpr); ok {
			if sig, ok := sigs[id.Name]; ok {
				return sig.ret
			}
		}
	}
	return primInt
}
