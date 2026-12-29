// Package token defines Vela token kinds, keywords, and trivia items.
package token

import (
	"fmt"

	"vela/internal/span"
)

// Kind identifies a lexical token class.
type Kind int

const (
	EOF Kind = iota
	Illegal

	// Layout tokens
	Newline
	Indent
	Dedent

	// Literals & identifiers
	Ident
	Int
	Float
	Char
	String   // plain string literal "..." or raw r"..."
	StrStart // opening part of interpolated string "hello {
	StrMid   // middle part } world {
	StrEnd   // closing part }!"

	// Keywords
	Fn
	Pub
	Let
	Mut
	Type
	Distinct
	Trait
	Impl
	For
	Effect
	Handle
	Match
	If
	Else
	In
	While
	Break
	Continue
	Return
	Import
	As
	Scope
	Requires
	Ensures
	Test
	True
	False

	// Punctuation & delimiters
	LParen   // (
	RParen   // )
	LBracket // [
	RBracket // ]
	LBrace   // {
	RBrace   // }
	Colon    // :
	Comma    // ,
	Dot      // .
	DotDot   // ..
	DotDotEq // ..=
	Arrow    // ->
	FatArrow // =>
	PipeOp   // |>
	Pipe     // |
	Question // ?
	QMark2   // ??
	At       // @
	Semi     // ;

	// Assignment & operators
	Eq      // =
	EqEq    // ==
	BangEq  // !=
	Lt      // <
	LtEq    // <=
	Gt      // >
	GtEq    // >=
	Plus    // +
	Minus   // -
	Star    // *
	Slash   // /
	Percent // %
	PlusEq    // +=
	MinusEq   // -=
	StarEq    // *=
	SlashEq   // /=
	PercentEq // %=
	Bang      // !
	AmpAmp  // &&
	Pipe2   // ||
)

var kindNames = map[Kind]string{
	EOF:      "EOF",
	Illegal:  "illegal token",
	Newline:  "newline",
	Indent:   "indent",
	Dedent:   "dedent",
	Ident:    "identifier",
	Int:      "int",
	Float:    "float",
	Char:     "char",
	String:   "string",
	StrStart: "string start",
	StrMid:   "string middle",
	StrEnd:   "string end",
	Fn:       "fn",
	Pub:      "pub",
	Let:      "let",
	Mut:      "mut",
	Type:     "type",
	Distinct: "distinct",
	Trait:    "trait",
	Impl:     "impl",
	For:      "for",
	Effect:   "effect",
	Handle:   "handle",
	Match:    "match",
	If:       "if",
	Else:     "else",
	In:       "in",
	While:    "while",
	Break:    "break",
	Continue: "continue",
	Return:   "return",
	Import:   "import",
	As:       "as",
	Scope:    "scope",
	Requires: "requires",
	Ensures:  "ensures",
	Test:     "test",
	True:     "true",
	False:    "false",
	LParen:   "(",
	RParen:   ")",
	LBracket: "[",
	RBracket: "]",
	LBrace:   "{",
	RBrace:   "}",
	Colon:    ":",
	Comma:    ",",
	Dot:      ".",
	DotDot:   "..",
	DotDotEq: "..=",
	Arrow:    "->",
	FatArrow: "=>",
	PipeOp:   "|>",
	Pipe:     "|",
	Question: "?",
	QMark2:   "??",
	At:       "@",
	Semi:     ";",
	Eq:       "=",
	EqEq:     "==",
	BangEq:   "!=",
	Lt:       "<",
	LtEq:     "<=",
	Gt:       ">",
	GtEq:     ">=",
	Plus:     "+",
	Minus:    "-",
	Star:     "*",
	Slash:    "/",
	Percent:  "%",
	PlusEq:    "+=",
	MinusEq:   "-=",
	StarEq:    "*=",
	SlashEq:   "/=",
	PercentEq: "%=",
	Bang:      "!",
	AmpAmp:   "&&",
	Pipe2:    "||",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return fmt.Sprintf("token(%d)", int(k))
}

var keywords = map[string]Kind{
	"fn":       Fn,
	"pub":      Pub,
	"let":      Let,
	"mut":      Mut,
	"type":     Type,
	"distinct": Distinct,
	"trait":    Trait,
	"impl":     Impl,
	"for":      For,
	"effect":   Effect,
	"handle":   Handle,
	"match":    Match,
	"if":       If,
	"else":     Else,
	"in":       In,
	"while":    While,
	"break":    Break,
	"continue": Continue,
	"return":   Return,
	"import":   Import,
	"as":       As,
	"scope":    Scope,
	"requires": Requires,
	"ensures":  Ensures,
	"test":     Test,
	"true":     True,
	"false":    False,
}

// LookupIdent returns the keyword Kind for ident, or Ident otherwise.
func LookupIdent(ident string) Kind {
	if k, ok := keywords[ident]; ok {
		return k
	}
	return Ident
}

// Comment represents a line or doc comment preserved for formatting and docgen.
type Comment struct {
	Text string // raw text including // or ///
	Doc  bool   // true if ///
	Span span.Span
}

// Token is a single lexical unit produced by the lexer.
type Token struct {
	Kind    Kind
	Literal string // decoded value for strings/chars; raw text otherwise
	Raw     string // exact source text
	Span    span.Span
}
