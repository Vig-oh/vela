package cgen

import (
	"fmt"
	"strconv"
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
	cName     string // e.g. "vfu_main_fib"
	velaName  string
	params    []primKind
	ret       primKind
	decl      *ast.FnDecl
	exprTypes map[ast.Expr]primKind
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
			et := map[ast.Expr]primKind{}
			got, ok := checkUnboxedExpr(sig.decl.Body, env, sigs, sig.ret, et)
			if !ok || got != sig.ret {
				delete(sigs, name)
				changed = true
			} else {
				sig.exprTypes = et
			}
		}
	}
	return sigs
}

func checkUnboxedExpr(e ast.Expr, env map[string]primKind, sigs map[string]*unboxedSig, fnRet primKind, et map[ast.Expr]primKind) (primKind, bool) {
	if e == nil {
		return primNone, false
	}
	var pk primKind
	var ok bool
	switch x := e.(type) {
	case *ast.IntLit:
		pk, ok = primInt, true
	case *ast.FloatLit:
		pk, ok = primFloat, true
	case *ast.BoolLit:
		pk, ok = primBool, true
	case *ast.IdentExpr:
		pk, ok = env[x.Name]
	case *ast.UnaryExpr:
		inner, iok := checkUnboxedExpr(x.Expr, env, sigs, fnRet, et)
		if !iok {
			return primNone, false
		}
		if x.Op == "!" && inner == primBool {
			pk, ok = primBool, true
		} else if x.Op == "-" && (inner == primInt || inner == primFloat) {
			pk, ok = inner, true
		} else {
			return primNone, false
		}
	case *ast.BinaryExpr:
		lt, ok1 := checkUnboxedExpr(x.Left, env, sigs, fnRet, et)
		rt, ok2 := checkUnboxedExpr(x.Right, env, sigs, fnRet, et)
		if !ok1 || !ok2 || lt != rt {
			return primNone, false
		}
		switch x.Op {
		case "+", "-", "*", "/":
			if lt == primInt || lt == primFloat {
				pk, ok = lt, true
			}
		case "%":
			if lt == primInt {
				pk, ok = primInt, true
			}
		case "==", "!=", "<", "<=", ">", ">=":
			pk, ok = primBool, true
		case "&&", "||":
			if lt == primBool {
				pk, ok = primBool, true
			}
		}
	case *ast.IfExpr:
		ct, cok := checkUnboxedExpr(x.Cond, env, sigs, fnRet, et)
		if !cok || ct != primBool {
			return primNone, false
		}
		if x.Else == nil {
			return primNone, false
		}
		tt, ok1 := checkUnboxedExpr(x.Then, env, sigs, fnRet, et)
		etk, ok2 := checkUnboxedExpr(x.Else, env, sigs, fnRet, et)
		if !ok1 || !ok2 || tt == primNone || tt != etk {
			return primNone, false
		}
		pk, ok = tt, true
	case *ast.ReturnExpr:
		if x.Value == nil {
			return primNone, false
		}
		rt, rok := checkUnboxedExpr(x.Value, env, sigs, fnRet, et)
		if !rok || rt != fnRet {
			return primNone, false
		}
		pk, ok = rt, true
	case *ast.CallExpr:
		id, iok := x.Callee.(*ast.IdentExpr)
		if !iok {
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
			ak, aok := checkUnboxedExpr(arg.Value, env, sigs, fnRet, et)
			if !aok || ak != sig.params[i] {
				return primNone, false
			}
		}
		pk, ok = sig.ret, true
	case *ast.BlockExpr:
		pk, ok = checkUnboxedBlock(x, env, sigs, fnRet, et)
	default:
		return primNone, false
	}
	if ok {
		et[e] = pk
	}
	return pk, ok
}

func checkUnboxedBlock(b *ast.BlockExpr, outer map[string]primKind, sigs map[string]*unboxedSig, fnRet primKind, et map[ast.Expr]primKind) (primKind, bool) {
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
			vt, ok := checkUnboxedExpr(s.Value, env, sigs, fnRet, et)
			if !ok || vt == primNone {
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
			vt, ok := checkUnboxedExpr(s.Value, env, sigs, fnRet, et)
			if !ok || vt != cur {
				return primNone, false
			}
			if s.Op != "=" && cur == primBool {
				return primNone, false
			}
			if s.Op == "%=" && cur != primInt {
				return primNone, false
			}
			last = primNone
		case *ast.WhileStmt:
			ct, ok := checkUnboxedExpr(s.Cond, env, sigs, fnRet, et)
			if !ok || ct != primBool {
				return primNone, false
			}
			if !checkUnboxedStmtBlock(s.Body, env, sigs, fnRet, et) {
				return primNone, false
			}
			last = primNone
		case *ast.ExprStmt:
			if !isLast {
				if !checkUnboxedStmtExpr(s.Expr, env, sigs, fnRet, et) {
					return primNone, false
				}
				last = primNone
			} else {
				pk, ok := checkUnboxedExpr(s.Expr, env, sigs, fnRet, et)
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

func checkUnboxedStmtBlock(b *ast.BlockExpr, outer map[string]primKind, sigs map[string]*unboxedSig, fnRet primKind, et map[ast.Expr]primKind) bool {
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
			vt, ok := checkUnboxedExpr(s.Value, env, sigs, fnRet, et)
			if !ok || vt == primNone {
				return false
			}
			if s.Type != nil && astPrimKind(s.Type) != vt {
				return false
			}
			env[vp.Name] = vt
		case *ast.AssignStmt:
			cur, ok := env[s.Target]
			if !ok {
				return false
			}
			vt, ok := checkUnboxedExpr(s.Value, env, sigs, fnRet, et)
			if !ok || vt != cur {
				return false
			}
			if s.Op != "=" && cur == primBool {
				return false
			}
			if s.Op == "%=" && cur != primInt {
				return false
			}
		case *ast.WhileStmt:
			ct, ok := checkUnboxedExpr(s.Cond, env, sigs, fnRet, et)
			if !ok || ct != primBool || !checkUnboxedStmtBlock(s.Body, env, sigs, fnRet, et) {
				return false
			}
		case *ast.ExprStmt:
			if !checkUnboxedStmtExpr(s.Expr, env, sigs, fnRet, et) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func checkUnboxedStmtExpr(e ast.Expr, env map[string]primKind, sigs map[string]*unboxedSig, fnRet primKind, et map[ast.Expr]primKind) bool {
	switch x := e.(type) {
	case *ast.IfExpr:
		ct, ok := checkUnboxedExpr(x.Cond, env, sigs, fnRet, et)
		if !ok || ct != primBool {
			return false
		}
		if !checkUnboxedStmtBlockOrExpr(x.Then, env, sigs, fnRet, et) {
			return false
		}
		if x.Else != nil && !checkUnboxedStmtBlockOrExpr(x.Else, env, sigs, fnRet, et) {
			return false
		}
		return true
	case *ast.ReturnExpr:
		if x.Value == nil {
			return false
		}
		rt, ok := checkUnboxedExpr(x.Value, env, sigs, fnRet, et)
		return ok && rt == fnRet
	case *ast.BreakExpr, *ast.ContinueExpr:
		return true
	default:
		_, ok := checkUnboxedExpr(e, env, sigs, fnRet, et)
		return ok
	}
}

func checkUnboxedStmtBlockOrExpr(e ast.Expr, env map[string]primKind, sigs map[string]*unboxedSig, fnRet primKind, et map[ast.Expr]primKind) bool {
	if blk, ok := e.(*ast.BlockExpr); ok {
		return checkUnboxedStmtBlock(blk, env, sigs, fnRet, et)
	}
	return checkUnboxedStmtExpr(e, env, sigs, fnRet, et)
}

type unboxedEmitter struct {
	sigs   map[string]*unboxedSig
	types  map[ast.Expr]primKind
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
	u.types = sig.exprTypes
	var ps []string
	env := map[string]string{}
	for i, p := range sig.decl.Params {
		cname := "u_" + sanitize(p.Name)
		ps = append(ps, fmt.Sprintf("%s %s", sig.params[i].cType(), cname))
		env[p.Name] = cname
	}
	var body strings.Builder
	res := u.emitExpr(&body, sig.decl.Body, env)
	fmt.Fprintf(w, "static %s %s(%s) {\n%s    return %s;\n}\n\n", sig.ret.cType(), sig.cName, strings.Join(ps, ", "), body.String(), res)
}

func (u *unboxedEmitter) tmp() string {
	u.nextID++
	return fmt.Sprintf("_u%d", u.nextID)
}

func formatCFloat(v float64) string {
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") && s != "NaN" && s != "+Inf" && s != "-Inf" {
		s += ".0"
	}
	return s
}

func (u *unboxedEmitter) emitExpr(sb *strings.Builder, e ast.Expr, env map[string]string) string {
	switch x := e.(type) {
	case *ast.IntLit:
		if x.Value == -9223372036854775808 {
			return "INT64_MIN"
		}
		return fmt.Sprintf("%dLL", x.Value)
	case *ast.FloatLit:
		return formatCFloat(x.Value)
	case *ast.BoolLit:
		if x.Value {
			return "true"
		}
		return "false"
	case *ast.IdentExpr:
		return env[x.Name]
	case *ast.UnaryExpr:
		inner := u.emitExpr(sb, x.Expr, env)
		if x.Op == "-" && u.types[x.Expr] == primInt {
			return fmt.Sprintf("vela_i64_neg(%s)", inner)
		}
		return fmt.Sprintf("(%s(%s))", x.Op, inner)
	case *ast.BinaryExpr:
		lv := u.emitExpr(sb, x.Left, env)
		rv := u.emitExpr(sb, x.Right, env)
		if u.types[x.Left] == primInt {
			if x.Op == "/" {
				return fmt.Sprintf("vela_i64_div(%s, %s)", lv, rv)
			}
			if x.Op == "%" {
				return fmt.Sprintf("vela_i64_mod(%s, %s)", lv, rv)
			}
		}
		return fmt.Sprintf("((%s) %s (%s))", lv, x.Op, rv)
	case *ast.CallExpr:
		id := x.Callee.(*ast.IdentExpr)
		sig := u.sigs[id.Name]
		var args []string
		for _, a := range x.Args {
			args = append(args, u.emitExpr(sb, a.Value, env))
		}
		return fmt.Sprintf("%s(%s)", sig.cName, strings.Join(args, ", "))
	case *ast.IfExpr:
		c := u.emitExpr(sb, x.Cond, env)
		if x.Else != nil {
			res := u.tmp()
			resKind := u.types[x]
			fmt.Fprintf(sb, "    %s %s;\n", resKind.cType(), res)
			fmt.Fprintf(sb, "    if (%s) {\n", c)
			tv := u.emitExpr(sb, x.Then, env)
			fmt.Fprintf(sb, "        %s = %s;\n    } else {\n", res, tv)
			ev := u.emitExpr(sb, x.Else, env)
			fmt.Fprintf(sb, "        %s = %s;\n    }\n", res, ev)
			return res
		}
		fmt.Fprintf(sb, "    if (%s) {\n", c)
		u.emitStmtBlockOrExpr(sb, x.Then, env)
		sb.WriteString("    }\n")
		return "0"
	case *ast.ReturnExpr:
		v := u.emitExpr(sb, x.Value, env)
		fmt.Fprintf(sb, "    return %s;\n", v)
		return "0"
	case *ast.BreakExpr:
		sb.WriteString("    break;\n")
		return "0"
	case *ast.ContinueExpr:
		sb.WriteString("    continue;\n")
		return "0"
	case *ast.BlockExpr:
		return u.emitBlock(sb, x, env)
	}
	return "0"
}

func (u *unboxedEmitter) emitAssign(sb *strings.Builder, target string, op string, valExpr ast.Expr, env map[string]string) {
	val := u.emitExpr(sb, valExpr, env)
	if u.types[valExpr] == primInt {
		switch op {
		case "/=":
			fmt.Fprintf(sb, "    %s = vela_i64_div(%s, %s);\n", env[target], env[target], val)
			return
		case "%=":
			fmt.Fprintf(sb, "    %s = vela_i64_mod(%s, %s);\n", env[target], env[target], val)
			return
		}
	}
	fmt.Fprintf(sb, "    %s %s %s;\n", env[target], op, val)
}

func (u *unboxedEmitter) emitBlock(sb *strings.Builder, b *ast.BlockExpr, outer map[string]string) string {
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
			val := u.emitExpr(sb, s.Value, env)
			pk := u.types[s.Value]
			if s.Type != nil {
				if tpk := astPrimKind(s.Type); tpk != primNone {
					pk = tpk
				}
			}
			fmt.Fprintf(sb, "    %s %s = %s;\n", pk.cType(), cname, val)
			env[vp.Name] = cname
		case *ast.AssignStmt:
			u.emitAssign(sb, s.Target, s.Op, s.Value, env)
		case *ast.WhileStmt:
			sb.WriteString("    while (1) {\n")
			c := u.emitExpr(sb, s.Cond, env)
			fmt.Fprintf(sb, "        if (!(%s)) break;\n", c)
			u.emitStmtBlockOrExpr(sb, s.Body, env)
			sb.WriteString("    }\n")
		case *ast.ExprStmt:
			if !isLast {
				u.emitStmtBlockOrExpr(sb, s.Expr, env)
			} else {
				last = u.emitExpr(sb, s.Expr, env)
			}
		}
	}
	return last
}

func (u *unboxedEmitter) emitStmtBlockOrExpr(sb *strings.Builder, e ast.Expr, outer map[string]string) {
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
				val := u.emitExpr(sb, s.Value, env)
				pk := u.types[s.Value]
				if s.Type != nil {
					if tpk := astPrimKind(s.Type); tpk != primNone {
						pk = tpk
					}
				}
				fmt.Fprintf(sb, "    %s %s = %s;\n", pk.cType(), cname, val)
				env[vp.Name] = cname
			case *ast.AssignStmt:
				u.emitAssign(sb, s.Target, s.Op, s.Value, env)
			case *ast.WhileStmt:
				sb.WriteString("    while (1) {\n")
				c := u.emitExpr(sb, s.Cond, env)
				fmt.Fprintf(sb, "        if (!(%s)) break;\n", c)
				u.emitStmtBlockOrExpr(sb, s.Body, env)
				sb.WriteString("    }\n")
			case *ast.ExprStmt:
				u.emitStmtBlockOrExpr(sb, s.Expr, env)
			}
		}
		return
	}
	v := u.emitExpr(sb, e, outer)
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
