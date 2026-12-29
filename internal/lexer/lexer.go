// Package lexer implements Vela's indentation-aware tokenizer with string
// interpolation, comment trivia preservation, and Paren/Block delimiter tracking.
package lexer

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"vela/internal/diag"
	"vela/internal/span"
	"vela/internal/token"
)

type delimKind int

const (
	delimParen delimKind = iota
	delimBlock
	delimInterp
)

type delimFrame struct {
	kind       delimKind
	ch         byte // '(', '[', '{' for delimParen
	baseIndent int  // indentation to return to for delimBlock
	braceDepth int  // nested '{' depth inside delimInterp
	indentLen  int  // len(indents) when delimBlock was pushed
}

// Lexer converts a Vela source file into a slice of tokens and comments.
type Lexer struct {
	file     *span.File
	src      string
	pos      int
	atBOL    bool
	tokens   []token.Token
	comments []token.Comment
	indents  []int
	delims   []delimFrame
	diags    *diag.Bag
	pending  bool // true when last token was ':' or '=>:' at EOL inside paren
	lastKind token.Kind
}

// Result holds the lexer output.
type Result struct {
	Tokens   []token.Token
	Comments []token.Comment
}

// Tokenize lexes file completely, appending any lexical diagnostics to diags.
func Tokenize(file *span.File, diags *diag.Bag) Result {
	l := &Lexer{
		file:    file,
		src:     file.Content,
		atBOL:   true,
		indents: []int{0},
		diags:   diags,
	}
	l.run()
	return Result{Tokens: l.tokens, Comments: l.comments}
}

func (l *Lexer) inParenOnly() bool {
	for i := len(l.delims) - 1; i >= 0; i-- {
		switch l.delims[i].kind {
		case delimBlock:
			return false
		case delimParen, delimInterp:
			return true
		}
	}
	return false
}

func (l *Lexer) emit(kind token.Kind, raw, lit string, start, end int) {
	l.tokens = append(l.tokens, token.Token{
		Kind:    kind,
		Raw:     raw,
		Literal: lit,
		Span:    span.Span{File: l.file, Start: start, End: end},
	})
	l.lastKind = kind
}

func (l *Lexer) run() {
	for l.pos < len(l.src) {
		if l.atBOL {
			if !l.handleIndent() {
				continue
			}
			l.atBOL = false
			if l.pos >= len(l.src) {
				break
			}
		}

		ch := l.src[l.pos]
		if ch == ' ' || ch == '\t' || ch == '\r' {
			l.pos++
			continue
		}
		if ch == '\n' {
			start := l.pos
			l.pos++
			if !l.inParenOnly() {
				if l.lastKind != token.Newline && l.lastKind != token.Indent && l.lastKind != token.Dedent && len(l.tokens) > 0 {
					l.emit(token.Newline, "\n", "\n", start, l.pos)
				}
			} else if l.pending {
				// ':' at EOL inside parens starts an indented block frame if next non-blank line is more indented.
				nextIndent, ok := l.peekNextLineIndent()
				if ok && nextIndent > l.indents[len(l.indents)-1] {
					l.delims = append(l.delims, delimFrame{
						kind:       delimBlock,
						baseIndent: l.indents[len(l.indents)-1],
						indentLen:  len(l.indents),
					})
					l.emit(token.Newline, "\n", "\n", start, l.pos)
				}
			}
			l.pending = false
			l.atBOL = true
			continue
		}

		// Line comment or doc comment
		if ch == '/' && l.peek(1) == '/' {
			l.scanComment()
			continue
		}

		l.pending = false

		// Raw string literal r"..."
		if ch == 'r' && l.peek(1) == '"' {
			l.scanRawString()
			continue
		}

		if ch == '"' {
			if l.peek(1) == '"' && l.peek(2) == '"' {
				l.scanTripleString()
			} else {
				l.scanString(false)
			}
			continue
		}

		if ch == '\'' {
			l.scanChar()
			continue
		}

		if isDigit(ch) {
			l.scanNumber()
			continue
		}

		if isIdentStartRune(l.src[l.pos:]) {
			l.scanIdent()
			continue
		}

		l.scanPunct()
	}

	// Ensure trailing newline before dedents/EOF if last token is meaningful.
	if len(l.tokens) > 0 && l.lastKind != token.Newline && l.lastKind != token.Dedent {
		l.emit(token.Newline, "", "", len(l.src), len(l.src))
	}

	// Close any remaining indentation levels.
	for len(l.indents) > 1 {
		l.indents = l.indents[:len(l.indents)-1]
		l.emit(token.Dedent, "", "", len(l.src), len(l.src))
	}

	// Report unclosed string interpolation / delimiters.
	for i := len(l.delims) - 1; i >= 0; i-- {
		d := l.delims[i]
		if d.kind == delimInterp {
			l.diags.Errorf(span.Span{File: l.file, Start: len(l.src), End: len(l.src)}, "E0001", "unclosed '{' in string interpolation")
		} else if d.kind == delimParen {
			l.diags.Errorf(span.Span{File: l.file, Start: len(l.src), End: len(l.src)}, "E0001", "unclosed '%c'", d.ch)
		}
	}

	l.emit(token.EOF, "", "", len(l.src), len(l.src))
}

func (l *Lexer) peekNextLineIndent() (int, bool) {
	i := l.pos
	for i < len(l.src) {
		col := 0
		for i < len(l.src) && l.src[i] == ' ' {
			col++
			i++
		}
		if i >= len(l.src) {
			return 0, false
		}
		if l.src[i] == '\r' || l.src[i] == '\n' {
			if l.src[i] == '\r' {
				i++
			}
			if i < len(l.src) && l.src[i] == '\n' {
				i++
			}
			continue
		}
		if l.src[i] == '/' && i+1 < len(l.src) && l.src[i+1] == '/' {
			for i < len(l.src) && l.src[i] != '\n' {
				i++
			}
			if i < len(l.src) {
				i++
			}
			continue
		}
		return col, true
	}
	return 0, false
}

// handleIndent processes leading spaces on a line. Returns false if the line was blank or comment-only.
func (l *Lexer) handleIndent() bool {
	start := l.pos
	col := 0
	for l.pos < len(l.src) {
		ch := l.src[l.pos]
		if ch == ' ' {
			col++
			l.pos++
		} else if ch == '\t' {
			l.diags.Errorf(span.Span{File: l.file, Start: l.pos, End: l.pos + 1}, "E0002", "tabs are not allowed for indentation; use spaces (4 spaces recommended)")
			col += 4
			l.pos++
		} else {
			break
		}
	}

	if l.pos >= len(l.src) {
		return true
	}
	ch := l.src[l.pos]
	if ch == '\r' {
		l.pos++
		if l.pos < len(l.src) && l.src[l.pos] == '\n' {
			l.pos++
		}
		return false
	}
	if ch == '\n' {
		l.pos++
		return false
	}
	if ch == '/' && l.peek(1) == '/' {
		l.scanComment()
		return false
	}

	if l.inParenOnly() {
		return true
	}

	top := l.indents[len(l.indents)-1]
	if col > top {
		l.indents = append(l.indents, col)
		l.emit(token.Indent, "", "", start, l.pos)
	} else if col < top {
		for len(l.indents) > 1 && col < l.indents[len(l.indents)-1] {
			l.indents = l.indents[:len(l.indents)-1]
			l.emit(token.Dedent, "", "", start, l.pos)
			// Close any nested delimBlock frame whose indent stack returned to its opening depth.
			if len(l.delims) > 0 && l.delims[len(l.delims)-1].kind == delimBlock &&
				len(l.indents) <= l.delims[len(l.delims)-1].indentLen {
				l.delims = l.delims[:len(l.delims)-1]
			}
		}
		if col != l.indents[len(l.indents)-1] {
			l.diags.Errorf(
				span.Span{File: l.file, Start: start, End: l.pos},
				"E0003",
				"inconsistent indentation (got %d spaces, expected %d)",
				col, l.indents[len(l.indents)-1],
			)
		}
	}
	return true
}

func (l *Lexer) scanComment() {
	start := l.pos
	isDoc := l.peek(2) == '/'
	for l.pos < len(l.src) && l.src[l.pos] != '\n' {
		l.pos++
	}
	end := l.pos
	raw := strings.TrimSuffix(l.src[start:end], "\r")
	l.comments = append(l.comments, token.Comment{
		Text: raw,
		Doc:  isDoc,
		Span: span.Span{File: l.file, Start: start, End: end},
	})
}

func (l *Lexer) scanRawString() {
	start := l.pos
	l.pos += 2 // skip r"
	contentStart := l.pos
	for l.pos < len(l.src) && l.src[l.pos] != '"' {
		if l.src[l.pos] == '\n' {
			l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0004", "unterminated raw string literal")
			l.emit(token.String, l.src[start:l.pos], l.src[contentStart:l.pos], start, l.pos)
			return
		}
		l.pos++
	}
	if l.pos >= len(l.src) {
		l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0004", "unterminated raw string literal")
		l.emit(token.String, l.src[start:l.pos], l.src[contentStart:l.pos], start, l.pos)
		return
	}
	lit := l.src[contentStart:l.pos]
	l.pos++ // skip closing "
	l.emit(token.String, l.src[start:l.pos], lit, start, l.pos)
}

func (l *Lexer) scanTripleString() {
	start := l.pos
	l.pos += 3 // skip """
	var sb strings.Builder
	for l.pos < len(l.src) {
		if l.src[l.pos] == '"' && l.peek(1) == '"' && l.peek(2) == '"' {
			l.pos += 3
			l.emit(token.String, l.src[start:l.pos], sb.String(), start, l.pos)
			return
		}
		if l.src[l.pos] == '\\' && l.pos+1 < len(l.src) {
			sb.WriteRune(l.readEscape())
			continue
		}
		sb.WriteByte(l.src[l.pos])
		l.pos++
	}
	l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0004", "unterminated multiline string literal")
	l.emit(token.String, l.src[start:l.pos], sb.String(), start, l.pos)
}

func (l *Lexer) scanString(resuming bool) {
	start := l.pos
	if !resuming {
		l.pos++ // skip opening "
	}
	var sb strings.Builder
	for l.pos < len(l.src) {
		ch := l.src[l.pos]
		if ch == '"' {
			l.pos++
			kind := token.String
			if resuming {
				kind = token.StrEnd
			}
			l.emit(kind, l.src[start:l.pos], sb.String(), start, l.pos)
			return
		}
		if ch == '\n' {
			l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0004", "unterminated string literal")
			kind := token.String
			if resuming {
				kind = token.StrEnd
			}
			l.emit(kind, l.src[start:l.pos], sb.String(), start, l.pos)
			return
		}
		if ch == '\\' {
			if l.pos+1 < len(l.src) {
				sb.WriteRune(l.readEscape())
				continue
			}
			l.pos++
			continue
		}
		if ch == '{' {
			l.pos++
			kind := token.StrStart
			if resuming {
				kind = token.StrMid
			}
			l.emit(kind, l.src[start:l.pos], sb.String(), start, l.pos)
			l.delims = append(l.delims, delimFrame{kind: delimInterp, ch: '{'})
			return
		}
		sb.WriteByte(ch)
		l.pos++
	}
	l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0004", "unterminated string literal")
	kind := token.String
	if resuming {
		kind = token.StrEnd
	}
	l.emit(kind, l.src[start:l.pos], sb.String(), start, l.pos)
}

func (l *Lexer) readEscape() rune {
	escStart := l.pos
	l.pos++ // skip '\'
	ch := l.src[l.pos]
	l.pos++
	switch ch {
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	case '\\':
		return '\\'
	case '"':
		return '"'
	case '\'':
		return '\''
	case '{':
		return '{'
	case '}':
		return '}'
	case '0':
		return 0
	case 'x':
		if l.pos+2 <= len(l.src) {
			if v, err := strconv.ParseUint(l.src[l.pos:l.pos+2], 16, 8); err == nil {
				l.pos += 2
				return rune(v)
			}
		}
		l.diags.Errorf(span.Span{File: l.file, Start: escStart, End: l.pos}, "E0005", "invalid \\x escape sequence")
		return 0
	case 'u':
		if l.pos < len(l.src) && l.src[l.pos] == '{' {
			l.pos++
			hs := l.pos
			for l.pos < len(l.src) && l.src[l.pos] != '}' && l.src[l.pos] != '\n' {
				l.pos++
			}
			hex := l.src[hs:l.pos]
			if l.pos < len(l.src) && l.src[l.pos] == '}' {
				l.pos++
				if v, err := strconv.ParseUint(hex, 16, 32); err == nil && utf8.ValidRune(rune(v)) {
					return rune(v)
				}
			}
		}
		l.diags.Errorf(span.Span{File: l.file, Start: escStart, End: l.pos}, "E0005", "invalid \\u{...} escape sequence")
		return 0
	default:
		l.diags.Errorf(span.Span{File: l.file, Start: escStart, End: l.pos}, "E0005", "unknown escape sequence '\\%c'", ch)
		return rune(ch)
	}
}

func (l *Lexer) scanChar() {
	start := l.pos
	l.pos++ // skip '
	if l.pos >= len(l.src) || l.src[l.pos] == '\n' {
		l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0006", "unterminated char literal")
		l.emit(token.Char, l.src[start:l.pos], "", start, l.pos)
		return
	}
	var r rune
	if l.src[l.pos] == '\\' && l.pos+1 < len(l.src) {
		r = l.readEscape()
	} else {
		var size int
		r, size = utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += size
	}
	if l.pos >= len(l.src) || l.src[l.pos] != '\'' {
		l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0006", "expected closing ''' in char literal")
		l.emit(token.Char, l.src[start:l.pos], string(r), start, l.pos)
		return
	}
	l.pos++ // skip '
	l.emit(token.Char, l.src[start:l.pos], string(r), start, l.pos)
}

func (l *Lexer) scanNumber() {
	start := l.pos
	isFloat := false

	if l.src[l.pos] == '0' && l.pos+1 < len(l.src) {
		next := l.src[l.pos+1]
		if next == 'x' || next == 'X' {
			l.pos += 2
			for l.pos < len(l.src) && (isHexDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
				l.pos++
			}
			raw := l.src[start:l.pos]
			clean := strings.ReplaceAll(raw, "_", "")
			if _, err := strconv.ParseInt(clean, 0, 64); err != nil {
				l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0007", "invalid hex integer literal %q", raw)
			}
			l.emit(token.Int, raw, clean, start, l.pos)
			return
		}
		if next == 'b' || next == 'B' {
			l.pos += 2
			for l.pos < len(l.src) && (l.src[l.pos] == '0' || l.src[l.pos] == '1' || l.src[l.pos] == '_') {
				l.pos++
			}
			raw := l.src[start:l.pos]
			clean := strings.ReplaceAll(raw, "_", "")
			if _, err := strconv.ParseInt(clean, 0, 64); err != nil {
				l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0007", "invalid binary integer literal %q", raw)
			}
			l.emit(token.Int, raw, clean, start, l.pos)
			return
		}
	}

	for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
		l.pos++
	}

	// Only treat '.' as decimal separator if followed by a digit (not '..' or method call like 1.abs()).
	if l.pos < len(l.src) && l.src[l.pos] == '.' && isDigit(l.peek(1)) {
		isFloat = true
		l.pos++
		for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
			l.pos++
		}
	}

	if l.pos < len(l.src) && (l.src[l.pos] == 'e' || l.src[l.pos] == 'E') {
		isFloat = true
		l.pos++
		if l.pos < len(l.src) && (l.src[l.pos] == '+' || l.src[l.pos] == '-') {
			l.pos++
		}
		expStart := l.pos
		for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
			l.pos++
		}
		if l.pos == expStart {
			l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0007", "invalid float exponent %q", l.src[start:l.pos])
		}
	}

	raw := l.src[start:l.pos]
	clean := strings.ReplaceAll(raw, "_", "")
	if isFloat {
		l.emit(token.Float, raw, clean, start, l.pos)
	} else {
		l.emit(token.Int, raw, clean, start, l.pos)
	}
}

func (l *Lexer) scanIdent() {
	start := l.pos
	for l.pos < len(l.src) {
		r, size := utf8.DecodeRuneInString(l.src[l.pos:])
		if !isIdentPartRune(r) {
			break
		}
		l.pos += size
	}
	raw := l.src[start:l.pos]
	kind := token.LookupIdent(raw)
	l.emit(kind, raw, raw, start, l.pos)
}

func (l *Lexer) scanPunct() {
	start := l.pos
	ch := l.src[l.pos]
	next := l.peek(1)
	l.pos++

	switch ch {
	case '(':
		l.delims = append(l.delims, delimFrame{kind: delimParen, ch: '('})
		l.emit(token.LParen, "(", "(", start, l.pos)
	case '[':
		l.delims = append(l.delims, delimFrame{kind: delimParen, ch: '['})
		l.emit(token.LBracket, "[", "[", start, l.pos)
	case '{':
		if len(l.delims) > 0 && l.delims[len(l.delims)-1].kind == delimInterp {
			l.delims[len(l.delims)-1].braceDepth++
		} else {
			l.delims = append(l.delims, delimFrame{kind: delimParen, ch: '{'})
		}
		l.emit(token.LBrace, "{", "{", start, l.pos)
	case ')', ']':
		l.closeAnyNestedBlocks()
		if len(l.delims) > 0 && l.delims[len(l.delims)-1].kind == delimParen {
			l.delims = l.delims[:len(l.delims)-1]
		}
		if ch == ')' {
			l.emit(token.RParen, ")", ")", start, l.pos)
		} else {
			l.emit(token.RBracket, "]", "]", start, l.pos)
		}
	case '}':
		if len(l.delims) > 0 && l.delims[len(l.delims)-1].kind == delimInterp {
			if l.delims[len(l.delims)-1].braceDepth > 0 {
				l.delims[len(l.delims)-1].braceDepth--
				l.emit(token.RBrace, "}", "}", start, l.pos)
			} else {
				l.delims = l.delims[:len(l.delims)-1]
				l.scanString(true)
			}
			return
		}
		l.closeAnyNestedBlocks()
		if len(l.delims) > 0 && l.delims[len(l.delims)-1].kind == delimParen {
			l.delims = l.delims[:len(l.delims)-1]
		}
		l.emit(token.RBrace, "}", "}", start, l.pos)
	case ':':
		if l.inParenOnly() && l.isEOLAfterSpacesOrComment() {
			l.pending = true
		}
		l.emit(token.Colon, ":", ":", start, l.pos)
	case ',':
		l.emit(token.Comma, ",", ",", start, l.pos)
	case '@':
		l.emit(token.At, "@", "@", start, l.pos)
	case ';':
		l.emit(token.Semi, ";", ";", start, l.pos)
	case '.':
		if next == '.' {
			l.pos++
			if l.peek(0) == '=' {
				l.pos++
				l.emit(token.DotDotEq, "..=", "..=", start, l.pos)
			} else {
				l.emit(token.DotDot, "..", "..", start, l.pos)
			}
		} else {
			l.emit(token.Dot, ".", ".", start, l.pos)
		}
	case '-':
		if next == '>' {
			l.pos++
			l.emit(token.Arrow, "->", "->", start, l.pos)
		} else if next == '=' {
			l.pos++
			l.emit(token.MinusEq, "-=", "-=", start, l.pos)
		} else {
			l.emit(token.Minus, "-", "-", start, l.pos)
		}
	case '=':
		if next == '=' {
			l.pos++
			l.emit(token.EqEq, "==", "==", start, l.pos)
		} else if next == '>' {
			l.pos++
			l.emit(token.FatArrow, "=>", "=>", start, l.pos)
		} else {
			l.emit(token.Eq, "=", "=", start, l.pos)
		}
	case '|':
		if next == '>' {
			l.pos++
			l.emit(token.PipeOp, "|>", "|>", start, l.pos)
		} else if next == '|' {
			l.pos++
			l.emit(token.Pipe2, "||", "||", start, l.pos)
		} else {
			l.emit(token.Pipe, "|", "|", start, l.pos)
		}
	case '&':
		if next == '&' {
			l.pos++
			l.emit(token.AmpAmp, "&&", "&&", start, l.pos)
		} else {
			l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0008", "unexpected '&'; did you mean '&&'?")
			l.emit(token.Illegal, "&", "&", start, l.pos)
		}
	case '?':
		if next == '?' {
			l.pos++
			l.emit(token.QMark2, "??", "??", start, l.pos)
		} else {
			l.emit(token.Question, "?", "?", start, l.pos)
		}
	case '!':
		if next == '=' {
			l.pos++
			l.emit(token.BangEq, "!=", "!=", start, l.pos)
		} else {
			l.emit(token.Bang, "!", "!", start, l.pos)
		}
	case '<':
		if next == '=' {
			l.pos++
			l.emit(token.LtEq, "<=", "<=", start, l.pos)
		} else {
			l.emit(token.Lt, "<", "<", start, l.pos)
		}
	case '>':
		if next == '=' {
			l.pos++
			l.emit(token.GtEq, ">=", ">=", start, l.pos)
		} else {
			l.emit(token.Gt, ">", ">", start, l.pos)
		}
	case '+':
		if next == '=' {
			l.pos++
			l.emit(token.PlusEq, "+=", "+=", start, l.pos)
		} else {
			l.emit(token.Plus, "+", "+", start, l.pos)
		}
	case '*':
		if next == '=' {
			l.pos++
			l.emit(token.StarEq, "*=", "*=", start, l.pos)
		} else {
			l.emit(token.Star, "*", "*", start, l.pos)
		}
	case '/':
		if next == '=' {
			l.pos++
			l.emit(token.SlashEq, "/=", "/=", start, l.pos)
		} else {
			l.emit(token.Slash, "/", "/", start, l.pos)
		}
	case '%':
		if next == '=' {
			l.pos++
			l.emit(token.PercentEq, "%=", "%=", start, l.pos)
		} else {
			l.emit(token.Percent, "%", "%", start, l.pos)
		}
	default:
		r, size := utf8.DecodeRuneInString(l.src[start:])
		l.pos = start + size
		l.diags.Errorf(span.Span{File: l.file, Start: start, End: l.pos}, "E0009", "unexpected character %q", r)
		l.emit(token.Illegal, l.src[start:l.pos], string(r), start, l.pos)
	}
}

func (l *Lexer) closeAnyNestedBlocks() {
	for len(l.delims) > 0 && l.delims[len(l.delims)-1].kind == delimBlock {
		d := l.delims[len(l.delims)-1]
		l.delims = l.delims[:len(l.delims)-1]
		for len(l.indents) > d.indentLen {
			l.indents = l.indents[:len(l.indents)-1]
			l.emit(token.Dedent, "", "", l.pos, l.pos)
		}
	}
}

func (l *Lexer) isEOLAfterSpacesOrComment() bool {
	i := l.pos
	for i < len(l.src) && (l.src[i] == ' ' || l.src[i] == '\r') {
		i++
	}
	if i >= len(l.src) || l.src[i] == '\n' {
		return true
	}
	return l.src[i] == '/' && i+1 < len(l.src) && l.src[i+1] == '/'
}

func (l *Lexer) peek(offset int) byte {
	idx := l.pos + offset
	if idx < 0 || idx >= len(l.src) {
		return 0
	}
	return l.src[idx]
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isHexDigit(b byte) bool {
	return isDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isIdentStartRune(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || unicode.IsLetter(r)
}

func isIdentPartRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
