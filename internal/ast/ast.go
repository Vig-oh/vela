// Package ast defines Vela's syntax tree nodes for declarations, statements,
// expressions, patterns, and type expressions.
package ast

import (
	"vela/internal/span"
	"vela/internal/token"
)

// File is a parsed Vela source file.
type File struct {
	Path     string
	Imports  []*ImportDecl
	Decls    []Decl
	Comments []token.Comment
	Span     span.Span
}

// Node is implemented by every AST node.
type Node interface {
	GetSpan() span.Span
}

// Decl is a top-level declaration.
type Decl interface {
	Node
	declNode()
}

// Stmt is a statement inside a block.
type Stmt interface {
	Node
	stmtNode()
}

// Expr is an expression.
type Expr interface {
	Node
	exprNode()
}

// Pattern is a destructuring/matching pattern.
type Pattern interface {
	Node
	patNode()
}

// TypeExpr is a syntactic type annotation.
type TypeExpr interface {
	Node
	typeNode()
}

// Attr represents an @name(args) annotation attached to a declaration.
type Attr struct {
	Name string
	Args []Expr
	Span span.Span
}

func (a *Attr) GetSpan() span.Span { return a.Span }

// ImportDecl represents `import path [.{a, b} | as alias]`.
type ImportDecl struct {
	Path  string   // e.g. "std/list", "./math"
	Alias string   // optional "as m"
	Items []string // optional ".{map, filter}"
	Span  span.Span
}

func (d *ImportDecl) GetSpan() span.Span { return d.Span }

// Param is a function or lambda parameter.
type Param struct {
	Name string
	Type TypeExpr // optional for lambdas / inferred fns
	Span span.Span
}

// EffectRef is a named effect in an effect row, e.g. Store[UserId, Int] or Log.
type EffectRef struct {
	Name string
	Args []TypeExpr
	Span span.Span
}

// EffectRow represents `! {Eff1, Eff2 | r}` or `! Eff`.
type EffectRow struct {
	Effects []EffectRef
	Rest    string // optional row tail variable (e.g. "e")
	Span    span.Span
}

// Contract is a `requires` or `ensures` clause.
type Contract struct {
	IsEnsures bool
	Expr      Expr
	Span      span.Span
}

// FnDecl represents a top-level or impl/trait function declaration or signature.
type FnDecl struct {
	Doc        string
	Attrs      []*Attr
	Pub        bool
	Name       string
	TypeParams []string
	Params     []Param
	ReturnType TypeExpr // nil if omitted
	Effects    *EffectRow
	Contracts  []Contract
	Body       Expr // nil for trait/effect/@extern signatures
	Span       span.Span
}

func (d *FnDecl) GetSpan() span.Span { return d.Span }
func (d *FnDecl) declNode()          {}

// FieldDef is a named field inside a record type or variant payload.
type FieldDef struct {
	Doc     string
	Name    string
	Type    TypeExpr
	Default Expr // optional
	Span    span.Span
}

// VariantDef is a constructor inside a sum type.
type VariantDef struct {
	Doc    string
	Name   string
	Fields []FieldDef // Name may be "" for positional tuple variants like Some(T)
	Span   span.Span
}

// TypeKind distinguishes sum, record, alias, and distinct declarations.
type TypeKind int

const (
	TypeSum TypeKind = iota
	TypeRecord
	TypeAlias
	TypeDistinct
)

// TypeDecl represents a `type` declaration.
type TypeDecl struct {
	Doc        string
	Attrs      []*Attr
	Pub        bool
	Name       string
	TypeParams []string
	Kind       TypeKind
	Target     TypeExpr     // for TypeAlias / TypeDistinct
	Fields     []FieldDef   // for TypeRecord
	Variants   []VariantDef // for TypeSum
	Span       span.Span
}

func (d *TypeDecl) GetSpan() span.Span { return d.Span }
func (d *TypeDecl) declNode()          {}

// TraitDecl represents a `trait` declaration.
type TraitDecl struct {
	Doc         string
	Attrs       []*Attr
	Pub         bool
	Name        string
	TypeParams  []string
	SuperTraits []TypeExpr
	Methods     []*FnDecl
	Span        span.Span
}

func (d *TraitDecl) GetSpan() span.Span { return d.Span }
func (d *TraitDecl) declNode()          {}

// ImplDecl represents `impl Trait for Type:` or inherent `impl Type:`.
type ImplDecl struct {
	Doc        string
	Attrs      []*Attr
	TypeParams []string
	Trait      TypeExpr // nil for inherent impl
	Target     TypeExpr
	Methods    []*FnDecl
	Span       span.Span
}

func (d *ImplDecl) GetSpan() span.Span { return d.Span }
func (d *ImplDecl) declNode()          {}

// EffectDecl represents an algebraic `effect` declaration.
type EffectDecl struct {
	Doc        string
	Attrs      []*Attr
	Pub        bool
	Name       string
	TypeParams []string
	Ops        []*FnDecl
	Span       span.Span
}

func (d *EffectDecl) GetSpan() span.Span { return d.Span }
func (d *EffectDecl) declNode()          {}

// LetDecl represents a top-level constant binding.
type LetDecl struct {
	Doc   string
	Attrs []*Attr
	Pub   bool
	Name  string
	Type  TypeExpr
	Value Expr
	Span  span.Span
}

func (d *LetDecl) GetSpan() span.Span { return d.Span }
func (d *LetDecl) declNode()          {}

// TestDecl represents an inline `test "name": block`.
type TestDecl struct {
	Doc  string
	Name string
	Body *BlockExpr
	Span span.Span
}

func (d *TestDecl) GetSpan() span.Span { return d.Span }
func (d *TestDecl) declNode()          {}

// --- Statements ---

type LetStmt struct {
	Mut   bool
	Pat   Pattern
	Type  TypeExpr
	Value Expr
	Span  span.Span
}

func (s *LetStmt) GetSpan() span.Span { return s.Span }
func (s *LetStmt) stmtNode()          {}

type AssignStmt struct {
	Target string
	Op     string // "=", "+=", "-=", "*=", "/="
	Value  Expr
	Span   span.Span
}

func (s *AssignStmt) GetSpan() span.Span { return s.Span }
func (s *AssignStmt) stmtNode()          {}

type ForStmt struct {
	Pat  Pattern
	Iter Expr
	Body *BlockExpr
	Span span.Span
}

func (s *ForStmt) GetSpan() span.Span { return s.Span }
func (s *ForStmt) stmtNode()          {}

type WhileStmt struct {
	Cond Expr
	Body *BlockExpr
	Span span.Span
}

func (s *WhileStmt) GetSpan() span.Span { return s.Span }
func (s *WhileStmt) stmtNode()          {}

type ExprStmt struct {
	Expr Expr
	Span span.Span
}

func (s *ExprStmt) GetSpan() span.Span { return s.Span }
func (s *ExprStmt) stmtNode()          {}

// --- Expressions ---

type BlockExpr struct {
	Stmts []Stmt
	Span  span.Span
}

func (e *BlockExpr) GetSpan() span.Span { return e.Span }
func (e *BlockExpr) exprNode()          {}

type IntLit struct {
	Value int64
	Raw   string
	Span  span.Span
}

func (e *IntLit) GetSpan() span.Span { return e.Span }
func (e *IntLit) exprNode()          {}

type FloatLit struct {
	Value float64
	Raw   string
	Span  span.Span
}

func (e *FloatLit) GetSpan() span.Span { return e.Span }
func (e *FloatLit) exprNode()          {}

type BoolLit struct {
	Value bool
	Span  span.Span
}

func (e *BoolLit) GetSpan() span.Span { return e.Span }
func (e *BoolLit) exprNode()          {}

type CharLit struct {
	Value rune
	Raw   string
	Span  span.Span
}

func (e *CharLit) GetSpan() span.Span { return e.Span }
func (e *CharLit) exprNode()          {}

type StringLit struct {
	Value string
	Raw   string
	Span  span.Span
}

func (e *StringLit) GetSpan() span.Span { return e.Span }
func (e *StringLit) exprNode()          {}

// InterpPart is either a literal text segment or an embedded expression.
type InterpPart struct {
	IsExpr bool
	Text   string
	Expr   Expr
}

type InterpStringExpr struct {
	Parts []InterpPart
	Span  span.Span
}

func (e *InterpStringExpr) GetSpan() span.Span { return e.Span }
func (e *InterpStringExpr) exprNode()          {}

type UnitLit struct {
	Span span.Span
}

func (e *UnitLit) GetSpan() span.Span { return e.Span }
func (e *UnitLit) exprNode()          {}

type IdentExpr struct {
	Name string
	Span span.Span
}

func (e *IdentExpr) GetSpan() span.Span { return e.Span }
func (e *IdentExpr) exprNode()          {}

type ListExpr struct {
	Elems []Expr
	Span  span.Span
}

func (e *ListExpr) GetSpan() span.Span { return e.Span }
func (e *ListExpr) exprNode()          {}

type MapEntry struct {
	Key   Expr
	Value Expr
}

type MapExpr struct {
	Entries []MapEntry
	Span    span.Span
}

func (e *MapExpr) GetSpan() span.Span { return e.Span }
func (e *MapExpr) exprNode()          {}

type TupleExpr struct {
	Elems []Expr
	Span  span.Span
}

func (e *TupleExpr) GetSpan() span.Span { return e.Span }
func (e *TupleExpr) exprNode()          {}

type UnaryExpr struct {
	Op   string // "-", "!"
	Expr Expr
	Span span.Span
}

func (e *UnaryExpr) GetSpan() span.Span { return e.Span }
func (e *UnaryExpr) exprNode()          {}

type BinaryExpr struct {
	Op    string
	Left  Expr
	Right Expr
	Span  span.Span
}

func (e *BinaryExpr) GetSpan() span.Span { return e.Span }
func (e *BinaryExpr) exprNode()          {}

type CallArg struct {
	Name   string // optional named field/arg: name: expr
	Spread bool   // true for ..base in record updates
	Value  Expr
	Span   span.Span
}

type CallExpr struct {
	Callee Expr
	Args   []CallArg
	Span   span.Span
}

func (e *CallExpr) GetSpan() span.Span { return e.Span }
func (e *CallExpr) exprNode()          {}

type FieldExpr struct {
	Obj   Expr
	Field string
	Span  span.Span
}

func (e *FieldExpr) GetSpan() span.Span { return e.Span }
func (e *FieldExpr) exprNode()          {}

type IndexExpr struct {
	Obj   Expr
	Index Expr
	Span  span.Span
}

func (e *IndexExpr) GetSpan() span.Span { return e.Span }
func (e *IndexExpr) exprNode()          {}

// TryExpr is postfix `?` propagation on Option/Result.
type TryExpr struct {
	Expr Expr
	Span span.Span
}

func (e *TryExpr) GetSpan() span.Span { return e.Span }
func (e *TryExpr) exprNode()          {}

// ReturnExpr, BreakExpr, ContinueExpr are expressions so they work cleanly in `?? return ...` and `if`.
type ReturnExpr struct {
	Value Expr // optional
	Span  span.Span
}

func (e *ReturnExpr) GetSpan() span.Span { return e.Span }
func (e *ReturnExpr) exprNode()          {}

type BreakExpr struct {
	Value Expr // optional
	Span  span.Span
}

func (e *BreakExpr) GetSpan() span.Span { return e.Span }
func (e *BreakExpr) exprNode()          {}

type ContinueExpr struct {
	Span span.Span
}

func (e *ContinueExpr) GetSpan() span.Span { return e.Span }
func (e *ContinueExpr) exprNode()          {}

type LambdaExpr struct {
	Params []Param
	Body   Expr
	Span   span.Span
}

func (e *LambdaExpr) GetSpan() span.Span { return e.Span }
func (e *LambdaExpr) exprNode()          {}

type IfExpr struct {
	Cond Expr
	Then Expr
	Else Expr // optional (nil means Unit)
	Span span.Span
}

func (e *IfExpr) GetSpan() span.Span { return e.Span }
func (e *IfExpr) exprNode()          {}

type MatchArm struct {
	Pat   Pattern
	Guard Expr // optional
	Body  Expr
	Span  span.Span
}

type MatchExpr struct {
	Scrutinee Expr
	Arms      []MatchArm
	Span      span.Span
}

func (e *MatchExpr) GetSpan() span.Span { return e.Span }
func (e *MatchExpr) exprNode()          {}

type HandleArm struct {
	IsReturn bool
	Effect   string    // e.g. "Store"
	Op       string    // e.g. "get"
	Params   []Pattern // for operation arms; single ident pattern for IsReturn
	Body     Expr
	Span     span.Span
}

type HandleExpr struct {
	Expr Expr
	Arms []HandleArm
	Span span.Span
}

func (e *HandleExpr) GetSpan() span.Span { return e.Span }
func (e *HandleExpr) exprNode()          {}

type ScopeExpr struct {
	Name string
	Body *BlockExpr
	Span span.Span
}

func (e *ScopeExpr) GetSpan() span.Span { return e.Span }
func (e *ScopeExpr) exprNode()          {}

// --- Patterns ---

type WildPat struct{ Span span.Span }

func (p *WildPat) GetSpan() span.Span { return p.Span }
func (p *WildPat) patNode()           {}

type VarPat struct {
	Name string
	Span span.Span
}

func (p *VarPat) GetSpan() span.Span { return p.Span }
func (p *VarPat) patNode()           {}

type LitPat struct {
	Value Expr // IntLit, FloatLit, BoolLit, CharLit, StringLit, UnitLit
	Span  span.Span
}

func (p *LitPat) GetSpan() span.Span { return p.Span }
func (p *LitPat) patNode()           {}

type TuplePat struct {
	Elems []Pattern
	Span  span.Span
}

func (p *TuplePat) GetSpan() span.Span { return p.Span }
func (p *TuplePat) patNode()           {}

type ListPat struct {
	Elems []Pattern
	Rest  string // optional ..tail binding name ("_" for ignored)
	HasRest bool
	Span  span.Span
}

func (p *ListPat) GetSpan() span.Span { return p.Span }
func (p *ListPat) patNode()           {}

type FieldPat struct {
	Name string // optional named field match
	Pat  Pattern
	Span span.Span
}

type CtorPat struct {
	Qual   string // optional prefix, e.g. "AppError"
	Name   string // e.g. "NotFound" or "Some"
	Fields []FieldPat
	Span   span.Span
}

func (p *CtorPat) GetSpan() span.Span { return p.Span }
func (p *CtorPat) patNode()           {}

type OrPat struct {
	Left  Pattern
	Right Pattern
	Span  span.Span
}

func (p *OrPat) GetSpan() span.Span { return p.Span }
func (p *OrPat) patNode()           {}

type AsPat struct {
	Name string
	Pat  Pattern
	Span span.Span
}

func (p *AsPat) GetSpan() span.Span { return p.Span }
func (p *AsPat) patNode()           {}

// --- Type Expressions ---

type NamedType struct {
	Name string
	Args []TypeExpr
	Span span.Span
}

func (t *NamedType) GetSpan() span.Span { return t.Span }
func (t *NamedType) typeNode()          {}

type TupleType struct {
	Elems []TypeExpr
	Span  span.Span
}

func (t *TupleType) GetSpan() span.Span { return t.Span }
func (t *TupleType) typeNode()          {}

type FnType struct {
	Params  []TypeExpr
	Ret     TypeExpr
	Effects *EffectRow
	Span    span.Span
}

func (t *FnType) GetSpan() span.Span { return t.Span }
func (t *FnType) typeNode()          {}

type OptType struct {
	Inner TypeExpr
	Span  span.Span
}

func (t *OptType) GetSpan() span.Span { return t.Span }
func (t *OptType) typeNode()          {}
