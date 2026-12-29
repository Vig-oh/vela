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
	cs := &commentState{
		comments:     file.Comments,
		attachedDocs: collectAttachedDocs(file),
	}
	f := &formatter{
		file: sf,
		cs:   cs,
	}
	f.formatFile(file)
	out := strings.TrimRight(f.sb.String(), "\n") + "\n"
	return out, &bag
}

type commentState struct {
	comments     []token.Comment
	cIdx         int
	attachedDocs map[string]int
}

func addDocLines(m map[string]int, doc string) {
	if doc == "" {
		return
	}
	for _, ln := range strings.Split(doc, "\n") {
		m[strings.TrimSpace(ln)]++
	}
}

func collectAttachedDocs(file *ast.File) map[string]int {
	m := map[string]int{}
	var walkDecl func(d ast.Decl)
	walkDecl = func(d ast.Decl) {
		switch x := d.(type) {
		case *ast.FnDecl:
			addDocLines(m, x.Doc)
		case *ast.TypeDecl:
			addDocLines(m, x.Doc)
			for _, fl := range x.Fields {
				addDocLines(m, fl.Doc)
			}
			for _, v := range x.Variants {
				addDocLines(m, v.Doc)
			}
		case *ast.TraitDecl:
			addDocLines(m, x.Doc)
			for _, md := range x.Methods {
				walkDecl(md)
			}
		case *ast.ImplDecl:
			addDocLines(m, x.Doc)
			for _, md := range x.Methods {
				walkDecl(md)
			}
		case *ast.EffectDecl:
			addDocLines(m, x.Doc)
			for _, op := range x.Ops {
				walkDecl(op)
			}
		case *ast.LetDecl:
			addDocLines(m, x.Doc)
		case *ast.TestDecl:
			addDocLines(m, x.Doc)
		}
	}
	for _, d := range file.Decls {
		walkDecl(d)
	}
	return m
}

type formatter struct {
	file   *span.File
	cs     *commentState
	sb     strings.Builder
	indent int
}

func (f *formatter) writeIndent() {
	for i := 0; i < f.indent; i++ {
		f.sb.WriteString("    ")
	}
}

func (f *formatter) emitCommentsBefore(line int) {
	if f.cs == nil {
		return
	}
	var lastDocEnd int
	for f.cs.cIdx < len(f.cs.comments) {
		c := f.cs.comments[f.cs.cIdx]
		pos := c.Span.StartPos()
		if pos.Line >= line {
			break
		}
		// Leave column-1 comments for the enclosing top-level scope rather than indenting them into a block.
		if f.indent > 0 && pos.Col <= 1 {
			break
		}
		if c.Doc {
			// Skip doc comments that will be emitted directly from their attached AST node.
			txt := strings.TrimSpace(strings.TrimPrefix(strings.TrimRight(c.Text, " \t"), "///"))
			if f.cs.attachedDocs[txt] > 0 {
				f.cs.attachedDocs[txt]--
				f.cs.cIdx++
				continue
			}
			lastDocEnd = c.Span.EndPos().Line
		} else {
			lastDocEnd = 0
		}
		f.writeIndent()
		f.sb.WriteString(strings.TrimRight(c.Text, " \t"))
		f.sb.WriteByte('\n')
		f.cs.cIdx++
	}
	if lastDocEnd > 0 && line < (1<<29) && lastDocEnd+1 < line {
		f.sb.WriteByte('\n')
	}
}

func (f *formatter) emitCommentsUpTo(line int) {
	if f.cs == nil {
		return
	}
	f.emitCommentsBefore(line + 1)
}

func (f *formatter) emitTrailingComment(line int) {
	if f.cs == nil {
		return
	}
	if f.cs.cIdx < len(f.cs.comments) {
		c := f.cs.comments[f.cs.cIdx]
		if !c.Doc && c.Span.StartPos().Line == line {
			f.sb.WriteString("  ")
			f.sb.WriteString(strings.TrimRight(c.Text, " \t"))
			f.cs.cIdx++
		}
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
		f.emitTrailingComment(imp.Span.StartPos().Line)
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
		f.emitTrailingComment(a.Span.StartPos().Line)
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
			f.emitTrailingComment(x.Span.StartPos().Line)
			f.sb.WriteByte('\n')
			return
		}
		if len(x.Contracts) > 0 {
			f.emitTrailingComment(x.Span.StartPos().Line)
			f.sb.WriteByte('\n')
			f.indent++
			for _, con := range x.Contracts {
				f.emitCommentsBefore(con.Span.StartPos().Line)
				f.writeIndent()
				if con.IsEnsures {
					f.sb.WriteString("ensures ")
				} else {
					f.sb.WriteString("requires ")
				}
				f.sb.WriteString(f.exprStr(con.Expr))
				f.emitTrailingComment(con.Span.EndPos().Line)
				f.sb.WriteByte('\n')
			}
			f.indent--
		}
		if blk, ok := x.Body.(*ast.BlockExpr); ok {
			if len(x.Contracts) > 0 {
				f.writeIndent()
			}
			f.sb.WriteString(":")
			if len(x.Contracts) == 0 {
				f.emitTrailingComment(x.Span.StartPos().Line)
			}
			f.sb.WriteByte('\n')
			f.formatBlock(blk)
		} else {
			f.sb.WriteString(" = " + f.exprStr(x.Body))
			f.emitTrailingComment(x.Body.GetSpan().EndPos().Line)
			f.sb.WriteByte('\n')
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
			f.sb.WriteString(" = distinct " + formatType(x.Target))
			f.emitTrailingComment(x.Span.StartPos().Line)
			f.sb.WriteByte('\n')
		case ast.TypeAlias:
			f.sb.WriteString(" = " + formatType(x.Target))
			f.emitTrailingComment(x.Span.StartPos().Line)
			f.sb.WriteByte('\n')
		case ast.TypeRecord:
			f.sb.WriteString(":")
			f.emitTrailingComment(x.Span.StartPos().Line)
			f.sb.WriteByte('\n')
			f.indent++
			for _, fl := range x.Fields {
				f.emitCommentsBefore(fl.Span.StartPos().Line)
				f.emitDoc(fl.Doc)
				f.writeIndent()
				f.sb.WriteString(fl.Name + ": " + formatType(fl.Type))
				if fl.Default != nil {
					f.sb.WriteString(" = " + f.exprStr(fl.Default))
				}
				f.emitTrailingComment(fl.Span.EndPos().Line)
				f.sb.WriteByte('\n')
			}
			f.emitCommentsUpTo(x.Span.EndPos().Line)
			f.indent--
		case ast.TypeSum:
			f.sb.WriteString(":")
			f.emitTrailingComment(x.Span.StartPos().Line)
			f.sb.WriteByte('\n')
			f.indent++
			for _, v := range x.Variants {
				f.emitCommentsBefore(v.Span.StartPos().Line)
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
				f.emitTrailingComment(v.Span.EndPos().Line)
				f.sb.WriteByte('\n')
			}
			f.emitCommentsUpTo(x.Span.EndPos().Line)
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
		f.sb.WriteString(":")
		f.emitTrailingComment(x.Span.StartPos().Line)
		f.sb.WriteByte('\n')
		f.indent++
		for _, m := range x.Methods {
			f.emitCommentsBefore(m.Span.StartPos().Line)
			f.formatDecl(m)
		}
		f.emitCommentsUpTo(x.Span.EndPos().Line)
		f.indent--
	case *ast.ImplDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		f.sb.WriteString("impl" + formatTypeParams(x.TypeParams) + " ")
		if x.Trait != nil {
			f.sb.WriteString(formatType(x.Trait) + " for ")
		}
		f.sb.WriteString(formatType(x.Target) + ":")
		f.emitTrailingComment(x.Span.StartPos().Line)
		f.sb.WriteByte('\n')
		f.indent++
		for i, m := range x.Methods {
			if i > 0 {
				f.sb.WriteByte('\n')
			}
			f.emitCommentsBefore(m.Span.StartPos().Line)
			f.formatDecl(m)
		}
		f.emitCommentsUpTo(x.Span.EndPos().Line)
		f.indent--
	case *ast.EffectDecl:
		f.emitDoc(x.Doc)
		f.formatAttrs(x.Attrs)
		f.writeIndent()
		if x.Pub {
			f.sb.WriteString("pub ")
		}
		f.sb.WriteString("effect " + x.Name + formatTypeParams(x.TypeParams) + ":")
		f.emitTrailingComment(x.Span.StartPos().Line)
		f.sb.WriteByte('\n')
		f.indent++
		for _, op := range x.Ops {
			f.emitCommentsBefore(op.Span.StartPos().Line)
			f.formatDecl(op)
		}
		f.emitCommentsUpTo(x.Span.EndPos().Line)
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
		f.sb.WriteString(" = " + f.exprStr(x.Value))
		f.emitTrailingComment(x.Span.EndPos().Line)
		f.sb.WriteByte('\n')
	case *ast.TestDecl:
		f.emitDoc(x.Doc)
		f.writeIndent()
		f.sb.WriteString(fmt.Sprintf("test %q:", x.Name))
		f.emitTrailingComment(x.Span.StartPos().Line)
		f.sb.WriteByte('\n')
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
	f.emitCommentsUpTo(blk.Span.EndPos().Line)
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
		f.sb.WriteString(" = " + f.exprStr(x.Value))
		if x.Value == nil || !isBlockExpr(x.Value) {
			f.emitTrailingComment(x.Span.EndPos().Line)
		}
		f.sb.WriteByte('\n')
	case *ast.AssignStmt:
		f.sb.WriteString(x.Target + " " + x.Op + " " + f.exprStr(x.Value))
		f.emitTrailingComment(x.Span.EndPos().Line)
		f.sb.WriteByte('\n')
	case *ast.ForStmt:
		f.sb.WriteString("for " + formatPat(x.Pat) + " in " + f.exprStr(x.Iter) + ":")
		f.emitTrailingComment(x.Span.StartPos().Line)
		f.sb.WriteByte('\n')
		f.formatBlock(x.Body)
	case *ast.WhileStmt:
		f.sb.WriteString("while " + f.exprStr(x.Cond) + ":")
		f.emitTrailingComment(x.Span.StartPos().Line)
		f.sb.WriteByte('\n')
		f.formatBlock(x.Body)
	case *ast.ExprStmt:
		f.sb.WriteString(f.exprStr(x.Expr))
		if !isBlockExpr(x.Expr) {
			f.emitTrailingComment(x.Span.EndPos().Line)
		}
		f.sb.WriteByte('\n')
	}
}

func isBlockExpr(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.BlockExpr, *ast.MatchExpr, *ast.HandleExpr, *ast.ScopeExpr:
		return true
	case *ast.IfExpr:
		_, ok := x.Then.(*ast.BlockExpr)
		return ok
	case *ast.LambdaExpr:
		_, ok := x.Body.(*ast.BlockExpr)
		return ok
	}
	return false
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
		opStr := f.exprStrPrec(x.Expr, 100, "", false)
		return x.Op + opStr
	case *ast.BinaryExpr:
		return f.exprStrPrec(x, 0, "", false)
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
		return f.exprStrPrec(x.Callee, 100, "", false) + "(" + strings.Join(parts, ", ") + ")"
	case *ast.FieldExpr:
		return f.exprStrPrec(x.Obj, 100, "", false) + "." + x.Field
	case *ast.IndexExpr:
		return f.exprStrPrec(x.Obj, 100, "", false) + "[" + f.exprStr(x.Index) + "]"
	case *ast.TryExpr:
		return f.exprStrPrec(x.Expr, 100, "", false) + "?"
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
			sub := formatter{file: f.file, cs: f.cs, indent: f.indent}
			sub.sb.WriteString(ps + " =>:")
			sub.emitTrailingComment(x.Span.StartPos().Line)
			sub.sb.WriteByte('\n')
			sub.formatBlock(blk)
			return strings.TrimRight(sub.sb.String(), "\n")
		}
		return ps + " => " + f.exprStr(x.Body)
	case *ast.IfExpr:
		sub := formatter{file: f.file, cs: f.cs, indent: f.indent}
		if blk, ok := x.Then.(*ast.BlockExpr); ok {
			sub.sb.WriteString("if " + f.exprStr(x.Cond) + ":")
			sub.emitTrailingComment(x.Span.StartPos().Line)
			sub.sb.WriteByte('\n')
			sub.formatBlock(blk)
			if x.Else != nil {
				sub.emitCommentsBefore(x.Else.GetSpan().StartPos().Line)
				sub.writeIndent()
				if eif, ok := x.Else.(*ast.IfExpr); ok {
					sub.sb.WriteString("else " + sub.exprStr(eif))
				} else if eblk, ok := x.Else.(*ast.BlockExpr); ok {
					sub.sb.WriteString("else:")
					sub.emitTrailingComment(x.Else.GetSpan().StartPos().Line)
					sub.sb.WriteByte('\n')
					sub.formatBlock(eblk)
				} else {
					sub.sb.WriteString("else: " + f.exprStr(x.Else))
					sub.emitTrailingComment(x.Else.GetSpan().EndPos().Line)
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
		sub := formatter{file: f.file, cs: f.cs, indent: f.indent}
		sub.sb.WriteString("match " + f.exprStr(x.Scrutinee) + ":")
		sub.emitTrailingComment(x.Span.StartPos().Line)
		sub.sb.WriteByte('\n')
		sub.indent++
		for _, arm := range x.Arms {
			sub.emitCommentsBefore(arm.Span.StartPos().Line)
			sub.writeIndent()
			sub.sb.WriteString(formatPat(arm.Pat))
			if arm.Guard != nil {
				sub.sb.WriteString(" if " + f.exprStr(arm.Guard))
			}
			if blk, ok := arm.Body.(*ast.BlockExpr); ok {
				sub.sb.WriteString(":")
				sub.emitTrailingComment(arm.Span.StartPos().Line)
				sub.sb.WriteByte('\n')
				sub.formatBlock(blk)
			} else {
				sub.sb.WriteString(": " + sub.exprStr(arm.Body))
				if !isBlockExpr(arm.Body) {
					sub.emitTrailingComment(arm.Span.EndPos().Line)
				}
				sub.sb.WriteByte('\n')
			}
		}
		sub.emitCommentsUpTo(x.Span.EndPos().Line)
		sub.indent--
		return strings.TrimRight(sub.sb.String(), "\n")
	case *ast.HandleExpr:
		sub := formatter{file: f.file, cs: f.cs, indent: f.indent}
		sub.sb.WriteString("handle " + f.exprStr(x.Expr) + ":")
		sub.emitTrailingComment(x.Span.StartPos().Line)
		sub.sb.WriteByte('\n')
		sub.indent++
		for _, arm := range x.Arms {
			sub.emitCommentsBefore(arm.Span.StartPos().Line)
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
				sub.sb.WriteString(" =>")
				sub.emitTrailingComment(arm.Span.StartPos().Line)
				sub.sb.WriteByte('\n')
				sub.formatBlock(blk)
			} else {
				sub.sb.WriteString(" => " + sub.exprStr(arm.Body))
				if !isBlockExpr(arm.Body) {
					sub.emitTrailingComment(arm.Span.EndPos().Line)
				}
				sub.sb.WriteByte('\n')
			}
		}
		sub.emitCommentsUpTo(x.Span.EndPos().Line)
		sub.indent--
		return strings.TrimRight(sub.sb.String(), "\n")
	case *ast.ScopeExpr:
		sub := formatter{file: f.file, cs: f.cs, indent: f.indent}
		sub.sb.WriteString("scope " + x.Name + ":")
		sub.emitTrailingComment(x.Span.StartPos().Line)
		sub.sb.WriteByte('\n')
		sub.formatBlock(x.Body)
		return strings.TrimRight(sub.sb.String(), "\n")
	case *ast.BlockExpr:
		sub := formatter{file: f.file, cs: f.cs, indent: f.indent}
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

func binPrec(op string) (prec int, nonAssoc bool, rightAssoc bool) {
	switch op {
	case "|>":
		return 10, false, false
	case "??":
		return 20, false, true
	case "||":
		return 30, false, false
	case "&&":
		return 40, false, false
	case "==", "!=", "<", "<=", ">", ">=":
		return 50, true, false
	case "..", "..=":
		return 60, true, false
	case "+", "-":
		return 70, op == "-", false
	case "*", "/", "%":
		return 80, op != "*", false
	default:
		return 0, false, false
	}
}

func (f *formatter) exprStrPrec(e ast.Expr, parentPrec int, parentOp string, isRight bool) string {
	if _, isUn := e.(*ast.UnaryExpr); isUn && parentPrec >= 100 {
		return "(" + f.exprStr(e) + ")"
	}
	b, ok := e.(*ast.BinaryExpr)
	if !ok {
		return f.exprStr(e)
	}
	prec, _, rightAssoc := binPrec(b.Op)
	left := f.exprStrPrec(b.Left, prec, b.Op, false)
	right := f.exprStrPrec(b.Right, prec, b.Op, true)
	s := left + " " + b.Op + " " + right
	needParen := prec < parentPrec
	if !needParen && prec == parentPrec {
		if isRight {
			if parentOp == "-" || parentOp == "/" || parentOp == "%" || parentOp == "==" || parentOp == "!=" || parentOp == "<" || parentOp == "<=" || parentOp == ">" || parentOp == ">=" || parentOp == ".." || parentOp == "..=" {
				needParen = true
			}
		} else if rightAssoc {
			needParen = true
		}
	}
	if needParen {
		return "(" + s + ")"
	}
	return s
}
