// Package parser parses Vela token streams into AST nodes with error recovery.
package parser

import (
	"strconv"
	"strings"
	"unicode"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/lexer"
	"vela/internal/span"
	"vela/internal/token"
)

// Parser holds parser state.
type Parser struct {
	file     *span.File
	tokens   []token.Token
	comments []token.Comment
	pos      int
	diags    *diag.Bag
}

// Parse lexes and parses a Vela source file into an ast.File.
func Parse(file *span.File, diags *diag.Bag) *ast.File {
	lexRes := lexer.Tokenize(file, diags)
	p := &Parser{
		file:     file,
		tokens:   lexRes.Tokens,
		comments: lexRes.Comments,
		diags:    diags,
	}
	return p.parseFile()
}

func (p *Parser) cur() token.Token {
	if p.pos >= len(p.tokens) {
		return p.tokens[len(p.tokens)-1]
	}
	return p.tokens[p.pos]
}

func (p *Parser) peek(offset int) token.Token {
	idx := p.pos + offset
	if idx < 0 {
		idx = 0
	}
	if idx >= len(p.tokens) {
		return p.tokens[len(p.tokens)-1]
	}
	return p.tokens[idx]
}

func (p *Parser) advance() token.Token {
	tk := p.cur()
	if p.pos < len(p.tokens)-1 {
		p.pos++
	}
	return tk
}

func (p *Parser) match(kinds ...token.Kind) bool {
	for _, k := range kinds {
		if p.cur().Kind == k {
			p.advance()
			return true
		}
	}
	return false
}

func (p *Parser) expect(kind token.Kind, msg string) token.Token {
	if p.cur().Kind == kind {
		return p.advance()
	}
	p.diags.ErrorWithLabel(p.cur().Span, "E0100", msg, "found "+p.cur().Kind.String())
	return token.Token{Kind: kind, Span: p.cur().Span}
}

func (p *Parser) skipNewlines() {
	for p.cur().Kind == token.Newline || p.cur().Kind == token.Semi {
		p.advance()
	}
}

func (p *Parser) expectLineEnd() {
	if p.cur().Kind == token.Newline || p.cur().Kind == token.Semi {
		p.skipNewlines()
		return
	}
	if p.peek(-1).Kind == token.Dedent || p.peek(-1).Kind == token.Newline {
		return
	}
	if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF || p.cur().Kind == token.RParen || p.cur().Kind == token.RBracket || p.cur().Kind == token.RBrace {
		return
	}
	p.diags.ErrorWithLabel(p.cur().Span, "E0101", "expected end of line", "unexpected "+p.cur().Kind.String())
	for p.cur().Kind != token.Newline && p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.advance()
	}
	p.skipNewlines()
}

// docBefore returns contiguous /// doc comment lines immediately preceding byte offset start.
func (p *Parser) docBefore(offset int) string {
	var lines []string
	targetLine := p.file.Position(offset).Line - 1
	for i := len(p.comments) - 1; i >= 0; i-- {
		c := p.comments[i]
		if !c.Doc {
			if c.Span.StartPos().Line == targetLine {
				break
			}
			continue
		}
		line := c.Span.StartPos().Line
		if line == targetLine {
			txt := strings.TrimPrefix(c.Text, "///")
			txt = strings.TrimPrefix(txt, " ")
			lines = append([]string{txt}, lines...)
			targetLine--
		} else if line < targetLine {
			break
		}
	}
	return strings.Join(lines, "\n")
}

func (p *Parser) parseFile() *ast.File {
	f := &ast.File{
		Path:     p.file.Name,
		Comments: p.comments,
		Span:     span.Span{File: p.file, Start: 0, End: len(p.file.Content)},
	}
	p.skipNewlines()
	for p.cur().Kind != token.EOF {
		if p.cur().Kind == token.Import {
			if imp := p.parseImport(); imp != nil {
				f.Imports = append(f.Imports, imp)
			}
			p.skipNewlines()
			continue
		}
		decl := p.parseTopDecl()
		if decl != nil {
			f.Decls = append(f.Decls, decl)
		} else {
			p.syncTop()
		}
		p.skipNewlines()
	}
	return f
}

func (p *Parser) syncTop() {
	for p.cur().Kind != token.EOF {
		switch p.cur().Kind {
		case token.Pub, token.Fn, token.Type, token.Trait, token.Impl, token.Effect, token.Let, token.Test, token.Import, token.At:
			return
		}
		p.advance()
	}
}

func (p *Parser) parseImport() *ast.ImportDecl {
	start := p.expect(token.Import, "expected 'import'").Span
	var pathParts []string
	// Handle ./foo, ../foo, std/list
	if p.cur().Kind == token.Dot || p.cur().Kind == token.DotDot {
		pathParts = append(pathParts, p.advance().Raw)
		if p.match(token.Slash) {
			// continue reading path segments
		}
	}
	for {
		if p.cur().Kind == token.Ident || isKeywordName(p.cur().Kind) {
			pathParts = append(pathParts, p.advance().Raw)
		} else if p.cur().Kind == token.DotDot {
			pathParts = append(pathParts, p.advance().Raw)
		} else {
			p.diags.ErrorWithLabel(p.cur().Span, "E0102", "expected module path segment in import", "found "+p.cur().Kind.String())
			break
		}
		if p.match(token.Slash) {
			continue
		}
		break
	}
	path := strings.Join(pathParts, "/")
	if strings.HasPrefix(path, ".//") {
		path = "./" + path[3:]
	}
	if strings.HasPrefix(path, "..//") {
		path = "../" + path[4:]
	}

	imp := &ast.ImportDecl{Path: path, Span: start}
	if p.match(token.As) {
		imp.Alias = p.expect(token.Ident, "expected alias name after 'as'").Raw
	} else if p.match(token.Dot) {
		p.expect(token.LBrace, "expected '{' for selective import")
		for p.cur().Kind != token.RBrace && p.cur().Kind != token.EOF {
			imp.Items = append(imp.Items, p.expect(token.Ident, "expected imported item name").Raw)
			if !p.match(token.Comma) {
				break
			}
		}
		end := p.expect(token.RBrace, "expected '}' to close selective import").Span
		imp.Span = span.Merge(start, end)
	}
	imp.Span = span.Merge(start, p.peek(-1).Span)
	p.expectLineEnd()
	return imp
}

func (p *Parser) parseAttrs() []*ast.Attr {
	var attrs []*ast.Attr
	for p.cur().Kind == token.At {
		start := p.advance().Span
		name := p.expect(token.Ident, "expected attribute name after '@'").Raw
		attr := &ast.Attr{Name: name, Span: start}
		if p.match(token.LParen) {
			for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
				attr.Args = append(attr.Args, p.parseExpr())
				if !p.match(token.Comma) {
					break
				}
			}
			end := p.expect(token.RParen, "expected ')' after attribute arguments").Span
			attr.Span = span.Merge(start, end)
		}
		p.skipNewlines()
		attrs = append(attrs, attr)
	}
	return attrs
}

func (p *Parser) parseTopDecl() ast.Decl {
	firstStart := p.cur().Span.Start
	attrs := p.parseAttrs()
	doc := p.docBefore(firstStart)
	if doc == "" {
		doc = p.docBefore(p.cur().Span.Start)
	}
	if p.cur().Kind == token.Test {
		return p.parseTestDecl(doc)
	}
	pub := p.match(token.Pub)

	switch p.cur().Kind {
	case token.Fn:
		return p.parseFnDecl(doc, attrs, pub, true)
	case token.Type:
		return p.parseTypeDecl(doc, attrs, pub)
	case token.Trait:
		return p.parseTraitDecl(doc, attrs, pub)
	case token.Impl:
		if pub {
			p.diags.Errorf(p.peek(-1).Span, "E0103", "'impl' blocks cannot be marked 'pub'")
		}
		return p.parseImplDecl(doc, attrs)
	case token.Effect:
		return p.parseEffectDecl(doc, attrs, pub)
	case token.Let:
		return p.parseLetDecl(doc, attrs, pub)
	default:
		p.diags.ErrorWithLabel(p.cur().Span, "E0104", "expected top-level declaration", "found "+p.cur().Kind.String())
		return nil
	}
}

func (p *Parser) parseTypeParams() []string {
	if !p.match(token.LBracket) {
		return nil
	}
	var params []string
	for p.cur().Kind != token.RBracket && p.cur().Kind != token.EOF {
		params = append(params, p.expect(token.Ident, "expected type parameter name").Raw)
		if !p.match(token.Comma) {
			break
		}
	}
	p.expect(token.RBracket, "expected ']' to close type parameters")
	return params
}

func (p *Parser) parseParams(requireType bool) []ast.Param {
	p.expect(token.LParen, "expected '('")
	var params []ast.Param
	for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
		start := p.cur().Span
		name := p.expectIdentOrSelf("expected parameter name")
		var ty ast.TypeExpr
		if p.match(token.Colon) {
			ty = p.parseType()
		} else if requireType && name != "self" {
			// allow optional type on self or inferred private fns
		}
		end := p.peek(-1).Span
		params = append(params, ast.Param{Name: name, Type: ty, Span: span.Merge(start, end)})
		if !p.match(token.Comma) {
			break
		}
	}
	p.expect(token.RParen, "expected ')'")
	return params
}

func (p *Parser) parseEffectRef() ast.EffectRef {
	start := p.cur().Span
	name := p.expect(token.Ident, "expected effect name").Raw
	var args []ast.TypeExpr
	if p.match(token.LBracket) {
		for p.cur().Kind != token.RBracket && p.cur().Kind != token.EOF {
			args = append(args, p.parseType())
			if !p.match(token.Comma) {
				break
			}
		}
		p.expect(token.RBracket, "expected ']' in effect type arguments")
	}
	return ast.EffectRef{Name: name, Args: args, Span: span.Merge(start, p.peek(-1).Span)}
}

func (p *Parser) parseEffectRow() *ast.EffectRow {
	start := p.expect(token.Bang, "expected '!'").Span
	row := &ast.EffectRow{Span: start}
	if p.match(token.LBrace) {
		for p.cur().Kind != token.RBrace && p.cur().Kind != token.EOF {
			if p.match(token.Pipe) {
				row.Rest = p.expect(token.Ident, "expected row variable name after '|'").Raw
				break
			}
			row.Effects = append(row.Effects, p.parseEffectRef())
			if p.match(token.Comma) {
				continue
			}
			if p.match(token.Pipe) {
				row.Rest = p.expect(token.Ident, "expected row variable name after '|'").Raw
				break
			}
			break
		}
		end := p.expect(token.RBrace, "expected '}' to close effect row").Span
		row.Span = span.Merge(start, end)
	} else {
		eff := p.parseEffectRef()
		if eff.Name != "Pure" {
			row.Effects = append(row.Effects, eff)
		}
		row.Span = span.Merge(start, eff.Span)
	}
	return row
}

func (p *Parser) parseFnDecl(doc string, attrs []*ast.Attr, pub, allowBody bool) *ast.FnDecl {
	start := p.expect(token.Fn, "expected 'fn'").Span
	name := p.expectIdentOrKeyword("expected function name")
	tparams := p.parseTypeParams()
	params := p.parseParams(false)

	var retType ast.TypeExpr
	if p.match(token.Arrow) {
		retType = p.parseType()
	}

	var effs *ast.EffectRow
	if p.cur().Kind == token.Bang {
		effs = p.parseEffectRow()
	}

	fn := &ast.FnDecl{
		Doc:        doc,
		Attrs:      attrs,
		Pub:        pub,
		Name:       name,
		TypeParams: tparams,
		Params:     params,
		ReturnType: retType,
		Effects:    effs,
		Span:       start,
	}

	if !allowBody {
		fn.Span = span.Merge(start, p.peek(-1).Span)
		p.expectLineEnd()
		return fn
	}

	// Signature-only declaration (e.g. trait default-less method or @extern)
	if p.cur().Kind == token.Newline && !p.nextStartsContractsOrColon() {
		fn.Span = span.Merge(start, p.peek(-1).Span)
		p.skipNewlines()
		return fn
	}

	// Parse optional requires/ensures contracts on same line or indented before ':'/'='
	if p.cur().Kind == token.Newline && p.nextStartsContractsOrColon() {
		p.skipNewlines()
		indented := p.match(token.Indent)
		for p.cur().Kind == token.Requires || p.cur().Kind == token.Ensures {
			isEns := p.advance().Kind == token.Ensures
			cStart := p.peek(-1).Span
			cExpr := p.parseExpr()
			fn.Contracts = append(fn.Contracts, ast.Contract{
				IsEnsures: isEns,
				Expr:      cExpr,
				Span:      span.Merge(cStart, cExpr.GetSpan()),
			})
			p.skipNewlines()
		}
		if indented {
			p.expect(token.Dedent, "expected dedent after contract clauses")
			p.skipNewlines()
		}
	} else {
		for p.cur().Kind == token.Requires || p.cur().Kind == token.Ensures {
			isEns := p.advance().Kind == token.Ensures
			cStart := p.peek(-1).Span
			cExpr := p.parseExpr()
			fn.Contracts = append(fn.Contracts, ast.Contract{
				IsEnsures: isEns,
				Expr:      cExpr,
				Span:      span.Merge(cStart, cExpr.GetSpan()),
			})
		}
	}

	if p.match(token.Eq) {
		p.skipNewlines()
		indented := p.match(token.Indent)
		fn.Body = p.parseExpr()
		fn.Span = span.Merge(start, fn.Body.GetSpan())
		if indented {
			p.skipNewlines()
			p.expect(token.Dedent, "expected dedent after function body")
		} else {
			p.expectLineEnd()
		}
	} else if p.match(token.Colon) {
		fn.Body = p.parseBlockOrInline()
		fn.Span = span.Merge(start, fn.Body.GetSpan())
	} else if hasExternAttr(attrs) {
		fn.Span = span.Merge(start, p.peek(-1).Span)
		p.expectLineEnd()
	} else {
		p.diags.ErrorWithLabel(p.cur().Span, "E0105", "expected ':' or '=' to begin function body", "found "+p.cur().Kind.String())
		fn.Span = span.Merge(start, p.cur().Span)
	}
	return fn
}

func (p *Parser) nextStartsContractsOrColon() bool {
	i := 0
	for p.peek(i).Kind == token.Newline {
		i++
	}
	if p.peek(i).Kind == token.Indent {
		i++
	}
	k := p.peek(i).Kind
	return k == token.Requires || k == token.Ensures || k == token.Colon
}

func hasExternAttr(attrs []*ast.Attr) bool {
	for _, a := range attrs {
		if a.Name == "extern" {
			return true
		}
	}
	return false
}

func (p *Parser) parseTypeDecl(doc string, attrs []*ast.Attr, pub bool) *ast.TypeDecl {
	start := p.expect(token.Type, "expected 'type'").Span
	name := p.expect(token.Ident, "expected type name").Raw
	tparams := p.parseTypeParams()
	td := &ast.TypeDecl{
		Doc:        doc,
		Attrs:      attrs,
		Pub:        pub,
		Name:       name,
		TypeParams: tparams,
		Span:       start,
	}

	if p.match(token.Eq) {
		if p.match(token.Distinct) {
			td.Kind = ast.TypeDistinct
		} else {
			td.Kind = ast.TypeAlias
		}
		td.Target = p.parseType()
		td.Span = span.Merge(start, td.Target.GetSpan())
		p.expectLineEnd()
		return td
	}

	p.expect(token.Colon, "expected ':' or '=' in type declaration")
	p.expect(token.Newline, "expected newline after ':' in type declaration")
	p.expect(token.Indent, "expected indented fields or variants in type declaration")

	isRecord := false
	isSum := false
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		itemStart := p.cur().Span
		itemDoc := p.docBefore(itemStart.Start)
		itemName := p.expect(token.Ident, "expected field or variant name").Raw

		if p.cur().Kind == token.Colon {
			// Record field: name: Type [= default]
			isRecord = true
			p.advance()
			fty := p.parseType()
			var def ast.Expr
			if p.match(token.Eq) {
				def = p.parseExpr()
			}
			td.Fields = append(td.Fields, ast.FieldDef{
				Doc:     itemDoc,
				Name:    itemName,
				Type:    fty,
				Default: def,
				Span:    span.Merge(itemStart, p.peek(-1).Span),
			})
		} else {
			// Sum variant: Variant[(fields...)]
			isSum = true
			v := ast.VariantDef{Doc: itemDoc, Name: itemName, Span: itemStart}
			if p.match(token.LParen) {
				for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
					fStart := p.cur().Span
					if p.cur().Kind == token.Ident && p.peek(1).Kind == token.Colon {
						fname := p.advance().Raw
						p.advance()
						fty := p.parseType()
						v.Fields = append(v.Fields, ast.FieldDef{Name: fname, Type: fty, Span: span.Merge(fStart, fty.GetSpan())})
					} else {
						fty := p.parseType()
						v.Fields = append(v.Fields, ast.FieldDef{Type: fty, Span: fty.GetSpan()})
					}
					if !p.match(token.Comma) {
						break
					}
				}
				p.expect(token.RParen, "expected ')' after variant payload")
			}
			v.Span = span.Merge(itemStart, p.peek(-1).Span)
			td.Variants = append(td.Variants, v)
		}
		p.expectLineEnd()
	}
	if isRecord && isSum {
		p.diags.Errorf(td.Span, "E0106", "type %q mixes record fields and sum variants", name)
	}
	if isRecord {
		td.Kind = ast.TypeRecord
	} else {
		td.Kind = ast.TypeSum
	}
	end := p.expect(token.Dedent, "expected dedent after type body").Span
	td.Span = span.Merge(start, end)
	return td
}

func (p *Parser) parseTraitDecl(doc string, attrs []*ast.Attr, pub bool) *ast.TraitDecl {
	start := p.expect(token.Trait, "expected 'trait'").Span
	name := p.expect(token.Ident, "expected trait name").Raw
	tparams := p.parseTypeParams()
	var supers []ast.TypeExpr
	if p.match(token.Colon) {
		// Either supertraits followed by ':' OR immediate body newline
		if p.cur().Kind != token.Newline {
			for {
				supers = append(supers, p.parseType())
				if !p.match(token.Plus) && !p.match(token.Comma) {
					break
				}
			}
			p.expect(token.Colon, "expected ':' after supertraits")
		}
	} else {
		p.expect(token.Colon, "expected ':' in trait declaration")
	}

	p.expect(token.Newline, "expected newline after trait header")
	p.expect(token.Indent, "expected indented trait methods")

	tr := &ast.TraitDecl{
		Doc:         doc,
		Attrs:       attrs,
		Pub:         pub,
		Name:        name,
		TypeParams:  tparams,
		SuperTraits: supers,
		Span:        start,
	}
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		mDoc := p.docBefore(p.cur().Span.Start)
		m := p.parseFnDecl(mDoc, nil, false, p.traitMethodHasBody())
		tr.Methods = append(tr.Methods, m)
	}
	end := p.expect(token.Dedent, "expected dedent after trait body").Span
	tr.Span = span.Merge(start, end)
	return tr
}

func (p *Parser) traitMethodHasBody() bool {
	// Look ahead past fn header on this logical line to see if '=' or ':' appears.
	depth := 0
	for i := 0; p.pos+i < len(p.tokens); i++ {
		k := p.peek(i).Kind
		switch k {
		case token.LParen, token.LBracket, token.LBrace:
			depth++
		case token.RParen, token.RBracket, token.RBrace:
			if depth > 0 {
				depth--
			}
		case token.Eq, token.Colon:
			if depth == 0 {
				return true
			}
		case token.Newline, token.EOF, token.Dedent:
			if depth == 0 {
				return false
			}
		}
	}
	return false
}

func (p *Parser) parseImplDecl(doc string, attrs []*ast.Attr) *ast.ImplDecl {
	start := p.expect(token.Impl, "expected 'impl'").Span
	tparams := p.parseTypeParams()
	first := p.parseType()
	impl := &ast.ImplDecl{
		Doc:        doc,
		Attrs:      attrs,
		TypeParams: tparams,
		Span:       start,
	}
	if p.match(token.For) {
		impl.Trait = first
		impl.Target = p.parseType()
	} else {
		impl.Target = first
	}
	p.expect(token.Colon, "expected ':' in impl block")
	p.expect(token.Newline, "expected newline after impl header")
	p.expect(token.Indent, "expected indented methods in impl block")
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		mAttrs := p.parseAttrs()
		mDoc := p.docBefore(p.cur().Span.Start)
		mPub := p.match(token.Pub)
		impl.Methods = append(impl.Methods, p.parseFnDecl(mDoc, mAttrs, mPub, true))
	}
	end := p.expect(token.Dedent, "expected dedent after impl block").Span
	impl.Span = span.Merge(start, end)
	return impl
}

func (p *Parser) parseEffectDecl(doc string, attrs []*ast.Attr, pub bool) *ast.EffectDecl {
	start := p.expect(token.Effect, "expected 'effect'").Span
	name := p.expect(token.Ident, "expected effect name").Raw
	tparams := p.parseTypeParams()
	p.expect(token.Colon, "expected ':' in effect declaration")
	p.expect(token.Newline, "expected newline after effect header")
	p.expect(token.Indent, "expected indented effect operations")

	eff := &ast.EffectDecl{
		Doc:        doc,
		Attrs:      attrs,
		Pub:        pub,
		Name:       name,
		TypeParams: tparams,
		Span:       start,
	}
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		opDoc := p.docBefore(p.cur().Span.Start)
		eff.Ops = append(eff.Ops, p.parseFnDecl(opDoc, nil, false, false))
	}
	end := p.expect(token.Dedent, "expected dedent after effect declaration").Span
	eff.Span = span.Merge(start, end)
	return eff
}

func (p *Parser) parseLetDecl(doc string, attrs []*ast.Attr, pub bool) *ast.LetDecl {
	start := p.expect(token.Let, "expected 'let'").Span
	name := p.expect(token.Ident, "expected constant name").Raw
	var ty ast.TypeExpr
	if p.match(token.Colon) {
		ty = p.parseType()
	}
	p.expect(token.Eq, "expected '=' in top-level let declaration")
	val := p.parseExpr()
	p.expectLineEnd()
	return &ast.LetDecl{
		Doc:   doc,
		Attrs: attrs,
		Pub:   pub,
		Name:  name,
		Type:  ty,
		Value: val,
		Span:  span.Merge(start, val.GetSpan()),
	}
}

func (p *Parser) parseTestDecl(doc string) *ast.TestDecl {
	start := p.expect(token.Test, "expected 'test'").Span
	nameTok := p.expect(token.String, "expected test name string literal")
	p.expect(token.Colon, "expected ':' after test name")
	body := p.parseBlock()
	return &ast.TestDecl{
		Doc:  doc,
		Name: nameTok.Literal,
		Body: body,
		Span: span.Merge(start, body.Span),
	}
}

// --- Blocks & Statements ---

func (p *Parser) parseBlock() *ast.BlockExpr {
	start := p.cur().Span
	p.skipNewlines()
	p.expect(token.Indent, "expected indented block")
	var stmts []ast.Stmt
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		stmt := p.parseStmt()
		if stmt != nil {
			stmts = append(stmts, stmt)
		}
	}
	end := p.expect(token.Dedent, "expected dedent to close block").Span
	return &ast.BlockExpr{Stmts: stmts, Span: span.Merge(start, end)}
}

func (p *Parser) parseBlockOrInline() ast.Expr {
	if p.cur().Kind == token.Newline {
		return p.parseBlock()
	}
	e := p.parseExpr()
	p.expectLineEnd()
	return e
}

func (p *Parser) parseStmt() ast.Stmt {
	switch p.cur().Kind {
	case token.Let:
		start := p.advance().Span
		mut := p.match(token.Mut)
		pat := p.parsePattern()
		var ty ast.TypeExpr
		if p.match(token.Colon) {
			ty = p.parseType()
		}
		p.expect(token.Eq, "expected '=' in let binding")
		val := p.parseExpr()
		p.expectLineEnd()
		return &ast.LetStmt{Mut: mut, Pat: pat, Type: ty, Value: val, Span: span.Merge(start, val.GetSpan())}
	case token.For:
		start := p.advance().Span
		pat := p.parsePattern()
		p.expect(token.In, "expected 'in' in for loop")
		iter := p.parseExpr()
		p.expect(token.Colon, "expected ':' in for loop")
		body := p.parseBlock()
		return &ast.ForStmt{Pat: pat, Iter: iter, Body: body, Span: span.Merge(start, body.Span)}
	case token.While:
		start := p.advance().Span
		cond := p.parseExpr()
		p.expect(token.Colon, "expected ':' in while loop")
		body := p.parseBlock()
		return &ast.WhileStmt{Cond: cond, Body: body, Span: span.Merge(start, body.Span)}
	case token.Ident:
		if isAssignOp(p.peek(1).Kind) {
			target := p.advance()
			op := p.advance()
			val := p.parseExpr()
			p.expectLineEnd()
			return &ast.AssignStmt{Target: target.Raw, Op: op.Raw, Value: val, Span: span.Merge(target.Span, val.GetSpan())}
		}
	}
	expr := p.parseExpr()
	p.expectLineEnd()
	return &ast.ExprStmt{Expr: expr, Span: expr.GetSpan()}
}

func isAssignOp(k token.Kind) bool {
	switch k {
	case token.Eq, token.PlusEq, token.MinusEq, token.StarEq, token.SlashEq, token.PercentEq:
		return true
	}
	return false
}

// --- Expressions (precedence climbing) ---

func (p *Parser) parseExpr() ast.Expr {
	return p.parsePipe()
}

func (p *Parser) parsePipe() ast.Expr {
	left := p.parseCoalesce()
	indents := 0
	for {
		if p.match(token.PipeOp) {
			right := p.parseCoalesce()
			left = &ast.BinaryExpr{Op: "|>", Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
			continue
		}
		// Allow multiline continuation: newline [indent] |> ...
		save := p.pos
		if p.cur().Kind == token.Newline {
			p.skipNewlines()
			if p.cur().Kind == token.Indent && p.peek(1).Kind == token.PipeOp {
				p.advance() // consume Indent
				indents++
				p.advance() // consume |>
				right := p.parseCoalesce()
				left = &ast.BinaryExpr{Op: "|>", Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
				continue
			}
			if p.cur().Kind == token.PipeOp {
				p.advance()
				right := p.parseCoalesce()
				left = &ast.BinaryExpr{Op: "|>", Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
				continue
			}
		}
		p.pos = save
		break
	}
	for i := 0; i < indents; i++ {
		if p.cur().Kind == token.Newline {
			p.skipNewlines()
		}
		p.expect(token.Dedent, "expected dedent after multiline pipeline")
	}
	return left
}

func (p *Parser) parseCoalesce() ast.Expr {
	left := p.parseOr()
	if p.match(token.QMark2) {
		right := p.parseCoalesce()
		return &ast.BinaryExpr{Op: "??", Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseOr() ast.Expr {
	left := p.parseAnd()
	for p.match(token.Pipe2) {
		right := p.parseAnd()
		left = &ast.BinaryExpr{Op: "||", Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseAnd() ast.Expr {
	left := p.parseCmp()
	for p.match(token.AmpAmp) {
		right := p.parseCmp()
		left = &ast.BinaryExpr{Op: "&&", Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseCmp() ast.Expr {
	left := p.parseRange()
	switch p.cur().Kind {
	case token.EqEq, token.BangEq, token.Lt, token.LtEq, token.Gt, token.GtEq:
		op := p.advance().Raw
		right := p.parseRange()
		return &ast.BinaryExpr{Op: op, Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseRange() ast.Expr {
	left := p.parseAdd()
	if p.cur().Kind == token.DotDot || p.cur().Kind == token.DotDotEq {
		op := p.advance().Raw
		right := p.parseAdd()
		return &ast.BinaryExpr{Op: op, Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseAdd() ast.Expr {
	left := p.parseMul()
	for p.cur().Kind == token.Plus || p.cur().Kind == token.Minus {
		op := p.advance().Raw
		right := p.parseMul()
		left = &ast.BinaryExpr{Op: op, Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseMul() ast.Expr {
	left := p.parseUnary()
	for p.cur().Kind == token.Star || p.cur().Kind == token.Slash || p.cur().Kind == token.Percent {
		op := p.advance().Raw
		right := p.parseUnary()
		left = &ast.BinaryExpr{Op: op, Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseUnary() ast.Expr {
	if p.cur().Kind == token.Minus || p.cur().Kind == token.Bang {
		op := p.advance()
		operand := p.parseUnary()
		return &ast.UnaryExpr{Op: op.Raw, Expr: operand, Span: span.Merge(op.Span, operand.GetSpan())}
	}
	return p.parsePostfix()
}

func (p *Parser) parsePostfix() ast.Expr {
	expr := p.parsePrimary()
	for {
		switch p.cur().Kind {
		case token.LParen:
			args := p.parseCallArgs()
			end := p.peek(-1).Span
			expr = &ast.CallExpr{Callee: expr, Args: args, Span: span.Merge(expr.GetSpan(), end)}
		case token.LBracket:
			p.advance()
			idx := p.parseExpr()
			end := p.expect(token.RBracket, "expected ']'").Span
			expr = &ast.IndexExpr{Obj: expr, Index: idx, Span: span.Merge(expr.GetSpan(), end)}
		case token.Dot:
			p.advance()
			field := p.expectIdentOrKeyword("expected field or method name after '.'")
			expr = &ast.FieldExpr{Obj: expr, Field: field, Span: span.Merge(expr.GetSpan(), p.peek(-1).Span)}
		case token.Question:
			end := p.advance().Span
			expr = &ast.TryExpr{Expr: expr, Span: span.Merge(expr.GetSpan(), end)}
		default:
			return expr
		}
	}
}

func (p *Parser) parseCallArgs() []ast.CallArg {
	p.expect(token.LParen, "expected '('")
	var args []ast.CallArg
	for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
		start := p.cur().Span
		if p.match(token.DotDot) {
			val := p.parseExpr()
			args = append(args, ast.CallArg{Spread: true, Value: val, Span: span.Merge(start, val.GetSpan())})
		} else if p.cur().Kind == token.Ident && p.peek(1).Kind == token.Colon {
			name := p.advance().Raw
			p.advance()
			val := p.parseExpr()
			args = append(args, ast.CallArg{Name: name, Value: val, Span: span.Merge(start, val.GetSpan())})
		} else {
			val := p.parseExpr()
			args = append(args, ast.CallArg{Value: val, Span: val.GetSpan()})
		}
		if !p.match(token.Comma) {
			break
		}
	}
	p.expect(token.RParen, "expected ')'")
	return args
}

func (p *Parser) parsePrimary() ast.Expr {
	tk := p.cur()
	switch tk.Kind {
	case token.Int:
		p.advance()
		v, err := strconv.ParseInt(tk.Literal, 0, 64)
		if err != nil {
			p.diags.Errorf(tk.Span, "E0107", "invalid integer literal %q: %v", tk.Raw, err)
		}
		return &ast.IntLit{Value: v, Raw: tk.Raw, Span: tk.Span}
	case token.Float:
		p.advance()
		v, err := strconv.ParseFloat(tk.Literal, 64)
		if err != nil {
			p.diags.Errorf(tk.Span, "E0107", "invalid float literal %q: %v", tk.Raw, err)
		}
		return &ast.FloatLit{Value: v, Raw: tk.Raw, Span: tk.Span}
	case token.True:
		p.advance()
		return &ast.BoolLit{Value: true, Span: tk.Span}
	case token.False:
		p.advance()
		return &ast.BoolLit{Value: false, Span: tk.Span}
	case token.Char:
		p.advance()
		var r rune
		for _, ch := range tk.Literal {
			r = ch
			break
		}
		return &ast.CharLit{Value: r, Raw: tk.Raw, Span: tk.Span}
	case token.String:
		p.advance()
		return &ast.StringLit{Value: tk.Literal, Raw: tk.Raw, Span: tk.Span}
	case token.StrStart:
		return p.parseInterpString()
	case token.Ident:
		if p.peek(1).Kind == token.FatArrow {
			param := ast.Param{Name: p.advance().Raw, Span: tk.Span}
			p.advance() // =>
			body := p.parseLambdaBody()
			return &ast.LambdaExpr{Params: []ast.Param{param}, Body: body, Span: span.Merge(tk.Span, body.GetSpan())}
		}
		p.advance()
		return &ast.IdentExpr{Name: tk.Raw, Span: tk.Span}
	case token.Return:
		start := p.advance().Span
		var val ast.Expr
		if !isExprTerminator(p.cur().Kind) {
			val = p.parseExpr()
		}
		end := start
		if val != nil {
			end = val.GetSpan()
		}
		return &ast.ReturnExpr{Value: val, Span: span.Merge(start, end)}
	case token.Break:
		start := p.advance().Span
		var val ast.Expr
		if !isExprTerminator(p.cur().Kind) {
			val = p.parseExpr()
		}
		end := start
		if val != nil {
			end = val.GetSpan()
		}
		return &ast.BreakExpr{Value: val, Span: span.Merge(start, end)}
	case token.Continue:
		return &ast.ContinueExpr{Span: p.advance().Span}
	case token.LParen:
		if p.looksLikeLambda() {
			start := tk.Span
			params := p.parseParams(false)
			p.expect(token.FatArrow, "expected '=>' in lambda expression")
			body := p.parseLambdaBody()
			return &ast.LambdaExpr{Params: params, Body: body, Span: span.Merge(start, body.GetSpan())}
		}
		start := p.advance().Span
		if p.match(token.RParen) {
			return &ast.UnitLit{Span: span.Merge(start, p.peek(-1).Span)}
		}
		first := p.parseExpr()
		if p.match(token.Comma) {
			elems := []ast.Expr{first}
			for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
				elems = append(elems, p.parseExpr())
				if !p.match(token.Comma) {
					break
				}
			}
			end := p.expect(token.RParen, "expected ')'").Span
			return &ast.TupleExpr{Elems: elems, Span: span.Merge(start, end)}
		}
		p.expect(token.RParen, "expected ')'")
		return first
	case token.LBracket:
		start := p.advance().Span
		var elems []ast.Expr
		for p.cur().Kind != token.RBracket && p.cur().Kind != token.EOF {
			elems = append(elems, p.parseExpr())
			if !p.match(token.Comma) {
				break
			}
		}
		end := p.expect(token.RBracket, "expected ']'").Span
		return &ast.ListExpr{Elems: elems, Span: span.Merge(start, end)}
	case token.LBrace:
		start := p.advance().Span
		var entries []ast.MapEntry
		for p.cur().Kind != token.RBrace && p.cur().Kind != token.EOF {
			k := p.parseExpr()
			p.expect(token.Colon, "expected ':' in map literal")
			v := p.parseExpr()
			entries = append(entries, ast.MapEntry{Key: k, Value: v})
			if !p.match(token.Comma) {
				break
			}
		}
		end := p.expect(token.RBrace, "expected '}'").Span
		return &ast.MapExpr{Entries: entries, Span: span.Merge(start, end)}
	case token.If:
		return p.parseIf()
	case token.Match:
		return p.parseMatch()
	case token.Handle:
		return p.parseHandle()
	case token.Scope:
		return p.parseScope()
	default:
		p.diags.ErrorWithLabel(tk.Span, "E0108", "expected expression", "found "+tk.Kind.String())
		p.advance()
		return &ast.UnitLit{Span: tk.Span}
	}
}

func (p *Parser) parseLambdaBody() ast.Expr {
	if p.match(token.Colon) {
		return p.parseBlockOrInline()
	}
	return p.parseExpr()
}

func (p *Parser) looksLikeLambda() bool {
	depth := 0
	for i := 0; p.pos+i < len(p.tokens); i++ {
		k := p.peek(i).Kind
		if k == token.EOF {
			return false
		}
		if k == token.LParen {
			depth++
		} else if k == token.RParen {
			depth--
			if depth == 0 {
				return p.peek(i+1).Kind == token.FatArrow
			}
		}
	}
	return false
}

func (p *Parser) parseInterpString() *ast.InterpStringExpr {
	start := p.cur().Span
	var parts []ast.InterpPart
	first := p.advance() // StrStart
	if first.Literal != "" {
		parts = append(parts, ast.InterpPart{Text: first.Literal})
	}
	for {
		expr := p.parseExpr()
		parts = append(parts, ast.InterpPart{IsExpr: true, Expr: expr})
		if p.cur().Kind == token.StrMid {
			mid := p.advance()
			if mid.Literal != "" {
				parts = append(parts, ast.InterpPart{Text: mid.Literal})
			}
			continue
		}
		if p.cur().Kind == token.StrEnd {
			end := p.advance()
			if end.Literal != "" {
				parts = append(parts, ast.InterpPart{Text: end.Literal})
			}
			return &ast.InterpStringExpr{Parts: parts, Span: span.Merge(start, end.Span)}
		}
		p.diags.Errorf(p.cur().Span, "E0109", "unterminated string interpolation")
		return &ast.InterpStringExpr{Parts: parts, Span: span.Merge(start, p.cur().Span)}
	}
}

func (p *Parser) parseIf() *ast.IfExpr {
	start := p.expect(token.If, "expected 'if'").Span
	cond := p.parseExpr()
	p.expect(token.Colon, "expected ':' after if condition")
	var thenExpr ast.Expr
	if p.cur().Kind == token.Newline {
		thenExpr = p.parseBlock()
	} else {
		thenExpr = p.parseExpr()
	}
	expr := &ast.IfExpr{Cond: cond, Then: thenExpr, Span: span.Merge(start, thenExpr.GetSpan())}

	savedPos := p.pos
	if p.cur().Kind == token.Newline {
		p.skipNewlines()
	}
	if p.match(token.Else) {
		if p.cur().Kind == token.If {
			expr.Else = p.parseIf()
		} else {
			p.expect(token.Colon, "expected ':' after 'else'")
			if p.cur().Kind == token.Newline {
				expr.Else = p.parseBlock()
			} else {
				expr.Else = p.parseExpr()
			}
		}
		expr.Span = span.Merge(start, expr.Else.GetSpan())
	} else {
		p.pos = savedPos
	}
	return expr
}

func (p *Parser) parseMatch() *ast.MatchExpr {
	start := p.expect(token.Match, "expected 'match'").Span
	scrut := p.parseExpr()
	p.expect(token.Colon, "expected ':' after match expression")
	p.skipNewlines()
	p.expect(token.Indent, "expected indented match arms")

	m := &ast.MatchExpr{Scrutinee: scrut, Span: start}
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		aStart := p.cur().Span
		pat := p.parsePattern()
		var guard ast.Expr
		if p.match(token.If) {
			guard = p.parseExpr()
		}
		p.expect(token.Colon, "expected ':' after match pattern")
		body := p.parseBlockOrInline()
		m.Arms = append(m.Arms, ast.MatchArm{
			Pat:   pat,
			Guard: guard,
			Body:  body,
			Span:  span.Merge(aStart, body.GetSpan()),
		})
	}
	end := p.expect(token.Dedent, "expected dedent after match arms").Span
	m.Span = span.Merge(start, end)
	return m
}

func (p *Parser) parseHandle() *ast.HandleExpr {
	start := p.expect(token.Handle, "expected 'handle'").Span
	target := p.parseExpr()
	p.expect(token.Colon, "expected ':' after handle expression")
	p.skipNewlines()
	p.expect(token.Indent, "expected indented handler arms")

	h := &ast.HandleExpr{Expr: target, Span: start}
	for p.cur().Kind != token.Dedent && p.cur().Kind != token.EOF {
		p.skipNewlines()
		if p.cur().Kind == token.Dedent || p.cur().Kind == token.EOF {
			break
		}
		aStart := p.cur().Span
		var arm ast.HandleArm
		if p.match(token.Return) {
			arm.IsReturn = true
			arm.Params = []ast.Pattern{p.parsePattern()}
		} else {
			first := p.expect(token.Ident, "expected effect name or 'return' in handler arm").Raw
			if p.match(token.Dot) {
				arm.Effect = first
				arm.Op = p.expectIdentOrKeyword("expected effect operation name after '.'")
			} else {
				arm.Op = first
			}
			if p.match(token.LParen) {
				for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
					arm.Params = append(arm.Params, p.parsePattern())
					if !p.match(token.Comma) {
						break
					}
				}
				p.expect(token.RParen, "expected ')' after handler operation parameters")
			}
		}
		p.expect(token.FatArrow, "expected '=>' in handler arm")
		if p.cur().Kind == token.Newline {
			arm.Body = p.parseBlock()
		} else {
			arm.Body = p.parseExpr()
			p.expectLineEnd()
		}
		arm.Span = span.Merge(aStart, arm.Body.GetSpan())
		h.Arms = append(h.Arms, arm)
	}
	end := p.expect(token.Dedent, "expected dedent after handle block").Span
	h.Span = span.Merge(start, end)
	return h
}

func (p *Parser) parseScope() *ast.ScopeExpr {
	start := p.expect(token.Scope, "expected 'scope'").Span
	name := p.expect(token.Ident, "expected scope handle name").Raw
	p.expect(token.Colon, "expected ':' after scope name")
	body := p.parseBlock()
	return &ast.ScopeExpr{Name: name, Body: body, Span: span.Merge(start, body.Span)}
}

// --- Patterns ---

func (p *Parser) parsePattern() ast.Pattern {
	left := p.parseSinglePattern()
	for p.match(token.Pipe) {
		right := p.parseSinglePattern()
		left = &ast.OrPat{Left: left, Right: right, Span: span.Merge(left.GetSpan(), right.GetSpan())}
	}
	return left
}

func (p *Parser) parseSinglePattern() ast.Pattern {
	pat := p.parseAtomPattern()
	if vp, ok := pat.(*ast.VarPat); ok && p.match(token.At) {
		inner := p.parseSinglePattern()
		return &ast.AsPat{Name: vp.Name, Pat: inner, Span: span.Merge(vp.Span, inner.GetSpan())}
	}
	return pat
}

func (p *Parser) parseAtomPattern() ast.Pattern {
	tk := p.cur()
	switch tk.Kind {
	case token.Int:
		p.advance()
		v, err := strconv.ParseInt(tk.Literal, 0, 64)
		if err != nil {
			p.diags.Errorf(tk.Span, "E0107", "invalid integer literal %q: %v", tk.Raw, err)
		}
		return &ast.LitPat{Value: &ast.IntLit{Value: v, Raw: tk.Raw, Span: tk.Span}, Span: tk.Span}
	case token.Minus:
		if p.peek(1).Kind == token.Int {
			p.advance()
			nt := p.advance()
			sp := span.Merge(tk.Span, nt.Span)
			var v int64
			if nt.Literal == "9223372036854775808" {
				v = -9223372036854775808
			} else {
				parsed, err := strconv.ParseInt(nt.Literal, 0, 64)
				if err != nil {
					p.diags.Errorf(sp, "E0107", "invalid integer pattern %q: %v", "-"+nt.Raw, err)
				}
				v = -parsed
			}
			return &ast.LitPat{Value: &ast.IntLit{Value: v, Raw: "-" + nt.Raw, Span: sp}, Span: sp}
		}
		if p.peek(1).Kind == token.Float {
			p.advance()
			nt := p.advance()
			v, err := strconv.ParseFloat(nt.Literal, 64)
			sp := span.Merge(tk.Span, nt.Span)
			if err != nil {
				p.diags.Errorf(sp, "E0107", "invalid float pattern %q: %v", "-"+nt.Raw, err)
			}
			return &ast.LitPat{Value: &ast.FloatLit{Value: -v, Raw: "-" + nt.Raw, Span: sp}, Span: sp}
		}
	case token.Float:
		p.advance()
		v, err := strconv.ParseFloat(tk.Literal, 64)
		if err != nil {
			p.diags.Errorf(tk.Span, "E0107", "invalid float literal %q: %v", tk.Raw, err)
		}
		return &ast.LitPat{Value: &ast.FloatLit{Value: v, Raw: tk.Raw, Span: tk.Span}, Span: tk.Span}
	case token.True:
		p.advance()
		return &ast.LitPat{Value: &ast.BoolLit{Value: true, Span: tk.Span}, Span: tk.Span}
	case token.False:
		p.advance()
		return &ast.LitPat{Value: &ast.BoolLit{Value: false, Span: tk.Span}, Span: tk.Span}
	case token.Char:
		p.advance()
		var r rune
		for _, ch := range tk.Literal {
			r = ch
			break
		}
		return &ast.LitPat{Value: &ast.CharLit{Value: r, Raw: tk.Raw, Span: tk.Span}, Span: tk.Span}
	case token.String:
		p.advance()
		return &ast.LitPat{Value: &ast.StringLit{Value: tk.Literal, Raw: tk.Raw, Span: tk.Span}, Span: tk.Span}
	case token.LParen:
		start := p.advance().Span
		if p.match(token.RParen) {
			sp := span.Merge(start, p.peek(-1).Span)
			return &ast.LitPat{Value: &ast.UnitLit{Span: sp}, Span: sp}
		}
		first := p.parsePattern()
		if p.match(token.Comma) {
			elems := []ast.Pattern{first}
			for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
				elems = append(elems, p.parsePattern())
				if !p.match(token.Comma) {
					break
				}
			}
			end := p.expect(token.RParen, "expected ')' in tuple pattern").Span
			return &ast.TuplePat{Elems: elems, Span: span.Merge(start, end)}
		}
		p.expect(token.RParen, "expected ')' in pattern")
		return first
	case token.LBracket:
		start := p.advance().Span
		lp := &ast.ListPat{Span: start}
		for p.cur().Kind != token.RBracket && p.cur().Kind != token.EOF {
			if p.match(token.DotDot) {
				lp.HasRest = true
				if p.cur().Kind == token.Ident {
					lp.Rest = p.advance().Raw
				} else {
					lp.Rest = "_"
				}
				break
			}
			lp.Elems = append(lp.Elems, p.parsePattern())
			if !p.match(token.Comma) {
				break
			}
		}
		end := p.expect(token.RBracket, "expected ']' in list pattern").Span
		lp.Span = span.Merge(start, end)
		return lp
	case token.Ident:
		p.advance()
		if tk.Raw == "_" {
			return &ast.WildPat{Span: tk.Span}
		}
		qual := ""
		name := tk.Raw
		if p.match(token.Dot) {
			qual = name
			name = p.expect(token.Ident, "expected variant name after '.' in pattern").Raw
		}
		if qual != "" || isUpperStart(name) || p.cur().Kind == token.LParen {
			cp := &ast.CtorPat{Qual: qual, Name: name, Span: span.Merge(tk.Span, p.peek(-1).Span)}
			if p.match(token.LParen) {
				for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
					fStart := p.cur().Span
					if p.cur().Kind == token.Ident && p.peek(1).Kind == token.Colon {
						fname := p.advance().Raw
						p.advance()
						fpat := p.parsePattern()
						cp.Fields = append(cp.Fields, ast.FieldPat{Name: fname, Pat: fpat, Span: span.Merge(fStart, fpat.GetSpan())})
					} else {
						fpat := p.parsePattern()
						cp.Fields = append(cp.Fields, ast.FieldPat{Pat: fpat, Span: fpat.GetSpan()})
					}
					if !p.match(token.Comma) {
						break
					}
				}
				end := p.expect(token.RParen, "expected ')' in constructor pattern").Span
				cp.Span = span.Merge(tk.Span, end)
			}
			return cp
		}
		return &ast.VarPat{Name: name, Span: tk.Span}
	}
	p.diags.ErrorWithLabel(tk.Span, "E0110", "expected pattern", "found "+tk.Kind.String())
	p.advance()
	return &ast.WildPat{Span: tk.Span}
}

// --- Type Expressions ---

func (p *Parser) parseType() ast.TypeExpr {
	ty := p.parseAtomType()
	for p.match(token.Question) {
		end := p.peek(-1).Span
		ty = &ast.OptType{Inner: ty, Span: span.Merge(ty.GetSpan(), end)}
	}
	return ty
}

func (p *Parser) parseAtomType() ast.TypeExpr {
	tk := p.cur()
	switch tk.Kind {
	case token.Fn:
		start := p.advance().Span
		p.expect(token.LParen, "expected '(' in function type")
		var params []ast.TypeExpr
		for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
			params = append(params, p.parseType())
			if !p.match(token.Comma) {
				break
			}
		}
		p.expect(token.RParen, "expected ')' in function type")
		p.expect(token.Arrow, "expected '->' in function type")
		ret := p.parseType()
		var effs *ast.EffectRow
		if p.cur().Kind == token.Bang {
			effs = p.parseEffectRow()
		}
		end := ret.GetSpan()
		if effs != nil {
			end = effs.Span
		}
		return &ast.FnType{Params: params, Ret: ret, Effects: effs, Span: span.Merge(start, end)}
	case token.LParen:
		start := p.advance().Span
		if p.match(token.RParen) {
			return &ast.NamedType{Name: "Unit", Span: span.Merge(start, p.peek(-1).Span)}
		}
		first := p.parseType()
		if p.match(token.Comma) {
			elems := []ast.TypeExpr{first}
			for p.cur().Kind != token.RParen && p.cur().Kind != token.EOF {
				elems = append(elems, p.parseType())
				if !p.match(token.Comma) {
					break
				}
			}
			end := p.expect(token.RParen, "expected ')' in tuple type").Span
			return &ast.TupleType{Elems: elems, Span: span.Merge(start, end)}
		}
		p.expect(token.RParen, "expected ')' in type")
		return first
	case token.Ident:
		p.advance()
		name := tk.Raw
		var args []ast.TypeExpr
		if p.match(token.LBracket) {
			for p.cur().Kind != token.RBracket && p.cur().Kind != token.EOF {
				args = append(args, p.parseType())
				if !p.match(token.Comma) {
					break
				}
			}
			end := p.expect(token.RBracket, "expected ']' in generic type arguments").Span
			return &ast.NamedType{Name: name, Args: args, Span: span.Merge(tk.Span, end)}
		}
		return &ast.NamedType{Name: name, Span: tk.Span}
	default:
		p.diags.ErrorWithLabel(tk.Span, "E0111", "expected type expression", "found "+tk.Kind.String())
		p.advance()
		return &ast.NamedType{Name: "Error", Span: tk.Span}
	}
}

func (p *Parser) expectIdentOrSelf(msg string) string {
	if p.cur().Kind == token.Ident {
		return p.advance().Raw
	}
	p.diags.ErrorWithLabel(p.cur().Span, "E0100", msg, "found "+p.cur().Kind.String())
	return "_"
}

func (p *Parser) expectIdentOrKeyword(msg string) string {
	if p.cur().Kind == token.Ident || isKeywordName(p.cur().Kind) {
		return p.advance().Raw
	}
	p.diags.ErrorWithLabel(p.cur().Span, "E0100", msg, "found "+p.cur().Kind.String())
	return "_"
}

func isKeywordName(k token.Kind) bool {
	return k >= token.Fn && k <= token.False
}

func isExprTerminator(k token.Kind) bool {
	switch k {
	case token.Newline, token.Dedent, token.EOF, token.RParen, token.RBracket, token.RBrace, token.Comma, token.Colon, token.Semi:
		return true
	}
	return false
}

func isUpperStart(s string) bool {
	for _, r := range s {
		return unicode.IsUpper(r)
	}
	return false
}
