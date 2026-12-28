// Package cgen transpiles a Vela program into clean C99 source code and invokes
// GCC to produce standalone linux/amd64 native executables backed by vela_rt.c.
//
// Features:
//   - Fixed-point unboxed primitive fast paths (int64_t/double/bool) via unboxed.go
//   - Perceus-style FBIP move fast path for `xs = xs.push(elem)`
//   - VelaBox heap RC boxing for mutable captures across closures & handler arms
//   - Deterministic per-statement & per-scope RC cleanup (zero leaks under LSan)
//   - Evidence-passing tail-resumptive effects & setjmp/longjmp aborting handlers
package cgen

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	crt "vela/runtime/c"
)

// BuildOptions configures native compilation.
type BuildOptions struct {
	OutPath  string
	Release  bool
	Sanitize bool // enables -g -fsanitize=address,undefined
	KeepC    string
}

type localVar struct {
	name    string
	cName   string
	isBoxed bool // true if wrapped in VelaBox for mutable capture across closures/handlers
}

type closureDef struct {
	cFnName string
	params  []ast.Param
	body    ast.Expr
	envVars []localVar // captured locals (preserves isBoxed!)
}

type generator struct {
	prog        *resolve.Program
	checked     *typecheck.CheckResult
	diags       *diag.Bag
	release     bool
	ctors       map[string][]string // tag -> field names
	effects     map[string]bool
	modAlias    map[string]string
	fnNames     map[string]string // vela name -> C fn name
	unboxed     map[string]*unboxedSig
	globalsList []string
	closures    []*closureDef
	protos      strings.Builder
	defs        strings.Builder
	initBody    strings.Builder
	nextID      int
	scopes      [][]localVar
	tempStack   [][]string
	mutCaptured    map[string]bool
	loopDepths     []int // len(scopes) when each loop body started
	loopTempDepths []int // len(tempStack) when each loop body started
}

// EmitC generates C99 source code for prog.
func EmitC(prog *resolve.Program, checked *typecheck.CheckResult, release bool, diags *diag.Bag) (string, error) {
	g := &generator{
		prog:        prog,
		checked:     checked,
		diags:       diags,
		release:     release,
		ctors:       map[string][]string{},
		effects:     map[string]bool{},
		fnNames:     map[string]string{},
		modAlias:    map[string]string{},
		mutCaptured: map[string]bool{},
	}

	if checked != nil {
		for _, td := range checked.Types {
			switch td.Kind {
			case ast.TypeRecord:
				fs := make([]string, len(td.Fields))
				for i, f := range td.Fields {
					fs[i] = f.Name
				}
				g.ctors[td.Name] = fs
			case ast.TypeDistinct:
				g.ctors[td.Name] = []string{"value"}
			case ast.TypeSum:
				for _, v := range td.Variants {
					fs := make([]string, len(v.Fields))
					for i, f := range v.Fields {
						fs[i] = f.Name
					}
					g.ctors[td.Name+"."+v.Name] = fs
					g.ctors[v.Name] = fs
				}
			}
		}
		for eff := range checked.Effects {
			g.effects[eff] = true
		}
	}

	// Register all top-level functions and impl methods.
	type fnItem struct {
		mod   *resolve.Module
		decl  *ast.FnDecl
		name  string
		cName string
	}
	var items []fnItem
	hasMain := false
	for _, mod := range prog.Modules {
		for _, d := range mod.AST.Decls {
			switch x := d.(type) {
			case *ast.FnDecl:
				if x.Body == nil {
					continue
				}
				cn := "vf_" + sanitize(mod.Name+"_"+x.Name)
				if x.Name == "main" && mod.ID == prog.Entry.ID {
					cn = "vf_vela_main"
					hasMain = true
				}
				g.fnNames[x.Name] = cn
				g.fnNames[mod.Name+"."+x.Name] = cn
				items = append(items, fnItem{mod: mod, decl: x, name: x.Name, cName: cn})
				fmt.Fprintf(&g.protos, "static VelaVal %s(VelaClosure *_self, VelaVal *_args, int _argc);\n", cn)
			case *ast.ImplDecl:
				target := ""
				if nt, ok := x.Target.(*ast.NamedType); ok {
					target = nt.Name
				}
				for _, m := range x.Methods {
					if m.Body == nil {
						continue
					}
					cn := "vf_" + sanitize(target+"_"+m.Name)
					g.fnNames[target+"."+m.Name] = cn
					items = append(items, fnItem{mod: mod, decl: m, name: target + "." + m.Name, cName: cn})
					fmt.Fprintf(&g.protos, "static VelaVal %s(VelaClosure *_self, VelaVal *_args, int _argc);\n", cn)
				}
			}
		}
	}

	// Analyze pure monomorphic Int/Float/Bool functions for unboxed C99 fast paths.
	uCandidates := make([]struct {
		name  string
		cName string
		decl  *ast.FnDecl
	}, 0, len(items))
	for _, it := range items {
		if !strings.Contains(it.name, ".") && it.name != "main" {
			uCandidates = append(uCandidates, struct {
				name  string
				cName string
				decl  *ast.FnDecl
			}{name: it.name, cName: it.cName, decl: it.decl})
		}
	}
	g.unboxed = analyzeUnboxed(uCandidates)
	ue := &unboxedEmitter{sigs: g.unboxed}
	for _, it := range items {
		if sig, ok := g.unboxed[it.name]; ok {
			ue.emitProto(&g.protos, sig)
		}
	}
	for _, it := range items {
		if sig, ok := g.unboxed[it.name]; ok {
			ue.emitDef(&g.defs, sig)
		}
	}

	// Emit field name tables for constructors.
	var tables strings.Builder
	emittedTables := map[string]bool{}
	for tag, fields := range g.ctors {
		tname := "fields_" + sanitize(tag)
		if emittedTables[tname] || len(fields) == 0 {
			continue
		}
		emittedTables[tname] = true
		var qs []string
		for _, f := range fields {
			qs = append(qs, cStr(f))
		}
		fmt.Fprintf(&tables, "static const char *%s[] = {%s};\n", tname, strings.Join(qs, ", "))
	}

	// Compile global let initializers.
	for _, mod := range prog.Modules {
		g.modAlias = mod.Imports
		for _, d := range mod.AST.Decls {
			ld, ok := d.(*ast.LetDecl)
			if !ok {
				continue
			}
			cn := "vg_" + sanitize(ld.Name)
			fmt.Fprintf(&g.protos, "static VelaVal %s;\n", cn)
			g.fnNames["$global:"+ld.Name] = cn
			g.globalsList = append(g.globalsList, cn)
			g.pushTemps()
			var sb strings.Builder
			expr := g.emitExpr(&sb, ld.Value)
			fmt.Fprintf(&sb, "    %s = vela_retain(%s);\n", cn, expr)
			g.popReleaseTemps(&sb)
			g.initBody.WriteString(sb.String())
		}
	}

	// Emit all top-level functions.
	for _, it := range items {
		g.modAlias = it.mod.Imports
		if sig, ok := g.unboxed[it.name]; ok {
			g.emitUnboxedWrapper(it.cName, sig)
		} else {
			g.emitFn(it.cName, it.decl)
		}
	}

	// Emit lambda-lifted closures (loop because emitting a closure may discover nested closures!).
	for i := 0; i < len(g.closures); i++ {
		cl := g.closures[i]
		g.emitClosureFn(cl)
	}

	if diags.HasErrors() {
		return "", fmt.Errorf("native codegen failed with %d error(s)", diags.ErrorCount())
	}

	var out strings.Builder
	out.WriteString("/* Generated by Vela C99 backend — do not edit manually */\n")
	out.WriteString("#include \"vela_rt.h\"\n")
	out.WriteString("#include <math.h>\n\n")
	out.WriteString(tables.String())
	out.WriteString("\n")
	out.WriteString(g.protos.String())
	out.WriteString("\n")
	out.WriteString(g.defs.String())
	out.WriteString("\nint main(int argc, char **argv) {\n")
	out.WriteString("    vela_rt_init(argc, argv);\n")
	out.WriteString(g.initBody.String())
	if hasMain {
		out.WriteString("    VelaVal _mres = vf_vela_main(NULL, NULL, 0);\n")
		out.WriteString("    vela_release(_mres);\n")
	}
	for _, gn := range g.globalsList {
		fmt.Fprintf(&out, "    vela_release(%s);\n", gn)
	}
	out.WriteString("    vela_rt_shutdown();\n")
	out.WriteString("    return 0;\n")
	out.WriteString("}\n")
	return out.String(), nil
}

// Build compiles a Vela program to a native executable using GCC.
func Build(prog *resolve.Program, checked *typecheck.CheckResult, opts BuildOptions, diags *diag.Bag) error {
	cSrc, err := EmitC(prog, checked, opts.Release, diags)
	if err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp("", "vela_build_*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	rtH := filepath.Join(tmpDir, "vela_rt.h")
	rtC := filepath.Join(tmpDir, "vela_rt.c")
	mainC := filepath.Join(tmpDir, "main.c")
	if err := os.WriteFile(rtH, []byte(crt.Header), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(rtC, []byte(crt.Source), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(mainC, []byte(cSrc), 0644); err != nil {
		return err
	}
	if opts.KeepC != "" {
		_ = os.WriteFile(opts.KeepC, []byte(cSrc), 0644)
	}

	outPath := opts.OutPath
	if outPath == "" {
		outPath = strings.TrimSuffix(filepath.Base(prog.Entry.File.Name), ".vela")
	}
	args := []string{"-std=c99", "-I" + tmpDir}
	if opts.Sanitize {
		args = append(args, "-g", "-O1", "-fsanitize=address,undefined", "-fno-omit-frame-pointer")
	} else if opts.Release {
		args = append(args, "-O3", "-DVELA_RELEASE", "-DNDEBUG")
	} else {
		args = append(args, "-O2")
	}
	args = append(args, mainC, rtC, "-pthread", "-lm", "-o", outPath)

	cmd := exec.Command("gcc", args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("gcc failed: %v\n%s", err, string(output))
	}
	return nil
}

func (g *generator) tmp() string {
	g.nextID++
	return fmt.Sprintf("_t%d", g.nextID)
}

func (g *generator) pushTemps() {
	g.tempStack = append(g.tempStack, nil)
}

func (g *generator) releaseTempsList(sb *strings.Builder, temps []string) {
	for i := len(temps) - 1; i >= 0; i-- {
		fmt.Fprintf(sb, "    vela_release(%s);\n", temps[i])
	}
}

func (g *generator) popReleaseTemps(sb *strings.Builder) {
	if len(g.tempStack) == 0 {
		return
	}
	temps := g.tempStack[len(g.tempStack)-1]
	g.tempStack = g.tempStack[:len(g.tempStack)-1]
	g.releaseTempsList(sb, temps)
}

// track saves a freshly-owned heap VelaVal into a temp variable and registers it
// for deterministic release when the enclosing temp frame exits.
func (g *generator) track(sb *strings.Builder, expr string) string {
	if len(g.tempStack) == 0 {
		return expr
	}
	t := g.tmp()
	fmt.Fprintf(sb, "    VelaVal %s = %s;\n", t, expr)
	top := len(g.tempStack) - 1
	g.tempStack[top] = append(g.tempStack[top], t)
	return t
}

func (g *generator) pushScope() {
	g.scopes = append(g.scopes, nil)
}

func (g *generator) popReleaseScope(sb *strings.Builder) {
	if len(g.scopes) == 0 {
		return
	}
	vars := g.scopes[len(g.scopes)-1]
	g.scopes = g.scopes[:len(g.scopes)-1]
	for i := len(vars) - 1; i >= 0; i-- {
		fmt.Fprintf(sb, "    vela_release(%s);\n", vars[i].cName)
	}
}

// releaseAllActive emits releases for all active temps and locals (used before early `return`).
func (g *generator) releaseAllActive(sb *strings.Builder) {
	for ti := len(g.tempStack) - 1; ti >= 0; ti-- {
		g.releaseTempsList(sb, g.tempStack[ti])
	}
	for si := len(g.scopes) - 1; si >= 0; si-- {
		vars := g.scopes[si]
		for i := len(vars) - 1; i >= 0; i-- {
			fmt.Fprintf(sb, "    vela_release(%s);\n", vars[i].cName)
		}
	}
}

func (g *generator) releaseLoopActive(sb *strings.Builder) {
	if len(g.loopTempDepths) > 0 {
		tt := g.loopTempDepths[len(g.loopTempDepths)-1]
		for ti := len(g.tempStack) - 1; ti >= tt; ti-- {
			g.releaseTempsList(sb, g.tempStack[ti])
		}
	}
	if len(g.loopDepths) == 0 {
		return
	}
	target := g.loopDepths[len(g.loopDepths)-1]
	for si := len(g.scopes) - 1; si >= target; si-- {
		vars := g.scopes[si]
		for i := len(vars) - 1; i >= 0; i-- {
			fmt.Fprintf(sb, "    vela_release(%s);\n", vars[i].cName)
		}
	}
}

func (g *generator) declare(name string, boxed bool) localVar {
	lv := localVar{name: name, cName: "v_" + sanitize(name) + fmt.Sprintf("_%d", g.nextID), isBoxed: boxed}
	g.nextID++
	if len(g.scopes) > 0 {
		g.scopes[len(g.scopes)-1] = append(g.scopes[len(g.scopes)-1], lv)
	}
	return lv
}

func (g *generator) lookup(name string) (localVar, bool) {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		for j := len(g.scopes[i]) - 1; j >= 0; j-- {
			if g.scopes[i][j].name == name {
				return g.scopes[i][j], true
			}
		}
	}
	return localVar{}, false
}

// collectMutCaptured finds any local variable reassigned inside a nested LambdaExpr or HandleArm.
func collectMutCaptured(root ast.Expr) map[string]bool {
	out := map[string]bool{}
	var walk func(e ast.Expr, nestedBound map[string]bool, inNested bool)
	walk = func(e ast.Expr, nestedBound map[string]bool, inNested bool) {
		if e == nil {
			return
		}
		switch x := e.(type) {
		case *ast.BlockExpr:
			nb := copySet(nestedBound)
			for _, st := range x.Stmts {
				switch s := st.(type) {
				case *ast.LetStmt:
					walk(s.Value, nb, inNested)
					if inNested {
						collectPatVars(s.Pat, nb)
					}
				case *ast.AssignStmt:
					if inNested && !nb[s.Target] {
						out[s.Target] = true
					}
					walk(s.Value, nb, inNested)
				case *ast.ForStmt:
					walk(s.Iter, nb, inNested)
					inner := copySet(nb)
					if inNested {
						collectPatVars(s.Pat, inner)
					}
					walk(s.Body, inner, inNested)
				case *ast.WhileStmt:
					walk(s.Cond, nb, inNested)
					walk(s.Body, nb, inNested)
				case *ast.ExprStmt:
					walk(s.Expr, nb, inNested)
				}
			}
		case *ast.LambdaExpr:
			inner := copySet(nestedBound)
			for _, p := range x.Params {
				inner[p.Name] = true
			}
			walk(x.Body, inner, true)
		case *ast.HandleExpr:
			walk(x.Expr, nestedBound, inNested)
			for _, arm := range x.Arms {
				inner := copySet(nestedBound)
				for _, p := range arm.Params {
					collectPatVars(p, inner)
				}
				walk(arm.Body, inner, true)
			}
		case *ast.IfExpr:
			walk(x.Cond, nestedBound, inNested)
			walk(x.Then, nestedBound, inNested)
			walk(x.Else, nestedBound, inNested)
		case *ast.MatchExpr:
			walk(x.Scrutinee, nestedBound, inNested)
			for _, arm := range x.Arms {
				inner := copySet(nestedBound)
				if inNested {
					collectPatVars(arm.Pat, inner)
				}
				walk(arm.Guard, inner, inNested)
				walk(arm.Body, inner, inNested)
			}
		case *ast.BinaryExpr:
			walk(x.Left, nestedBound, inNested)
			walk(x.Right, nestedBound, inNested)
		case *ast.UnaryExpr:
			walk(x.Expr, nestedBound, inNested)
		case *ast.CallExpr:
			walk(x.Callee, nestedBound, inNested)
			for _, a := range x.Args {
				walk(a.Value, nestedBound, inNested)
			}
		case *ast.FieldExpr:
			walk(x.Obj, nestedBound, inNested)
		case *ast.IndexExpr:
			walk(x.Obj, nestedBound, inNested)
			walk(x.Index, nestedBound, inNested)
		case *ast.TryExpr:
			walk(x.Expr, nestedBound, inNested)
		case *ast.ReturnExpr:
			walk(x.Value, nestedBound, inNested)
		case *ast.ListExpr:
			for _, el := range x.Elems {
				walk(el, nestedBound, inNested)
			}
		case *ast.TupleExpr:
			for _, el := range x.Elems {
				walk(el, nestedBound, inNested)
			}
		case *ast.MapExpr:
			for _, ent := range x.Entries {
				walk(ent.Key, nestedBound, inNested)
				walk(ent.Value, nestedBound, inNested)
			}
		case *ast.InterpStringExpr:
			for _, p := range x.Parts {
				if p.IsExpr {
					walk(p.Expr, nestedBound, inNested)
				}
			}
		case *ast.ScopeExpr:
			inner := copySet(nestedBound)
			if inNested {
				inner[x.Name] = true
			}
			walk(x.Body, inner, inNested)
		}
	}
	walk(root, map[string]bool{}, false)
	return out
}

func (g *generator) emitUnboxedWrapper(cName string, sig *unboxedSig) {
	var args []string
	for i, pk := range sig.params {
		args = append(args, pk.unbox(fmt.Sprintf("((%d < _argc) ? _args[%d] : vela_unit())", i, i)))
	}
	call := fmt.Sprintf("%s(%s)", sig.cName, strings.Join(args, ", "))
	fmt.Fprintf(&g.defs, "static VelaVal %s(VelaClosure *_self, VelaVal *_args, int _argc) {\n    (void)_self; (void)_args; (void)_argc;\n    return %s;\n}\n\n", cName, sig.ret.box(call))
}

func (g *generator) emitFn(cName string, decl *ast.FnDecl) {
	g.scopes = nil
	g.tempStack = nil
	g.loopDepths = nil
	g.loopTempDepths = nil
	g.mutCaptured = collectMutCaptured(decl.Body)
	g.pushScope()
	g.pushTemps()
	var body strings.Builder
	body.WriteString("    (void)_self; (void)_args; (void)_argc;\n")
	for i, p := range decl.Params {
		boxed := g.mutCaptured[p.Name]
		lv := g.declare(p.Name, boxed)
		if boxed {
			fmt.Fprintf(&body, "    VelaVal %s = vela_box_new((%d < _argc) ? _args[%d] : vela_unit());\n", lv.cName, i, i)
		} else {
			fmt.Fprintf(&body, "    VelaVal %s = (%d < _argc) ? vela_retain(_args[%d]) : vela_unit();\n", lv.cName, i, i)
		}
	}
	if !g.release {
		for _, con := range decl.Contracts {
			if !con.IsEnsures {
				g.pushTemps()
				ce := g.emitExpr(&body, con.Expr)
				msg := fmt.Sprintf("requires contract failed in '%s'", decl.Name)
				fmt.Fprintf(&body, "    vela_assert(%s, %s);\n", ce, cStr(msg))
				g.popReleaseTemps(&body)
			}
		}
	}
	res := g.emitExpr(&body, decl.Body)
	retVar := g.tmp()
	fmt.Fprintf(&body, "    VelaVal %s = vela_retain(%s);\n", retVar, res)
	if !g.release {
		for _, con := range decl.Contracts {
			if con.IsEnsures {
				g.pushTemps()
				if lam, ok := con.Expr.(*ast.LambdaExpr); ok && len(lam.Params) == 1 {
					lamExpr := g.emitExpr(&body, lam)
					cRes := g.track(&body, fmt.Sprintf("vela_call(%s, &%s, 1)", lamExpr, retVar))
					msg := fmt.Sprintf("ensures contract failed in '%s'", decl.Name)
					fmt.Fprintf(&body, "    vela_assert(%s, %s);\n", cRes, cStr(msg))
				} else {
					ce := g.emitExpr(&body, con.Expr)
					msg := fmt.Sprintf("ensures contract failed in '%s'", decl.Name)
					fmt.Fprintf(&body, "    vela_assert(%s, %s);\n", ce, cStr(msg))
				}
				g.popReleaseTemps(&body)
			}
		}
	}
	g.popReleaseTemps(&body)
	g.popReleaseScope(&body)
	fmt.Fprintf(&body, "    return %s;\n", retVar)

	fmt.Fprintf(&g.defs, "static VelaVal %s(VelaClosure *_self, VelaVal *_args, int _argc) {\n%s}\n\n", cName, body.String())
}

func (g *generator) emitClosureFn(cl *closureDef) {
	savedScopes := g.scopes
	savedTemps := g.tempStack
	savedMut := g.mutCaptured
	savedLoops := g.loopDepths
	savedLoopTemps := g.loopTempDepths

	g.scopes = nil
	g.tempStack = nil
	g.loopDepths = nil
	g.loopTempDepths = nil
	g.mutCaptured = collectMutCaptured(cl.body)
	g.pushScope()
	g.pushTemps()

	var body strings.Builder
	body.WriteString("    (void)_self; (void)_args; (void)_argc;\n")
	for i, ev := range cl.envVars {
		lv := localVar{name: ev.name, cName: "env_" + sanitize(ev.name) + fmt.Sprintf("_%d", i), isBoxed: ev.isBoxed}
		g.scopes[0] = append(g.scopes[0], lv)
		fmt.Fprintf(&body, "    VelaVal %s = vela_retain(_self->env[%d]);\n", lv.cName, i)
	}
	for i, p := range cl.params {
		boxed := g.mutCaptured[p.Name]
		lv := g.declare(p.Name, boxed)
		if boxed {
			fmt.Fprintf(&body, "    VelaVal %s = vela_box_new((%d < _argc) ? _args[%d] : vela_unit());\n", lv.cName, i, i)
		} else {
			fmt.Fprintf(&body, "    VelaVal %s = (%d < _argc) ? vela_retain(_args[%d]) : vela_unit();\n", lv.cName, i, i)
		}
	}
	res := g.emitExpr(&body, cl.body)
	retVar := g.tmp()
	fmt.Fprintf(&body, "    VelaVal %s = vela_retain(%s);\n", retVar, res)
	g.popReleaseTemps(&body)
	g.popReleaseScope(&body)
	fmt.Fprintf(&body, "    return %s;\n", retVar)

	g.scopes = savedScopes
	g.tempStack = savedTemps
	g.mutCaptured = savedMut
	g.loopDepths = savedLoops
	g.loopTempDepths = savedLoopTemps

	fmt.Fprintf(&g.defs, "static VelaVal %s(VelaClosure *_self, VelaVal *_args, int _argc) {\n%s}\n\n", cl.cFnName, body.String())
}

func (g *generator) collectFreeVars(e ast.Expr, bound map[string]bool, out map[string]localVar) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ast.IdentExpr:
		if !bound[x.Name] {
			if lv, ok := g.lookup(x.Name); ok {
				out[x.Name] = lv
			}
		}
	case *ast.BlockExpr:
		local := copySet(bound)
		for _, st := range x.Stmts {
			switch s := st.(type) {
			case *ast.LetStmt:
				g.collectFreeVars(s.Value, local, out)
				collectPatVars(s.Pat, local)
			case *ast.AssignStmt:
				if !local[s.Target] {
					if lv, ok := g.lookup(s.Target); ok {
						out[s.Target] = lv
					}
				}
				g.collectFreeVars(s.Value, local, out)
			case *ast.ForStmt:
				g.collectFreeVars(s.Iter, local, out)
				inner := copySet(local)
				collectPatVars(s.Pat, inner)
				g.collectFreeVars(s.Body, inner, out)
			case *ast.WhileStmt:
				g.collectFreeVars(s.Cond, local, out)
				g.collectFreeVars(s.Body, local, out)
			case *ast.ExprStmt:
				g.collectFreeVars(s.Expr, local, out)
			}
		}
	case *ast.BinaryExpr:
		g.collectFreeVars(x.Left, bound, out)
		g.collectFreeVars(x.Right, bound, out)
	case *ast.UnaryExpr:
		g.collectFreeVars(x.Expr, bound, out)
	case *ast.CallExpr:
		g.collectFreeVars(x.Callee, bound, out)
		for _, a := range x.Args {
			g.collectFreeVars(a.Value, bound, out)
		}
	case *ast.FieldExpr:
		g.collectFreeVars(x.Obj, bound, out)
	case *ast.IndexExpr:
		g.collectFreeVars(x.Obj, bound, out)
		g.collectFreeVars(x.Index, bound, out)
	case *ast.TryExpr:
		g.collectFreeVars(x.Expr, bound, out)
	case *ast.ReturnExpr:
		g.collectFreeVars(x.Value, bound, out)
	case *ast.ListExpr:
		for _, el := range x.Elems {
			g.collectFreeVars(el, bound, out)
		}
	case *ast.TupleExpr:
		for _, el := range x.Elems {
			g.collectFreeVars(el, bound, out)
		}
	case *ast.MapExpr:
		for _, ent := range x.Entries {
			g.collectFreeVars(ent.Key, bound, out)
			g.collectFreeVars(ent.Value, bound, out)
		}
	case *ast.InterpStringExpr:
		for _, p := range x.Parts {
			if p.IsExpr {
				g.collectFreeVars(p.Expr, bound, out)
			}
		}
	case *ast.IfExpr:
		g.collectFreeVars(x.Cond, bound, out)
		g.collectFreeVars(x.Then, bound, out)
		g.collectFreeVars(x.Else, bound, out)
	case *ast.MatchExpr:
		g.collectFreeVars(x.Scrutinee, bound, out)
		for _, arm := range x.Arms {
			inner := copySet(bound)
			collectPatVars(arm.Pat, inner)
			g.collectFreeVars(arm.Guard, inner, out)
			g.collectFreeVars(arm.Body, inner, out)
		}
	case *ast.LambdaExpr:
		inner := copySet(bound)
		for _, p := range x.Params {
			inner[p.Name] = true
		}
		g.collectFreeVars(x.Body, inner, out)
	case *ast.HandleExpr:
		g.collectFreeVars(x.Expr, bound, out)
		for _, arm := range x.Arms {
			inner := copySet(bound)
			for _, p := range arm.Params {
				collectPatVars(p, inner)
			}
			inner["resume"] = true
			g.collectFreeVars(arm.Body, inner, out)
		}
	case *ast.ScopeExpr:
		inner := copySet(bound)
		inner[x.Name] = true
		g.collectFreeVars(x.Body, inner, out)
	}
}

func collectPatVars(p ast.Pattern, set map[string]bool) {
	switch x := p.(type) {
	case *ast.VarPat:
		set[x.Name] = true
	case *ast.AsPat:
		set[x.Name] = true
		collectPatVars(x.Pat, set)
	case *ast.OrPat:
		collectPatVars(x.Left, set)
		collectPatVars(x.Right, set)
	case *ast.TuplePat:
		for _, el := range x.Elems {
			collectPatVars(el, set)
		}
	case *ast.ListPat:
		for _, el := range x.Elems {
			collectPatVars(el, set)
		}
		if x.HasRest && x.Rest != "_" {
			set[x.Rest] = true
		}
	case *ast.CtorPat:
		for _, f := range x.Fields {
			collectPatVars(f.Pat, set)
		}
	}
}

func copySet(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (g *generator) makeClosure(sb *strings.Builder, params []ast.Param, body ast.Expr) string {
	bound := map[string]bool{}
	for _, p := range params {
		bound[p.Name] = true
	}
	freeMap := map[string]localVar{}
	g.collectFreeVars(body, bound, freeMap)
	var envVars []localVar
	for _, lv := range freeMap {
		envVars = append(envVars, lv)
	}
	cFnName := fmt.Sprintf("vf_closure_%d", len(g.closures)+1)
	g.closures = append(g.closures, &closureDef{
		cFnName: cFnName,
		params:  params,
		body:    body,
		envVars: envVars,
	})
	fmt.Fprintf(&g.protos, "static VelaVal %s(VelaClosure *_self, VelaVal *_args, int _argc);\n", cFnName)
	if len(envVars) == 0 {
		return g.track(sb, fmt.Sprintf("vela_closure_new(%s, 0, NULL)", cFnName))
	}
	earr := g.tmp()
	var vals []string
	for _, ev := range envVars {
		vals = append(vals, ev.cName)
	}
	fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", earr, strings.Join(vals, ", "))
	return g.track(sb, fmt.Sprintf("vela_closure_new(%s, %d, %s)", cFnName, len(envVars), earr))
}

func (g *generator) emitExpr(sb *strings.Builder, e ast.Expr) string {
	if e == nil {
		return "vela_unit()"
	}
	switch x := e.(type) {
	case *ast.IntLit:
		return fmt.Sprintf("vela_int(%dLL)", x.Value)
	case *ast.FloatLit:
		return fmt.Sprintf("vela_float(%g)", x.Value)
	case *ast.BoolLit:
		return fmt.Sprintf("vela_bool(%t)", x.Value)
	case *ast.CharLit:
		return fmt.Sprintf("vela_char(%d)", int32(x.Value))
	case *ast.StringLit:
		return g.track(sb, fmt.Sprintf("vela_str_lit(%s)", cStr(x.Value)))
	case *ast.UnitLit:
		return "vela_unit()"
	case *ast.InterpStringExpr:
		if len(x.Parts) == 0 {
			return g.track(sb, "vela_str_lit(\"\")")
		}
		var acc string
		for i, p := range x.Parts {
			var part string
			if p.IsExpr {
				part = g.emitExpr(sb, p.Expr)
			} else {
				part = g.track(sb, fmt.Sprintf("vela_str_lit(%s)", cStr(p.Text)))
			}
			if i == 0 {
				acc = g.track(sb, fmt.Sprintf("vela_to_string(%s)", part))
			} else {
				acc = g.track(sb, fmt.Sprintf("vela_concat(%s, %s)", acc, part))
			}
		}
		return acc
	case *ast.IdentExpr:
		if lv, ok := g.lookup(x.Name); ok {
			if lv.isBoxed {
				return g.track(sb, fmt.Sprintf("vela_box_get(%s)", lv.cName))
			}
			return g.track(sb, fmt.Sprintf("vela_retain(%s)", lv.cName))
		}
		if gn, ok := g.fnNames["$global:"+x.Name]; ok {
			return g.track(sb, fmt.Sprintf("vela_retain(%s)", gn))
		}
		if fields, ok := g.ctors[x.Name]; ok && len(fields) == 0 {
			return g.track(sb, fmt.Sprintf("vela_ctor_new(%s, 0, NULL, NULL)", cStr(g.canonicalTag(x.Name))))
		}
		if cn, ok := g.fnNames[x.Name]; ok {
			return g.track(sb, fmt.Sprintf("vela_closure_new(%s, 0, NULL)", cn))
		}
		return "vela_unit()"
	case *ast.ListExpr:
		if len(x.Elems) == 0 {
			return g.track(sb, "vela_list_new(4)")
		}
		arr := g.tmp()
		var elems []string
		for _, el := range x.Elems {
			elems = append(elems, g.emitExpr(sb, el))
		}
		fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(elems, ", "))
		return g.track(sb, fmt.Sprintf("vela_list_from(%s, %d)", arr, len(elems)))
	case *ast.TupleExpr:
		arr := g.tmp()
		var elems []string
		for _, el := range x.Elems {
			elems = append(elems, g.emitExpr(sb, el))
		}
		fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(elems, ", "))
		return g.track(sb, fmt.Sprintf("vela_tuple_new(%d, %s)", len(elems), arr))
	case *ast.MapExpr:
		res := g.track(sb, fmt.Sprintf("vela_map_new(%d)", len(x.Entries)+4))
		for _, ent := range x.Entries {
			k := g.emitExpr(sb, ent.Key)
			v := g.emitExpr(sb, ent.Value)
			res = g.track(sb, fmt.Sprintf("vela_map_insert(%s, %s, %s)", res, k, v))
		}
		return res
	case *ast.BlockExpr:
		return g.emitBlock(sb, x)
	case *ast.UnaryExpr:
		v := g.emitExpr(sb, x.Expr)
		if x.Op == "-" {
			return g.track(sb, fmt.Sprintf("vela_neg(%s)", v))
		}
		return g.track(sb, fmt.Sprintf("vela_not(%s)", v))
	case *ast.BinaryExpr:
		return g.emitBinary(sb, x)
	case *ast.CallExpr:
		return g.emitCall(sb, x)
	case *ast.FieldExpr:
		if id, ok := x.Obj.(*ast.IdentExpr); ok {
			tag := id.Name + "." + x.Field
			if fields, ok := g.ctors[tag]; ok && len(fields) == 0 {
				return g.track(sb, fmt.Sprintf("vela_ctor_new(%s, 0, NULL, NULL)", cStr(tag)))
			}
		}
		obj := g.emitExpr(sb, x.Obj)
		return g.track(sb, fmt.Sprintf("vela_get_field(%s, %s)", obj, cStr(x.Field)))
	case *ast.IndexExpr:
		return g.track(sb, fmt.Sprintf("vela_index(%s, %s)", g.emitExpr(sb, x.Obj), g.emitExpr(sb, x.Index)))
	case *ast.TryExpr:
		v := g.emitExpr(sb, x.Expr)
		tmp := g.tmp()
		fmt.Fprintf(sb, "    VelaVal %s = %s;\n", tmp, v)
		fmt.Fprintf(sb, "    if (!vela_match_tag(%s, \"Result.Ok\") && !vela_match_tag(%s, \"Option.Some\")) {\n", tmp, tmp)
		ret := g.tmp()
		fmt.Fprintf(sb, "        VelaVal %s = vela_retain(%s);\n", ret, tmp)
		g.releaseAllActive(sb)
		fmt.Fprintf(sb, "        return %s;\n    }\n", ret)
		return g.track(sb, fmt.Sprintf("vela_extract(%s, 0)", tmp))
	case *ast.ReturnExpr:
		val := g.emitExpr(sb, x.Value)
		ret := g.tmp()
		fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", ret, val)
		g.releaseAllActive(sb)
		fmt.Fprintf(sb, "    return %s;\n", ret)
		return "vela_unit()"
	case *ast.BreakExpr:
		g.releaseLoopActive(sb)
		sb.WriteString("    break;\n")
		return "vela_unit()"
	case *ast.ContinueExpr:
		g.releaseLoopActive(sb)
		sb.WriteString("    continue;\n")
		return "vela_unit()"
	case *ast.LambdaExpr:
		return g.makeClosure(sb, x.Params, x.Body)
	case *ast.IfExpr:
		cond := g.emitExpr(sb, x.Cond)
		res := g.track(sb, "vela_unit()")
		fmt.Fprintf(sb, "    if (%s.as.b) {\n", cond)
		var tb strings.Builder
		g.pushTemps()
		tv := g.emitExpr(&tb, x.Then)
		fmt.Fprintf(&tb, "        { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", tv, res, res)
		g.popReleaseTemps(&tb)
		sb.WriteString(tb.String())
		if x.Else != nil {
			sb.WriteString("    } else {\n")
			var eb strings.Builder
			g.pushTemps()
			ev := g.emitExpr(&eb, x.Else)
			fmt.Fprintf(&eb, "        { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", ev, res, res)
			g.popReleaseTemps(&eb)
			sb.WriteString(eb.String())
		}
		sb.WriteString("    }\n")
		return res
	case *ast.MatchExpr:
		return g.emitMatch(sb, x)
	case *ast.HandleExpr:
		return g.emitHandle(sb, x)
	case *ast.ScopeExpr:
		sc := g.declare(x.Name, false)
		fmt.Fprintf(sb, "    VelaVal %s = vela_scope_new();\n", sc.cName)
		g.pushTemps()
		res := g.emitBlock(sb, x.Body)
		resVar := g.tmp()
		fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", resVar, res)
		g.popReleaseTemps(sb)
		fmt.Fprintf(sb, "    vela_scope_wait(%s);\n", sc.cName)
		// Remove scope var from g.scopes since vela_scope_wait already released it!
		if len(g.scopes) > 0 {
			sv := g.scopes[len(g.scopes)-1]
			for i := len(sv) - 1; i >= 0; i-- {
				if sv[i].cName == sc.cName {
					g.scopes[len(g.scopes)-1] = append(sv[:i], sv[i+1:]...)
					break
				}
			}
		}
		if len(g.tempStack) > 0 {
			top := len(g.tempStack) - 1
			g.tempStack[top] = append(g.tempStack[top], resVar)
		}
		return resVar
	}
	return "vela_unit()"
}

func (g *generator) emitBlock(sb *strings.Builder, b *ast.BlockExpr) string {
	g.pushScope()
	last := "vela_unit()"
	for i, st := range b.Stmts {
		isLast := i == len(b.Stmts)-1
		switch s := st.(type) {
		case *ast.LetStmt:
			g.pushTemps()
			v := g.emitExpr(sb, s.Value)
			kept := g.tmp()
			fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", kept, v)
			g.popReleaseTemps(sb)
			g.emitBindPattern(sb, s.Pat, kept)
			fmt.Fprintf(sb, "    vela_release(%s);\n", kept)
			last = "vela_unit()"
		case *ast.AssignStmt:
			lv, ok := g.lookup(s.Target)
			if !ok {
				continue
			}
			// Perceus-style FBIP move fast path for unboxed local: `xs = xs.push(elem)`
			if s.Op == "=" && !lv.isBoxed {
				if call, isCall := s.Value.(*ast.CallExpr); isCall && len(call.Args) == 1 {
					if fe, isFe := call.Callee.(*ast.FieldExpr); isFe && fe.Field == "push" {
						if id, isID := fe.Obj.(*ast.IdentExpr); isID && id.Name == s.Target {
							g.pushTemps()
							argExpr := g.emitExpr(sb, call.Args[0].Value)
							fmt.Fprintf(sb, "    { VelaVal _old = %s; VelaVal _nv = vela_list_push(_old, %s); vela_release(_old); %s = _nv; }\n", lv.cName, argExpr, lv.cName)
							g.popReleaseTemps(sb)
							last = "vela_unit()"
							continue
						}
					}
				}
			}
			g.pushTemps()
			v := g.emitExpr(sb, s.Value)
			var nv string
			if s.Op == "=" {
				nv = g.track(sb, fmt.Sprintf("vela_retain(%s)", v))
			} else {
				cur := lv.cName
				if lv.isBoxed {
					cur = g.track(sb, fmt.Sprintf("vela_box_get(%s)", lv.cName))
				}
				switch s.Op {
				case "+=":
					nv = g.track(sb, fmt.Sprintf("vela_add(%s, %s)", cur, v))
				case "-=":
					nv = g.track(sb, fmt.Sprintf("vela_sub(%s, %s)", cur, v))
				case "*=":
					nv = g.track(sb, fmt.Sprintf("vela_mul(%s, %s)", cur, v))
				case "/=":
					nv = g.track(sb, fmt.Sprintf("vela_div(%s, %s)", cur, v))
				}
			}
			if lv.isBoxed {
				fmt.Fprintf(sb, "    vela_box_set(%s, %s);\n", lv.cName, nv)
			} else {
				fmt.Fprintf(sb, "    { VelaVal _nv = vela_retain(%s); vela_release(%s); %s = _nv; }\n", nv, lv.cName, lv.cName)
			}
			g.popReleaseTemps(sb)
			last = "vela_unit()"
		case *ast.ForStmt:
			g.pushTemps()
			iter := g.emitExpr(sb, s.Iter)
			itVar := g.tmp()
			fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", itVar, iter)
			g.popReleaseTemps(sb)
			idxVar := g.tmp()
			fmt.Fprintf(sb, "    for (int64_t %s = 0; %s < vela_len(%s).as.i; %s++) {\n", idxVar, idxVar, itVar, idxVar)
			g.loopDepths = append(g.loopDepths, len(g.scopes))
			g.loopTempDepths = append(g.loopTempDepths, len(g.tempStack))
			g.pushScope()
			g.pushTemps()
			el := g.track(sb, fmt.Sprintf("vela_index(%s, vela_int(%s))", itVar, idxVar))
			g.emitBindPattern(sb, s.Pat, el)
			g.popReleaseTemps(sb)
			g.pushTemps()
			_ = g.emitBlock(sb, s.Body)
			g.popReleaseTemps(sb)
			g.popReleaseScope(sb)
			g.loopDepths = g.loopDepths[:len(g.loopDepths)-1]
			g.loopTempDepths = g.loopTempDepths[:len(g.loopTempDepths)-1]
			sb.WriteString("    }\n")
			fmt.Fprintf(sb, "    vela_release(%s);\n", itVar)
			last = "vela_unit()"
		case *ast.WhileStmt:
			sb.WriteString("    while (1) {\n")
			g.loopDepths = append(g.loopDepths, len(g.scopes))
			g.loopTempDepths = append(g.loopTempDepths, len(g.tempStack))
			g.pushTemps()
			cond := g.emitExpr(sb, s.Cond)
			condBool := g.tmp()
			fmt.Fprintf(sb, "        bool %s = (%s).as.b;\n", condBool, cond)
			g.popReleaseTemps(sb)
			fmt.Fprintf(sb, "        if (!%s) break;\n", condBool)
			g.pushTemps()
			_ = g.emitBlock(sb, s.Body)
			g.popReleaseTemps(sb)
			g.loopDepths = g.loopDepths[:len(g.loopDepths)-1]
			g.loopTempDepths = g.loopTempDepths[:len(g.loopTempDepths)-1]
			sb.WriteString("    }\n")
			last = "vela_unit()"
		case *ast.ExprStmt:
			if isLast {
				last = g.emitExpr(sb, s.Expr)
			} else {
				g.pushTemps()
				ev := g.emitExpr(sb, s.Expr)
				if ev != "vela_unit()" {
					fmt.Fprintf(sb, "    (void)(%s);\n", ev)
				}
				g.popReleaseTemps(sb)
				last = "vela_unit()"
			}
		}
	}
	if last != "vela_unit()" {
		kept := g.tmp()
		fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", kept, last)
		g.popReleaseScope(sb)
		if len(g.tempStack) > 0 {
			top := len(g.tempStack) - 1
			g.tempStack[top] = append(g.tempStack[top], kept)
		}
		return kept
	}
	g.popReleaseScope(sb)
	return "vela_unit()"
}

func (g *generator) emitBinary(sb *strings.Builder, x *ast.BinaryExpr) string {
	if x.Op == "|>" {
		if call, ok := x.Right.(*ast.CallExpr); ok {
			newArgs := append([]ast.CallArg{{Value: x.Left, Span: x.Left.GetSpan()}}, call.Args...)
			return g.emitCall(sb, &ast.CallExpr{Callee: call.Callee, Args: newArgs, Span: x.Span})
		}
		return g.emitCall(sb, &ast.CallExpr{Callee: x.Right, Args: []ast.CallArg{{Value: x.Left, Span: x.Left.GetSpan()}}, Span: x.Span})
	}
	if x.Op == "??" {
		lv := g.emitExpr(sb, x.Left)
		out := g.track(sb, "vela_unit()")
		fmt.Fprintf(sb, "    if (vela_match_tag(%s, \"Option.Some\") || vela_match_tag(%s, \"Result.Ok\")) { VelaVal _ov = vela_extract(%s, 0); vela_release(%s); %s = _ov; } else {\n", lv, lv, lv, out, out)
		g.pushTemps()
		rv := g.emitExpr(sb, x.Right)
		fmt.Fprintf(sb, "        { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", rv, out, out)
		g.popReleaseTemps(sb)
		sb.WriteString("    }\n")
		return out
	}
	if x.Op == "&&" {
		lv := g.emitExpr(sb, x.Left)
		out := g.tmp()
		fmt.Fprintf(sb, "    VelaVal %s = vela_bool(false);\n", out)
		fmt.Fprintf(sb, "    if (%s.as.b) {\n", lv)
		g.pushTemps()
		rv := g.emitExpr(sb, x.Right)
		fmt.Fprintf(sb, "        %s = %s;\n", out, rv)
		g.popReleaseTemps(sb)
		sb.WriteString("    }\n")
		return out
	}
	if x.Op == "||" {
		lv := g.emitExpr(sb, x.Left)
		out := g.tmp()
		fmt.Fprintf(sb, "    VelaVal %s = vela_bool(true);\n", out)
		fmt.Fprintf(sb, "    if (!%s.as.b) {\n", lv)
		g.pushTemps()
		rv := g.emitExpr(sb, x.Right)
		fmt.Fprintf(sb, "        %s = %s;\n", out, rv)
		g.popReleaseTemps(sb)
		sb.WriteString("    }\n")
		return out
	}
	a := g.emitExpr(sb, x.Left)
	b := g.emitExpr(sb, x.Right)
	switch x.Op {
	case "+":
		return g.track(sb, fmt.Sprintf("vela_add(%s, %s)", a, b))
	case "-":
		return g.track(sb, fmt.Sprintf("vela_sub(%s, %s)", a, b))
	case "*":
		return g.track(sb, fmt.Sprintf("vela_mul(%s, %s)", a, b))
	case "/":
		return g.track(sb, fmt.Sprintf("vela_div(%s, %s)", a, b))
	case "%":
		return g.track(sb, fmt.Sprintf("vela_mod(%s, %s)", a, b))
	case "==":
		return fmt.Sprintf("vela_bool(vela_eq(%s, %s))", a, b)
	case "!=":
		return fmt.Sprintf("vela_bool(!vela_eq(%s, %s))", a, b)
	case "<":
		return fmt.Sprintf("vela_bool(vela_cmp(%s, %s) < 0)", a, b)
	case "<=":
		return fmt.Sprintf("vela_bool(vela_cmp(%s, %s) <= 0)", a, b)
	case ">":
		return fmt.Sprintf("vela_bool(vela_cmp(%s, %s) > 0)", a, b)
	case ">=":
		return fmt.Sprintf("vela_bool(vela_cmp(%s, %s) >= 0)", a, b)
	case "..":
		return g.track(sb, fmt.Sprintf("vela_range((%s).as.i, (%s).as.i, false)", a, b))
	case "..=":
		return g.track(sb, fmt.Sprintf("vela_range((%s).as.i, (%s).as.i, true)", a, b))
	}
	return "vela_unit()"
}

func (g *generator) emitCall(sb *strings.Builder, x *ast.CallExpr) string {
	if fe, ok := x.Callee.(*ast.FieldExpr); ok {
		if id, ok := fe.Obj.(*ast.IdentExpr); ok {
			if g.effects[id.Name] {
				opName := id.Name + "." + fe.Field
				if len(x.Args) == 0 {
					return g.track(sb, fmt.Sprintf("vela_perform(%s, NULL, 0)", cStr(opName)))
				}
				arr := g.tmp()
				var args []string
				for _, a := range x.Args {
					args = append(args, g.emitExpr(sb, a.Value))
				}
				fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(args, ", "))
				return g.track(sb, fmt.Sprintf("vela_perform(%s, %s, %d)", cStr(opName), arr, len(args)))
			}
			tag := id.Name + "." + fe.Field
			if _, ok := g.ctors[tag]; ok {
				return g.emitCtorCall(sb, tag, x.Args)
			}
			if _, isAlias := g.modAlias[id.Name]; isAlias {
				if cn, ok := g.fnNames[id.Name+"."+fe.Field]; ok {
					return g.emitDirectCall(sb, cn, x.Args)
				}
			}
		}
		recv := g.emitExpr(sb, fe.Obj)
		return g.emitMethod(sb, recv, fe.Field, x.Args)
	}

	if id, ok := x.Callee.(*ast.IdentExpr); ok {
		if _, isLocal := g.lookup(id.Name); !isLocal {
			if _, isCtor := g.ctors[id.Name]; isCtor {
				return g.emitCtorCall(sb, g.canonicalTag(id.Name), x.Args)
			}
			if res, ok := g.emitBuiltinCall(sb, id.Name, x.Args); ok {
				return res
			}
			// Fast path: call unboxed C99 sibling directly with zero VelaVal array overhead!
			if sig, ok := g.unboxed[id.Name]; ok && len(x.Args) == len(sig.params) {
				var uargs []string
				for i, a := range x.Args {
					av := g.emitExpr(sb, a.Value)
					uargs = append(uargs, sig.params[i].unbox(av))
				}
				return sig.ret.box(fmt.Sprintf("%s(%s)", sig.cName, strings.Join(uargs, ", ")))
			}
			if cn, ok := g.fnNames[id.Name]; ok {
				return g.emitDirectCall(sb, cn, x.Args)
			}
		}
	}

	callee := g.emitExpr(sb, x.Callee)
	if len(x.Args) == 0 {
		return g.track(sb, fmt.Sprintf("vela_call(%s, NULL, 0)", callee))
	}
	arr := g.tmp()
	var args []string
	for _, a := range x.Args {
		args = append(args, g.emitExpr(sb, a.Value))
	}
	fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(args, ", "))
	return g.track(sb, fmt.Sprintf("vela_call(%s, %s, %d)", callee, arr, len(args)))
}

func (g *generator) emitDirectCall(sb *strings.Builder, cn string, callArgs []ast.CallArg) string {
	if len(callArgs) == 0 {
		return g.track(sb, fmt.Sprintf("%s(NULL, NULL, 0)", cn))
	}
	arr := g.tmp()
	var args []string
	for _, a := range callArgs {
		args = append(args, g.emitExpr(sb, a.Value))
	}
	fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(args, ", "))
	return g.track(sb, fmt.Sprintf("%s(NULL, %s, %d)", cn, arr, len(args)))
}

func (g *generator) emitCtorCall(sb *strings.Builder, tag string, callArgs []ast.CallArg) string {
	fields := g.ctors[tag]
	tname := "NULL"
	if len(fields) > 0 {
		tname = "fields_" + sanitize(tag)
	}
	hasSpread := false
	hasNamed := false
	for _, a := range callArgs {
		if a.Spread {
			hasSpread = true
		}
		if a.Name != "" {
			hasNamed = true
		}
	}
	if hasSpread {
		var base string
		var names, vals []string
		for _, a := range callArgs {
			if a.Spread {
				base = g.emitExpr(sb, a.Value)
			} else {
				names = append(names, cStr(a.Name))
				vals = append(vals, g.emitExpr(sb, a.Value))
			}
		}
		narr := g.tmp()
		varr := g.tmp()
		fmt.Fprintf(sb, "    const char *%s[] = {%s};\n", narr, strings.Join(names, ", "))
		fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", varr, strings.Join(vals, ", "))
		return g.track(sb, fmt.Sprintf("vela_ctor_spread(%s, %s, %d, %s, %s)", cStr(tag), base, len(names), narr, varr))
	}
	var ordered []string
	if hasNamed && len(fields) > 0 {
		byName := map[string]ast.Expr{}
		for _, a := range callArgs {
			byName[a.Name] = a.Value
		}
		for _, f := range fields {
			if e, ok := byName[f]; ok {
				ordered = append(ordered, g.emitExpr(sb, e))
			} else {
				ordered = append(ordered, "vela_unit()")
			}
		}
	} else {
		for _, a := range callArgs {
			ordered = append(ordered, g.emitExpr(sb, a.Value))
		}
	}
	if len(ordered) == 0 {
		return g.track(sb, fmt.Sprintf("vela_ctor_new(%s, 0, NULL, NULL)", cStr(tag)))
	}
	arr := g.tmp()
	fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(ordered, ", "))
	return g.track(sb, fmt.Sprintf("vela_ctor_new(%s, %d, %s, %s)", cStr(tag), len(ordered), tname, arr))
}

func (g *generator) emitBuiltinCall(sb *strings.Builder, name string, args []ast.CallArg) (string, bool) {
	switch name {
	case "print":
		return fmt.Sprintf("vela_print(%s)", g.emitExpr(sb, args[0].Value)), true
	case "println":
		return fmt.Sprintf("vela_println(%s)", g.emitExpr(sb, args[0].Value)), true
	case "assert":
		return fmt.Sprintf("vela_assert(%s, \"assertion failed\")", g.emitExpr(sb, args[0].Value)), true
	case "assert_eq":
		return fmt.Sprintf("vela_assert_eq(%s, %s)", g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value)), true
	case "panic":
		s := g.emitExpr(sb, args[0].Value)
		return fmt.Sprintf("vela_panic(((VelaStr*)(%s).as.obj)->data)", s), true
	case "to_string":
		return g.track(sb, fmt.Sprintf("vela_to_string(%s)", g.emitExpr(sb, args[0].Value))), true
	case "parse_int":
		return g.track(sb, fmt.Sprintf("vela_parse_int(%s)", g.emitExpr(sb, args[0].Value))), true
	case "parse_float":
		return g.track(sb, fmt.Sprintf("vela_parse_float(%s)", g.emitExpr(sb, args[0].Value))), true
	case "int_to_float":
		return fmt.Sprintf("vela_float((double)(%s).as.i)", g.emitExpr(sb, args[0].Value)), true
	case "float_to_int":
		return fmt.Sprintf("vela_int((int64_t)(%s).as.f)", g.emitExpr(sb, args[0].Value)), true
	case "char_code":
		return fmt.Sprintf("vela_char_code(%s)", g.emitExpr(sb, args[0].Value)), true
	case "from_char_code":
		return g.track(sb, fmt.Sprintf("vela_from_char_code(%s)", g.emitExpr(sb, args[0].Value))), true
	case "range":
		return g.track(sb, fmt.Sprintf("vela_range((%s).as.i, (%s).as.i, false)", g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value))), true
	case "len":
		return fmt.Sprintf("vela_len(%s)", g.emitExpr(sb, args[0].Value)), true
	case "chan_new":
		return g.track(sb, "vela_chan_new(64)"), true
	case "chan_buffered":
		return g.track(sb, fmt.Sprintf("vela_chan_new((size_t)(%s).as.i)", g.emitExpr(sb, args[0].Value))), true
	case "map":
		return g.track(sb, fmt.Sprintf("vela_list_map(%s, %s)", g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value))), true
	case "filter":
		return g.track(sb, fmt.Sprintf("vela_list_filter(%s, %s)", g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value))), true
	case "fold":
		return g.track(sb, fmt.Sprintf("vela_list_fold(%s, %s, %s)", g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value), g.emitExpr(sb, args[2].Value))), true
	case "sum":
		return fmt.Sprintf("vela_list_sum(%s)", g.emitExpr(sb, args[0].Value)), true
	}
	return "", false
}

func (g *generator) emitMethod(sb *strings.Builder, recv, method string, args []ast.CallArg) string {
	switch method {
	case "len":
		return fmt.Sprintf("vela_len(%s)", recv)
	case "is_empty":
		return fmt.Sprintf("vela_bool(vela_len(%s).as.i == 0)", recv)
	case "push":
		return g.track(sb, fmt.Sprintf("vela_list_push(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "pop":
		return g.track(sb, fmt.Sprintf("vela_list_pop(%s)", recv))
	case "concat":
		return g.track(sb, fmt.Sprintf("vela_list_concat(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "reverse":
		return g.track(sb, fmt.Sprintf("vela_list_reverse(%s)", recv))
	case "join":
		if len(args) == 0 {
			return g.track(sb, fmt.Sprintf("vela_task_join(%s)", recv))
		}
		return g.track(sb, fmt.Sprintf("vela_list_join(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "map":
		return g.track(sb, fmt.Sprintf("vela_list_map(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "filter":
		return g.track(sb, fmt.Sprintf("vela_list_filter(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "fold":
		return g.track(sb, fmt.Sprintf("vela_list_fold(%s, %s, %s)", recv, g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value)))
	case "sum":
		return fmt.Sprintf("vela_list_sum(%s)", recv)
	case "get":
		k := g.emitExpr(sb, args[0].Value)
		return g.track(sb, fmt.Sprintf("((%s).kind == VELA_MAP ? vela_map_get(%s, %s) : vela_list_get_opt(%s, (%s).as.i))", recv, recv, k, recv, k))
	case "insert":
		return g.track(sb, fmt.Sprintf("vela_map_insert(%s, %s, %s)", recv, g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value)))
	case "remove":
		return g.track(sb, fmt.Sprintf("vela_map_remove(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "contains":
		a := g.emitExpr(sb, args[0].Value)
		return fmt.Sprintf("((%s).kind == VELA_MAP ? vela_map_contains(%s, %s) : ((%s).kind == VELA_STR ? vela_str_contains(%s, %s) : vela_list_contains(%s, %s)))", recv, recv, a, recv, recv, a, recv, a)
	case "keys":
		return g.track(sb, fmt.Sprintf("vela_map_keys(%s)", recv))
	case "values":
		return g.track(sb, fmt.Sprintf("vela_map_values(%s)", recv))
	case "char_at":
		return g.track(sb, fmt.Sprintf("vela_str_char_at(%s, (%s).as.i)", recv, g.emitExpr(sb, args[0].Value)))
	case "slice":
		a := g.emitExpr(sb, args[0].Value)
		b := g.emitExpr(sb, args[1].Value)
		return g.track(sb, fmt.Sprintf("((%s).kind == VELA_STR ? vela_str_slice(%s, (%s).as.i, (%s).as.i) : vela_list_slice(%s, (%s).as.i, (%s).as.i))", recv, recv, a, b, recv, a, b))
	case "split":
		return g.track(sb, fmt.Sprintf("vela_str_split(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "trim":
		return g.track(sb, fmt.Sprintf("vela_str_trim(%s)", recv))
	case "lower":
		return g.track(sb, fmt.Sprintf("vela_str_lower(%s)", recv))
	case "upper":
		return g.track(sb, fmt.Sprintf("vela_str_upper(%s)", recv))
	case "starts_with":
		return fmt.Sprintf("vela_str_starts_with(%s, %s)", recv, g.emitExpr(sb, args[0].Value))
	case "ends_with":
		return fmt.Sprintf("vela_str_ends_with(%s, %s)", recv, g.emitExpr(sb, args[0].Value))
	case "replace":
		return g.track(sb, fmt.Sprintf("vela_str_replace(%s, %s, %s)", recv, g.emitExpr(sb, args[0].Value), g.emitExpr(sb, args[1].Value)))
	case "chars":
		return g.track(sb, fmt.Sprintf("vela_str_chars(%s)", recv))
	case "to_int":
		return g.track(sb, fmt.Sprintf("((%s).kind == VELA_STR ? vela_parse_int(%s) : vela_int((int64_t)(%s).as.f))", recv, recv, recv))
	case "to_float":
		return g.track(sb, fmt.Sprintf("((%s).kind == VELA_STR ? vela_parse_float(%s) : vela_float((double)(%s).as.i))", recv, recv, recv))
	case "is_some":
		return fmt.Sprintf("vela_bool(vela_match_tag(%s, \"Option.Some\"))", recv)
	case "is_none":
		return fmt.Sprintf("vela_bool(vela_match_tag(%s, \"Option.None\"))", recv)
	case "is_ok":
		return fmt.Sprintf("vela_bool(vela_match_tag(%s, \"Result.Ok\"))", recv)
	case "is_err":
		return fmt.Sprintf("vela_bool(vela_match_tag(%s, \"Result.Err\"))", recv)
	case "unwrap_or":
		fb := g.emitExpr(sb, args[0].Value)
		return g.track(sb, fmt.Sprintf("((vela_match_tag(%s, \"Option.Some\") || vela_match_tag(%s, \"Result.Ok\")) ? vela_extract(%s, 0) : vela_retain(%s))", recv, recv, recv, fb))
	case "unwrap":
		return g.track(sb, fmt.Sprintf("((vela_match_tag(%s, \"Option.Some\") || vela_match_tag(%s, \"Result.Ok\")) ? vela_extract(%s, 0) : vela_panic(\"unwrap failed\"))", recv, recv, recv))
	case "spawn":
		return g.track(sb, fmt.Sprintf("vela_scope_spawn(%s, %s)", recv, g.emitExpr(sb, args[0].Value)))
	case "send":
		return fmt.Sprintf("vela_chan_send(%s, %s)", recv, g.emitExpr(sb, args[0].Value))
	case "recv":
		return g.track(sb, fmt.Sprintf("vela_chan_recv(%s)", recv))
	case "try_recv":
		return g.track(sb, fmt.Sprintf("vela_chan_try_recv(%s)", recv))
	case "close":
		fmt.Fprintf(sb, "    vela_chan_close(%s);\n", recv)
		return "vela_unit()"
	case "abs":
		return fmt.Sprintf("vela_int((%s).as.i < 0 ? -(%s).as.i : (%s).as.i)", recv, recv, recv)
	case "display", "to_string":
		return g.track(sb, fmt.Sprintf("vela_to_string(%s)", recv))
	case "debug":
		return g.track(sb, fmt.Sprintf("vela_debug(%s)", recv))
	}
	// UFCS fallback
	if cn, ok := g.fnNames[method]; ok {
		arr := g.tmp()
		vals := []string{recv}
		for _, a := range args {
			vals = append(vals, g.emitExpr(sb, a.Value))
		}
		fmt.Fprintf(sb, "    VelaVal %s[] = {%s};\n", arr, strings.Join(vals, ", "))
		return g.track(sb, fmt.Sprintf("%s(NULL, %s, %d)", cn, arr, len(vals)))
	}
	return "vela_unit()"
}

func (g *generator) emitMatch(sb *strings.Builder, x *ast.MatchExpr) string {
	sv := g.emitExpr(sb, x.Scrutinee)
	scrut := g.track(sb, fmt.Sprintf("vela_retain(%s)", sv))
	res := g.track(sb, "vela_unit()")
	endLbl := "match_end_" + g.tmp()
	for _, arm := range x.Arms {
		g.pushTemps() // frame for patCond
		cond := g.patCond(sb, arm.Pat, scrut)
		condTemps := g.tempStack[len(g.tempStack)-1]
		fmt.Fprintf(sb, "    if (%s) {\n", cond)
		g.pushScope()
		g.pushTemps() // frame for arm bindings & guard
		g.emitBindPattern(sb, arm.Pat, scrut)
		if arm.Guard != nil {
			gv := g.emitExpr(sb, arm.Guard)
			fmt.Fprintf(sb, "        if ((%s).as.b) {\n", gv)
			g.pushTemps() // frame for guarded body
			bv := g.emitExpr(sb, arm.Body)
			fmt.Fprintf(sb, "            { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", bv, res, res)
			g.popReleaseTemps(sb) // release guarded body temps
			g.releaseTempsList(sb, g.tempStack[len(g.tempStack)-1])
			for i := len(g.scopes[len(g.scopes)-1]) - 1; i >= 0; i-- {
				fmt.Fprintf(sb, "            vela_release(%s);\n", g.scopes[len(g.scopes)-1][i].cName)
			}
			g.releaseTempsList(sb, condTemps)
			fmt.Fprintf(sb, "            goto %s;\n        }\n", endLbl)
		} else {
			bv := g.emitExpr(sb, arm.Body)
			fmt.Fprintf(sb, "        { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", bv, res, res)
			g.releaseTempsList(sb, g.tempStack[len(g.tempStack)-1])
			for i := len(g.scopes[len(g.scopes)-1]) - 1; i >= 0; i-- {
				fmt.Fprintf(sb, "        vela_release(%s);\n", g.scopes[len(g.scopes)-1][i].cName)
			}
			g.releaseTempsList(sb, condTemps)
			fmt.Fprintf(sb, "        goto %s;\n", endLbl)
		}
		// Guard failed fallthrough: release arm temps & bindings.
		g.popReleaseTemps(sb)
		g.popReleaseScope(sb)
		sb.WriteString("    }\n")
		g.popReleaseTemps(sb) // release patCond temps on non-match
	}
	fmt.Fprintf(sb, "%s: ;\n", endLbl)
	return res
}

func (g *generator) patCond(sb *strings.Builder, p ast.Pattern, scrut string) string {
	switch x := p.(type) {
	case *ast.WildPat, *ast.VarPat:
		return "true"
	case *ast.AsPat:
		return g.patCond(sb, x.Pat, scrut)
	case *ast.OrPat:
		return "(" + g.patCond(sb, x.Left, scrut) + " || " + g.patCond(sb, x.Right, scrut) + ")"
	case *ast.LitPat:
		lv := g.emitExpr(sb, x.Value)
		return fmt.Sprintf("vela_eq(%s, %s)", scrut, lv)
	case *ast.TuplePat:
		var parts []string
		for i, el := range x.Elems {
			ext := g.track(sb, fmt.Sprintf("vela_extract(%s, %d)", scrut, i))
			parts = append(parts, g.patCond(sb, el, ext))
		}
		if len(parts) == 0 {
			return "true"
		}
		return "(" + strings.Join(parts, " && ") + ")"
	case *ast.ListPat:
		op := "=="
		if x.HasRest {
			op = ">="
		}
		lenOk := fmt.Sprintf("((%s).kind == VELA_LIST && vela_len(%s).as.i %s %d)", scrut, scrut, op, len(x.Elems))
		if len(x.Elems) == 0 {
			return lenOk
		}
		// Only extract element patterns after checking list length!
		okVar := g.tmp()
		fmt.Fprintf(sb, "    bool %s = %s;\n", okVar, lenOk)
		fmt.Fprintf(sb, "    if (%s) {\n", okVar)
		g.pushTemps()
		var parts []string
		for i, el := range x.Elems {
			ext := g.track(sb, fmt.Sprintf("vela_extract(%s, %d)", scrut, i))
			parts = append(parts, g.patCond(sb, el, ext))
		}
		fmt.Fprintf(sb, "        %s = (%s);\n", okVar, strings.Join(parts, " && "))
		g.popReleaseTemps(sb)
		sb.WriteString("    }\n")
		return okVar
	case *ast.CtorPat:
		tag := x.Name
		if x.Qual != "" {
			tag = x.Qual + "." + x.Name
		}
		tag = g.canonicalTag(tag)
		tagOk := fmt.Sprintf("vela_match_tag(%s, %s)", scrut, cStr(tag))
		if len(x.Fields) == 0 {
			return tagOk
		}
		okVar := g.tmp()
		fmt.Fprintf(sb, "    bool %s = %s;\n", okVar, tagOk)
		fmt.Fprintf(sb, "    if (%s) {\n", okVar)
		g.pushTemps()
		fields := g.ctors[tag]
		var parts []string
		for i, f := range x.Fields {
			idx := i
			if f.Name != "" {
				for j, fn := range fields {
					if fn == f.Name {
						idx = j
						break
					}
				}
			}
			ext := g.track(sb, fmt.Sprintf("vela_extract(%s, %d)", scrut, idx))
			parts = append(parts, g.patCond(sb, f.Pat, ext))
		}
		fmt.Fprintf(sb, "        %s = (%s);\n", okVar, strings.Join(parts, " && "))
		g.popReleaseTemps(sb)
		sb.WriteString("    }\n")
		return okVar
	}
	return "true"
}

func (g *generator) emitBindPattern(sb *strings.Builder, p ast.Pattern, val string) {
	switch x := p.(type) {
	case *ast.WildPat, *ast.LitPat:
		return
	case *ast.VarPat:
		boxed := g.mutCaptured[x.Name]
		lv := g.declare(x.Name, boxed)
		if boxed {
			fmt.Fprintf(sb, "    VelaVal %s = vela_box_new(%s);\n", lv.cName, val)
		} else {
			fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", lv.cName, val)
		}
	case *ast.AsPat:
		boxed := g.mutCaptured[x.Name]
		lv := g.declare(x.Name, boxed)
		if boxed {
			fmt.Fprintf(sb, "    VelaVal %s = vela_box_new(%s);\n", lv.cName, val)
		} else {
			fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", lv.cName, val)
		}
		g.emitBindPattern(sb, x.Pat, val)
	case *ast.OrPat:
		g.emitBindPattern(sb, x.Left, val)
	case *ast.TuplePat:
		for i, el := range x.Elems {
			ext := g.track(sb, fmt.Sprintf("vela_extract(%s, %d)", val, i))
			g.emitBindPattern(sb, el, ext)
		}
	case *ast.ListPat:
		for i, el := range x.Elems {
			ext := g.track(sb, fmt.Sprintf("vela_extract(%s, %d)", val, i))
			g.emitBindPattern(sb, el, ext)
		}
		if x.HasRest && x.Rest != "_" {
			tail := g.track(sb, fmt.Sprintf("vela_list_tail(%s, %d)", val, len(x.Elems)))
			boxed := g.mutCaptured[x.Rest]
			lv := g.declare(x.Rest, boxed)
			if boxed {
				fmt.Fprintf(sb, "    VelaVal %s = vela_box_new(%s);\n", lv.cName, tail)
			} else {
				fmt.Fprintf(sb, "    VelaVal %s = vela_retain(%s);\n", lv.cName, tail)
			}
		}
	case *ast.CtorPat:
		tag := x.Name
		if x.Qual != "" {
			tag = x.Qual + "." + x.Name
		}
		tag = g.canonicalTag(tag)
		fields := g.ctors[tag]
		for i, f := range x.Fields {
			idx := i
			if f.Name != "" {
				for j, fn := range fields {
					if fn == f.Name {
						idx = j
						break
					}
				}
			}
			ext := g.track(sb, fmt.Sprintf("vela_extract(%s, %d)", val, idx))
			g.emitBindPattern(sb, f.Pat, ext)
		}
	}
}

func (g *generator) emitHandle(sb *strings.Builder, x *ast.HandleExpr) string {
	ev := g.tmp()
	res := g.track(sb, "vela_unit()")
	fmt.Fprintf(sb, "    VelaEvFrame %s = {0};\n", ev)
	fmt.Fprintf(sb, "    %s.prev = vela_ev_top;\n", ev)
	var retArm *ast.HandleArm
	opIdx := 0
	for i := range x.Arms {
		arm := &x.Arms[i]
		if arm.IsReturn {
			retArm = arm
			continue
		}
		resumes := countResumeCalls(arm.Body)
		if resumes > 1 {
			g.diags.Add(diag.Diagnostic{
				Severity: diag.Error,
				Code:     "E0501",
				Message:  fmt.Sprintf("multi-shot effect handler '%s.%s' calls 'resume' %d times, which requires the Vela VM", arm.Effect, arm.Op, resumes),
				Labels:   []diag.Label{{Span: arm.Span, Message: "multi-shot continuation", Primary: true}},
				Hint:     "run with `vela run` for full multi-shot continuations, or use single-shot tail-resumptive/aborting style for `vela build`",
			})
			return "vela_unit()"
		}
		var params []ast.Param
		for j, p := range arm.Params {
			name := fmt.Sprintf("_harg%d", j)
			if vp, ok := p.(*ast.VarPat); ok {
				name = vp.Name
			}
			params = append(params, ast.Param{Name: name, Span: p.GetSpan()})
		}
		body := stripTailResume(arm.Body)
		cl := g.makeClosure(sb, params, body)
		fmt.Fprintf(sb, "    %s.op_names[%d] = %s;\n", ev, opIdx, cStr(arm.Effect+"."+arm.Op))
		fmt.Fprintf(sb, "    %s.arms[%d] = (VelaClosure*)(%s).as.obj;\n", ev, opIdx, cl)
		fmt.Fprintf(sb, "    %s.is_abort[%d] = %t;\n", ev, opIdx, resumes == 0)
		opIdx++
	}
	fmt.Fprintf(sb, "    %s.num_ops = %d;\n", ev, opIdx)
	fmt.Fprintf(sb, "    vela_ev_top = &%s;\n", ev)
	fmt.Fprintf(sb, "    if (setjmp(%s.abort_jmp) == 0) {\n", ev)
	g.pushTemps()
	bv := g.emitExpr(sb, x.Expr)
	fmt.Fprintf(sb, "        { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", bv, res, res)
	g.popReleaseTemps(sb)
	fmt.Fprintf(sb, "        vela_ev_top = %s.prev;\n", ev)
	if retArm != nil {
		var rparams []ast.Param
		if len(retArm.Params) > 0 {
			if vp, ok := retArm.Params[0].(*ast.VarPat); ok {
				rparams = append(rparams, ast.Param{Name: vp.Name, Span: vp.Span})
			}
		}
		g.pushTemps()
		rcl := g.makeClosure(sb, rparams, retArm.Body)
		rc := g.track(sb, fmt.Sprintf("vela_call(%s, &%s, 1)", rcl, res))
		fmt.Fprintf(sb, "        { VelaVal _nr = vela_retain(%s); vela_release(%s); %s = _nr; }\n", rc, res, res)
		g.popReleaseTemps(sb)
	}
	fmt.Fprintf(sb, "    } else {\n")
	fmt.Fprintf(sb, "        vela_ev_top = %s.prev;\n", ev)
	fmt.Fprintf(sb, "        { vela_release(%s); %s = %s.abort_val; }\n", res, res, ev)
	fmt.Fprintf(sb, "    }\n")
	return res
}

func countResumeCalls(e ast.Expr) int {
	if e == nil {
		return 0
	}
	n := 0
	switch x := e.(type) {
	case *ast.CallExpr:
		if id, ok := x.Callee.(*ast.IdentExpr); ok && id.Name == "resume" {
			n++
		}
		n += countResumeCalls(x.Callee)
		for _, a := range x.Args {
			n += countResumeCalls(a.Value)
		}
	case *ast.BlockExpr:
		for _, st := range x.Stmts {
			switch s := st.(type) {
			case *ast.LetStmt:
				n += countResumeCalls(s.Value)
			case *ast.AssignStmt:
				n += countResumeCalls(s.Value)
			case *ast.WhileStmt:
				if countResumeCalls(s.Body) > 0 || countResumeCalls(s.Cond) > 0 {
					n += 2
				}
			case *ast.ForStmt:
				if countResumeCalls(s.Body) > 0 || countResumeCalls(s.Iter) > 0 {
					n += 2
				}
			case *ast.ExprStmt:
				n += countResumeCalls(s.Expr)
			}
		}
	case *ast.IfExpr:
		n += countResumeCalls(x.Cond) + countResumeCalls(x.Then) + countResumeCalls(x.Else)
	case *ast.BinaryExpr:
		n += countResumeCalls(x.Left) + countResumeCalls(x.Right)
	case *ast.MatchExpr:
		n += countResumeCalls(x.Scrutinee)
		for _, arm := range x.Arms {
			n += countResumeCalls(arm.Body)
		}
	}
	return n
}

func stripTailResume(e ast.Expr) ast.Expr {
	switch x := e.(type) {
	case *ast.CallExpr:
		if id, ok := x.Callee.(*ast.IdentExpr); ok && id.Name == "resume" && len(x.Args) == 1 {
			return x.Args[0].Value
		}
	case *ast.BlockExpr:
		if len(x.Stmts) > 0 {
			out := *x
			out.Stmts = append([]ast.Stmt(nil), x.Stmts...)
			if last, ok := out.Stmts[len(out.Stmts)-1].(*ast.ExprStmt); ok {
				out.Stmts[len(out.Stmts)-1] = &ast.ExprStmt{Expr: stripTailResume(last.Expr), Span: last.Span}
			}
			return &out
		}
	}
	return e
}

func (g *generator) canonicalTag(name string) string {
	for tag := range g.ctors {
		if tag == name {
			return tag
		}
	}
	for tag := range g.ctors {
		if strings.HasSuffix(tag, "."+name) {
			return tag
		}
	}
	return name
}

var nonIdent = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

func sanitize(s string) string {
	return nonIdent.ReplaceAllString(s, "_")
}

func cStr(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '\\':
			sb.WriteString("\\\\")
		case '"':
			sb.WriteString("\\\"")
		case '\n':
			sb.WriteString("\\n")
		case '\r':
			sb.WriteString("\\r")
		case '\t':
			sb.WriteString("\\t")
		default:
			sb.WriteByte(ch)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}
