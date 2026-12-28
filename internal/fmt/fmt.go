// Package fmt implements Vela's canonical, comment-preserving source formatter.
package fmt

import (
	"fmt"
	"strings"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/parser"
	"vela/internal/span"
	"vela/internal/token"
)

// Format formats a Vela source string canonically. If parsing produces errors,
// it returns the original source alongside the diagnostics.
func Format(name, src string) (string, *diag.Bag) {
	var bag diag.Bag
	sf := span.NewFile(name, src)
	file := parser.Parse(sf, &bag)
	if bag.HasErrors() {
		return src, &bag
	}
	f := &formatter{
		file:     sf,
		comments: file.Comments,
	}
	f.formatFile(file)
	out := strings.TrimRight(f.sb.String(), "\n") + "\n"
	return out, &bag
}

type formatter struct {
	file     *span.File
	comments []token.Comment
	cIdx     int
	sb       strings.Builder
	indent   int
}

func (f *formatter) writeIndent() {
	for i := 0; i < f.indent; i++ {
		f.sb.WriteString("    ")
	}
}

func (f *formatter) emitCommentsBefore(line int) {
	for f.cIdx < len(f.comments) {
		c := f.comments[f.cIdx]
		if c.Span.StartPos().Line >= line {
			break
		}
		if c.Doc {
			// Doc comments are emitted directly from node.Doc to stay cleanly attached.
			f.cIdx++
			continue
		}
		f.writeIndent()
		f.sb.WriteString(strings.TrimRight(c.Text, " \t"))
		f.sb.WriteByte('\n')
		f.cIdx++
	}
}

func (f *formatter) emitDoc(doc string) {
	if doc == "" {
		return
	}
	for _, line := range strings.Split(doc, "\n") {
		f.writeIndent()
		if line == "" {
			f.sb.WriteString("///\n")
		} else {
			f.sb.WriteString("/// " + line + "\n")
		}
	}
}

func (f *formatter) formatFile(file *ast.File) {
	for _, imp := range file.Imports {
		f.emitCommentsBefore(imp.Span.StartPos().Line)
		f.sb.WriteString("import " + imp.Path)
		if imp.Alias != "" {
			f.sb.WriteString(" as " + imp.Alias)
		} else if len(imp.Items) > 0 {
			f.sb.WriteString(".{" + strings.Join(imp.Items, ", ") + "}")
		}
		f.sb.WriteByte('\n')
	}
	if len(file.Imports) > 0 && len(file.Decls) > 0 {
		f.sb.WriteByte('\n')
	}
	for i, d := range file.Decls {
		if i > 0 {
			f.sb.WriteByte('\n')
		}
		f.emitCommentsBefore(d.GetSpan().StartPos().Line)
		f.formatDecl(d)
	}
	// Emit any trailing standalone comments.
	f.emitCommentsBefore(1 << 30)
}

func (f *formatter) formatAttrs(attrs []*ast.Attr) {
	for _, a := range attrs {
		f.writeIndent()
		f.sb.WriteString("@" + a.Name)
		if len(a.Args) > 0 {
			f.sb.WriteByte('(')
			for i, arg := range a.Args {
				if i > 0 {
					f.sb.WriteString(", ")
				}
				f.sb.WriteString(f.exprStr(arg))
			}
			f.sb.WriteByte(')')
		}
		f.sb.WriteByte('\n')
	}
}

func (f *formatter) formatDecl(d ast.Decl) {
	switch x := d.(type) {
	case *ast.FnDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		if x.Pub {
			f.sb.WriteString("pub ")
		}
		f.writeFnHeader(x)
		if x.Body == nil {
			f.sb.WriteByte('\n')
			return
		}
		if len(x.Contracts) > 0 {
			f.sb.WriteByte('\n')
			f.indent++
			for _, con := range x.Contracts {
				f.writeIndent()
				if con.IsEnsures {
					f.sb.WriteString("ensures ")
				} else {
					f.sb.WriteString("requires ")
				}
				f.sb.WriteString(f.exprStr(con.Expr))
				f.sb.WriteByte('\n')
			}
			f.indent--
			f.writeIndent()
		}
		if blk, ok := x.Body.(*ast.BlockExpr); ok {
			f.sb.WriteString(":\n")
			f.formatBlock(blk)
		} else {
			f.sb.WriteString(" = " + f.exprStr(x.Body) + "\n")
		}
	case *ast.TypeDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		if x.Pub {
			f.sb.WriteString("pub ")
		}
		f.sb.WriteString("type " + x.Name + formatTypeParams(x.TypeParams))
		switch x.Kind {
		case ast.TypeDistinct:
			f.sb.WriteString(" = distinct " + formatType(x.Target) + "\n")
		case ast.TypeAlias:
			f.sb.WriteString(" = " + formatType(x.Target) + "\n")
		case ast.TypeRecord:
			f.sb.WriteString(":\n")
			f.indent++
			for _, fl := range x.Fields {
				f.emitDoc(fl.Doc)
				f.writeIndent()
				f.sb.WriteString(fl.Name + ": " + formatType(fl.Type))
				if fl.Default != nil {
					f.sb.WriteString(" = " + f.exprStr(fl.Default))
				}
				f.sb.WriteByte('\n')
			}
			f.indent--
		case ast.TypeSum:
			f.sb.WriteString(":\n")
			f.indent++
			for _, v := range x.Variants {
				f.emitDoc(v.Doc)
				f.writeIndent()
				f.sb.WriteString(v.Name)
				if len(v.Fields) > 0 {
					f.sb.WriteByte('(')
					for i, fl := range v.Fields {
						if i > 0 {
							f.sb.WriteString(", ")
						}
						if fl.Name != "" {
							f.sb.WriteString(fl.Name + ": ")
						}
						f.sb.WriteString(formatType(fl.Type))
					}
					f.sb.WriteByte(')')
				}
				f.sb.WriteByte('\n')
			}
			f.indent--
		}
	case *ast.TraitDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		if x.Pub {
			f.sb.WriteString("pub ")
		}
		f.sb.WriteString("trait " + x.Name + formatTypeParams(x.TypeParams))
		if len(x.SuperTraits) > 0 {
			parts := make([]string, len(x.SuperTraits))
			for i, st := range x.SuperTraits {
				parts[i] = formatType(st)
			}
			f.sb.WriteString(": " + strings.Join(parts, " + "))
		}
		f.sb.WriteString(":\n")
		f.indent++
		for _, m := range x.Methods {
			f.formatDecl(m)
		}
		f.indent--
	case *ast.ImplDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		f.sb.WriteString("impl" + formatTypeParams(x.TypeParams) + " ")
		if x.Trait != nil {
			f.sb.WriteString(formatType(x.Trait) + " for ")
		}
		f.sb.WriteString(formatType(x.Target) + ":\n")
		f.indent++
		for i, m := range x.Methods {
			if i > 0 {
				f.sb.WriteByte('\n')
			}
			f.formatDecl(m)
		}
		f.indent--
	case *ast.EffectDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		if x.Pub {
			f.sb.WriteString("pub ")
		}
		f.sb.WriteString("effect " + x.Name + formatTypeParams(x.TypeParams) + ":\n")
		f.indent++
		for _, op := range x.Ops {
			f.formatDecl(op)
		}
		f.indent--
	case *ast.LetDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		if x.Pub {
			f.sb.WriteString("pub ")
		}
		f.sb.WriteString("let " + x.Name)
		if x.Type != nil {
			f.sb.WriteString(": " + formatType(x.Type))
		}
		f.sb.WriteString(" = " + f.exprStr(x.Value) + "\n")
	case *ast.TestDecl:
		f.emitDoc(x.Doc)
		f.writeIndent()
		f.sb.WriteString(fmt.Sprintf("test %q:\n", x.Name))
		f.formatBlock(x.Body)
	}
}

func (f *formatter) writeFnHeader(x *ast.FnDecl) {
	f.sb.WriteString("fn " + x.Name + formatTypeParams(x.TypeParams) + "(")
	for i, p := range x.Params {
		if i > 0 {
			f.sb.WriteString(", ")
		}
		f.sb.WriteString(p.Name)
		if p.Type != nil {
			f.sb.WriteString(": " + formatType(p.Type))
		}
	}
	f.sb.WriteByte(')')
	if x.ReturnType != nil {
		f.sb.WriteString(" -> " + formatType(x.ReturnType))
	}
	if x.Effects != nil {
		f.sb.WriteString(" " + formatEffectRow(x.Effects))
	}
}

func (f *formatter) formatBlock(blk *ast.BlockExpr) {
	f.indent++
	for _, st := range blk.Stmts {
		f.emitCommentsBefore(st.GetSpan().StartPos().Line)
		f.formatStmt(st)
	}
	f.indent--
}

func (f *formatter) formatStmt(st ast.Stmt) {
	f.writeIndent()
	switch x := st.(type) {
	case *ast.LetStmt:
		f.sb.WriteString("let ")
		if x.Mut {
			f.sb.WriteString("mut ")
		}
		f.sb.WriteString(formatPat(x.Pat))
		if x.Type != nil {
			f.sb.WriteString(": " + formatType(x.Type))
		}
		f.sb.WriteString(" = " + f.exprStr(x.Value) + "\n")
	case *ast.AssignStmt:
		f.sb.WriteString(x.Target + " " + x.Op + " " + f.exprStr(x.Value) + "\n")
	case *ast.ForStmt:
		f.sb.WriteString("for " + formatPat(x.Pat) + " in " + f.exprStr(x.Iter) + ":\n")
		f.formatBlock(x.Body)
	case *ast.WhileStmt:
		f.sb.WriteString("while " + f.exprStr(x.Cond) + ":\n")
		f.formatBlock(x.Body)
	case *ast.ExprStmt:
		f.sb.WriteString(f.exprStr(x.Expr) + "\n")
	}
}

func (f *formatter) exprStr(e ast.Expr) string {
	if e == nil {
		return "()"
	}
	switch x := e.(type) {
	case *ast.IntLit:
		return x.Raw
	case *ast.FloatLit:
		return x.Raw
	case *ast.BoolLit:
		if x.Value {
			return "true"
		}
		return "false"
	case *ast.CharLit:
		return x.Raw
	case *ast.StringLit:
		if x.Raw != "" {
			return x.Raw
		}
		return fmt.Sprintf("%q", x.Value)
	case *ast.InterpStringExpr:
		var sb strings.Builder
		sb.WriteByte('"')
		for _, p := range x.Parts {
			if p.IsExpr {
				sb.WriteString("{" + f.exprStr(p.Expr) + "}")
			} else {
				sb.WriteString(escapeStr(p.Text))
			}
		}
		sb.WriteByte('"')
		return sb.String()
	case *ast.UnitLit:
		return "()"
	case *ast.IdentExpr:
		return x.Name
	case *ast.ListExpr:
		parts := make([]string, len(x.Elems))
		for i, el := range x.Elems {
			parts[i] = f.exprStr(el)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *ast.MapExpr:
		parts := make([]string, len(x.Entries))
		for i, ent := range x.Entries {
			parts[i] = f.exprStr(ent.Key) + ": " + f.exprStr(ent.Value)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case *ast.TupleExpr:
		parts := make([]string, len(x.Elems))
		for i, el := range x.Elems {
			parts[i] = f.exprStr(el)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *ast.UnaryExpr:
		return x.Op + f.exprStr(x.Expr)
	case *ast.BinaryExpr:
		return f.exprStr(x.Left) + " " + x.Op + " " + f.exprStr(x.Right)
	case *ast.CallExpr:
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			if a.Spread {
				parts[i] = ".." + f.exprStr(a.Value)
			} else if a.Name != "" {
				parts[i] = a.Name + ": " + f.exprStr(a.Value)
			} else {
				parts[i] = f.exprStr(a.Value)
			}
		}
		return f.exprStr(x.Callee) + "(" + strings.Join(parts, ", ") + ")"
	case *ast.FieldExpr:
		return f.exprStr(x.Obj) + "." + x.Field
	case *ast.IndexExpr:
		return f.exprStr(x.Obj) + "[" + f.exprStr(x.Index) + "]"
	case *ast.TryExpr:
		return f.exprStr(x.Expr) + "?"
	case *ast.ReturnExpr:
		if x.Value == nil {
			return "return"
		}
		return "return " + f.exprStr(x.Value)
	case *ast.BreakExpr:
		if x.Value == nil {
			return "break"
		}
		return "break " + f.exprStr(x.Value)
	case *ast.ContinueExpr:
		return "continue"
	case *ast.LambdaExpr:
		var ps string
		if len(x.Params) == 1 && x.Params[0].Type == nil {
			ps = x.Params[0].Name
		} else {
			parts := make([]string, len(x.Params))
			for i, p := range x.Params {
				if p.Type != nil {
					parts[i] = p.Name + ": " + formatType(p.Type)
				} else {
					parts[i] = p.Name
				}
			}
			ps = "(" + strings.Join(parts, ", ") + ")"
		}
		if blk, ok := x.Body.(*ast.BlockExpr); ok {
			var sub formatter
			sub.indent = f.indent
			sub.sb.WriteString(ps + " =>:\n")
			sub.formatBlock(blk)
			return strings.TrimRight(sub.sb.String(), "\n")
		}
		return ps + " => " + f.exprStr(x.Body)
	case *ast.IfExpr:
		var sub formatter
		sub.indent = f.indent
		if blk, ok := x.Then.(*ast.BlockExpr); ok {
			sub.sb.WriteString("if " + f.exprStr(x.Cond) + ":\n")
			sub.formatBlock(blk)
			if x.Else != nil {
				sub.writeIndent()
				if eif, ok := x.Else.(*ast.IfExpr); ok {
					sub.sb.WriteString("else " + sub.exprStr(eif))
				} else if eblk, ok := x.Else.(*ast.BlockExpr); ok {
					sub.sb.WriteString("else:\n")
					sub.formatBlock(eblk)
				} else {
					sub.sb.WriteString("else: " + f.exprStr(x.Else))
				}
			}
			return strings.TrimRight(sub.sb.String(), "\n")
		}
		out := "if " + f.exprStr(x.Cond) + ": " + f.exprStr(x.Then)
		if x.Else != nil {
			out += " else: " + f.exprStr(x.Else)
		}
		return out
	case *ast.MatchExpr:
		var sub formatter
		sub.indent = f.indent
		sub.sb.WriteString("match " + f.exprStr(x.Scrutinee) + ":\n")
		sub.indent++
		for _, arm := range x.Arms {
			sub.writeIndent()
			sub.sb.WriteString(formatPat(arm.Pat))
			if arm.Guard != nil {
				sub.sb.WriteString(" if " + f.exprStr(arm.Guard))
			}
			if blk, ok := arm.Body.(*ast.BlockExpr); ok {
				sub.sb.WriteString(":\n")
				sub.formatBlock(blk)
			} else {
				sub.sb.WriteString(": " + sub.exprStr(arm.Body) + "\n")
			}
		}
		sub.indent--
		return strings.TrimRight(sub.sb.String(), "\n")
	case *ast.HandleExpr:
		var sub formatter
		sub.indent = f.indent
		sub.sb.WriteString("handle " + f.exprStr(x.Expr) + ":\n")
		sub.indent++
		for _, arm := range x.Arms {
			sub.writeIndent()
			if arm.IsReturn {
				sub.sb.WriteString("return ")
				if len(arm.Params) > 0 {
					sub.sb.WriteString(formatPat(arm.Params[0]))
				}
			} else {
				if arm.Effect != "" {
					sub.sb.WriteString(arm.Effect + ".")
				}
				sub.sb.WriteString(arm.Op + "(")
				parts := make([]string, len(arm.Params))
				for i, p := range arm.Params {
					parts[i] = formatPat(p)
				}
				sub.sb.WriteString(strings.Join(parts, ", ") + ")")
			}
			if blk, ok := arm.Body.(*ast.BlockExpr); ok {
				sub.sb.WriteString(" =>\n")
				sub.formatBlock(blk)
			} else {
				sub.sb.WriteString(" => " + sub.exprStr(arm.Body) + "\n")
			}
		}
		sub.indent--
		return strings.TrimRight(sub.sb.String(), "\n")
	case *ast.ScopeExpr:
		var sub formatter
		sub.indent = f.indent
		sub.sb.WriteString("scope " + x.Name + ":\n")
		sub.formatBlock(x.Body)
		return strings.TrimRight(sub.sb.String(), "\n")
	case *ast.BlockExpr:
		var sub formatter
		sub.indent = f.indent
		sub.formatBlock(x)
		return strings.TrimRight(sub.sb.String(), "\n")
	}
	return ""
}

func formatTypeParams(tps []string) string {
	if len(tps) == 0 {
		return ""
	}
	return "[" + strings.Join(tps, ", ") + "]"
}

func formatType(t ast.TypeExpr) string {
	if t == nil {
		return ""
	}
	switch x := t.(type) {
	case *ast.NamedType:
		if len(x.Args) == 0 {
			return x.Name
		}
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			parts[i] = formatType(a)
		}
		return x.Name + "[" + strings.Join(parts, ", ") + "]"
	case *ast.OptType:
		return formatType(x.Inner) + "?"
	case *ast.TupleType:
		parts := make([]string, len(x.Elems))
		for i, el := range x.Elems {
			parts[i] = formatType(el)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *ast.FnType:
		parts := make([]string, len(x.Params))
		for i, p := range x.Params {
			parts[i] = formatType(p)
		}
		out := "fn(" + strings.Join(parts, ", ") + ") -> " + formatType(x.Ret)
		if x.Effects != nil {
			out += " " + formatEffectRow(x.Effects)
		}
		return out
	}
	return ""
}

func formatEffectRow(er *ast.EffectRow) string {
	parts := make([]string, len(er.Effects))
	for i, ref := range er.Effects {
		if len(ref.Args) == 0 {
			parts[i] = ref.Name
		} else {
			ap := make([]string, len(ref.Args))
			for j, a := range ref.Args {
				ap[j] = formatType(a)
			}
			parts[i] = ref.Name + "[" + strings.Join(ap, ", ") + "]"
		}
	}
	if len(parts) == 1 && er.Rest == "" {
		return "! " + parts[0]
	}
	if er.Rest != "" {
		if len(parts) == 0 {
			return "! {" + er.Rest + "}"
		}
		return "! {" + strings.Join(parts, ", ") + " | " + er.Rest + "}"
	}
	return "! {" + strings.Join(parts, ", ") + "}"
}

func formatPat(p ast.Pattern) string {
	switch x := p.(type) {
	case *ast.WildPat:
		return "_"
	case *ast.VarPat:
		return x.Name
	case *ast.LitPat:
		switch v := x.Value.(type) {
		case *ast.IntLit:
			return v.Raw
		case *ast.FloatLit:
			return v.Raw
		case *ast.BoolLit:
			if v.Value {
				return "true"
			}
			return "false"
		case *ast.CharLit:
			return v.Raw
		case *ast.StringLit:
			return v.Raw
		case *ast.UnitLit:
			return "()"
		}
	case *ast.TuplePat:
		parts := make([]string, len(x.Elems))
		for i, el := range x.Elems {
			parts[i] = formatPat(el)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *ast.ListPat:
		var parts []string
		for _, el := range x.Elems {
			parts = append(parts, formatPat(el))
		}
		if x.HasRest {
			if x.Rest == "_" {
				parts = append(parts, "..")
			} else {
				parts = append(parts, ".."+x.Rest)
			}
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *ast.CtorPat:
		name := x.Name
		if x.Qual != "" {
			name = x.Qual + "." + x.Name
		}
		if len(x.Fields) == 0 {
			return name
		}
		parts := make([]string, len(x.Fields))
		for i, fl := range x.Fields {
			if fl.Name != "" {
				parts[i] = fl.Name + ": " + formatPat(fl.Pat)
			} else {
				parts[i] = formatPat(fl.Pat)
			}
		}
		return name + "(" + strings.Join(parts, ", ") + ")"
	case *ast.OrPat:
		return formatPat(x.Left) + " | " + formatPat(x.Right)
	case *ast.AsPat:
		return x.Name + " @ " + formatPat(x.Pat)
	}
	return "_"
}

func escapeStr(s string) string {
	r := strings.NewReplacer(
		"\\", "\\\\",
		"\"", "\\\"",
		"\n", "\\n",
		"\r", "\\r",
		"\t", "\\t",
		"{", "\\{",
		"}", "\\}",
	)
	return r.Replace(s)
}
