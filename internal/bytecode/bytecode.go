// Package bytecode defines Vela's stack-based bytecode ISA, AST-to-bytecode
// compiler (desugaring pipelines, interpolation, ?, ??, contracts, match, and
// deep algebraic effect handlers), and human-readable disassembler.
package bytecode

import (
	"fmt"
	"strings"

	"vela/internal/ast"
	"vela/internal/resolve"
	"vela/internal/span"
	"vela/internal/typecheck"
)

// Op is a single bytecode opcode.
type Op byte

const (
	OpConst Op = iota // operand: const pool idx
	OpNil             // push Unit
	OpTrue
	OpFalse
	OpPop
	OpDup

	// Locals & upvalues & globals
	OpGetLocal  // operand: local slot
	OpSetLocal  // operand: local slot
	OpGetUpval  // operand: upvalue slot
	OpSetUpval  // operand: upvalue slot
	OpGetGlobal // operand: global name const idx
	OpSetGlobal // operand: global name const idx

	// Compound values
	OpBuildList  // operand: count
	OpBuildMap   // operand: pair count
	OpBuildTuple // operand: count
	OpBuildCtor  // operandA: ctor tag const idx, operandB: field count
	OpSpreadCtor // operandA: ctor tag const idx, operandB: field count (top items are base then name,val pairs)
	OpGetField   // operand: field name const idx
	OpGetIndex

	// Arithmetic & comparisons
	OpAdd
	OpSub
	OpMul
	OpDiv
	OpMod
	OpNeg
	OpNot
	OpEq
	OpNeq
	OpLt
	OpLe
	OpGt
	OpGe
	OpRange    // exclusive ..
	OpRangeInc // inclusive ..=
	OpConcat   // string concat (used by interpolation)

	// Control flow
	OpJump        // operand: target ip
	OpJumpIfFalse // operand: target ip (pops cond)
	OpJumpIfTrue  // operand: target ip (peeks/pops? pops cond)
	OpCall        // operand: arg count
	OpCallMethod  // operandA: method name const idx, operandB: arg count
	OpClosure     // operand: fn index (followed by upvalue descriptors)
	OpReturn
	OpReturnFn // return from enclosing non-handle-body function (unwinding handlers)

	// Pattern matching helpers
	OpMatchTag   // operand: tag const idx (peeks top; pushes bool)
	OpMatchEq    // compares top with next (pops top; leaves scrutinee? pushes bool)
	OpMatchLen   // operand: min len (for list pat)
	OpMatchLenEq // operand: exact len
	OpExtract    // operand: field index or name idx (peeks ctor/tuple/list; pushes field)
	OpListTail   // operand: start idx (peeks list; pushes slice[start:])
	OpAssert     // pops bool; panics with const idx msg if false

	// Algebraic effects
	OpPerform    // operandA: "Eff.op" const idx, operandB: arg count
	OpPushHandle // operandA: num ops, operandB: hasReturn (0 or 1); stack holds [thunk, opName, armClosure..., (retClosure)]
	OpPopHandle

	// Structured concurrency
	OpEnterScope // pushes a new TaskScope onto VM scope stack and onto value stack
	OpExitScope  // waits for all tasks in top TaskScope and pops it
)

var opNames = map[Op]string{
	OpConst:       "CONST",
	OpNil:         "UNIT",
	OpTrue:        "TRUE",
	OpFalse:       "FALSE",
	OpPop:         "POP",
	OpDup:         "DUP",
	OpGetLocal:    "GET_LOCAL",
	OpSetLocal:    "SET_LOCAL",
	OpGetUpval:    "GET_UPVAL",
	OpSetUpval:    "SET_UPVAL",
	OpGetGlobal:   "GET_GLOBAL",
	OpSetGlobal:   "SET_GLOBAL",
	OpBuildList:   "BUILD_LIST",
	OpBuildMap:    "BUILD_MAP",
	OpBuildTuple:  "BUILD_TUPLE",
	OpBuildCtor:   "BUILD_CTOR",
	OpSpreadCtor:  "SPREAD_CTOR",
	OpGetField:    "GET_FIELD",
	OpGetIndex:    "GET_INDEX",
	OpAdd:         "ADD",
	OpSub:         "SUB",
	OpMul:         "MUL",
	OpDiv:         "DIV",
	OpMod:         "MOD",
	OpNeg:         "NEG",
	OpNot:         "NOT",
	OpEq:          "EQ",
	OpNeq:         "NEQ",
	OpLt:          "LT",
	OpLe:          "LE",
	OpGt:          "GT",
	OpGe:          "GE",
	OpRange:       "RANGE",
	OpRangeInc:    "RANGE_INC",
	OpConcat:      "CONCAT",
	OpJump:        "JUMP",
	OpJumpIfFalse: "JUMP_IF_FALSE",
	OpJumpIfTrue:  "JUMP_IF_TRUE",
	OpCall:        "CALL",
	OpCallMethod:  "CALL_METHOD",
	OpClosure:     "CLOSURE",
	OpReturn:      "RETURN",
	OpReturnFn:    "RETURN_FN",
	OpMatchTag:    "MATCH_TAG",
	OpMatchEq:     "MATCH_EQ",
	OpMatchLen:    "MATCH_LEN",
	OpMatchLenEq:  "MATCH_LEN_EQ",
	OpExtract:     "EXTRACT",
	OpListTail:    "LIST_TAIL",
	OpAssert:      "ASSERT",
	OpPerform:     "PERFORM",
	OpPushHandle:  "PUSH_HANDLE",
	OpPopHandle:   "POP_HANDLE",
	OpEnterScope:  "ENTER_SCOPE",
	OpExitScope:   "EXIT_SCOPE",
}

func (o Op) String() string {
	if s, ok := opNames[o]; ok {
		return s
	}
	return fmt.Sprintf("OP_%d", int(o))
}

// Instr is a decoded fixed-width instruction for simplicity, speed, and crisp debugging.
type Instr struct {
	Op   Op
	A    int
	B    int
	Line int
}

// UpvalueDesc tells OpClosure how to capture a variable from the enclosing frame.
type UpvalueDesc struct {
	IsLocal bool
	Index   int
}

// ConstKind tags constant pool entries.
type ConstKind int

const (
	ConstInt ConstKind = iota
	ConstFloat
	ConstString
	ConstChar
)

// Const is a compile-time constant literal.
type Const struct {
	Kind  ConstKind
	Int   int64
	Float float64
	Str   string
	Char  rune
}

// CtorMeta stores field order for records and variants (used by named construction and spread).
type CtorMeta struct {
	Tag        string
	TypeName   string
	Fields     []string
	IsDistinct bool
}

// Function is a compiled bytecode function or closure template.
type Function struct {
	Name              string
	Arity             int
	NumLocals         int
	Code              []Instr
	Upvalues          []UpvalueDesc
	FileName          string
	IsHandleBody      bool
	HasCapturedLocals bool
}

// TestEntry describes a compiled inline test block.
type TestEntry struct {
	Name  string
	File  string
	FnIdx int
}

// Program is the complete compiled bytecode unit ready for the VM.
type Program struct {
	Consts       []Const
	ConstIdx     map[string]int
	Fns          []*Function
	FnByName     map[string]int
	Ctors        map[string]CtorMeta // "Type.Variant", "Variant", "Record"
	Effects      map[string]bool
	Globals      []string
	InitFns      []int // global let initializers
	Tests        []TestEntry
	MainFn       int // -1 if no main
	ListMapFn    int // -1 if unset
	ListFilterFn int // -1 if unset
	ListFoldFn   int // -1 if unset
	Release      bool
}

// Compiler compiles a resolved & type-checked Vela program into bytecode.
type Compiler struct {
	prog         *Program
	checked      *typecheck.CheckResult
	curFn        *Function
	scopes       []*fnScope
	constMap     map[Const]int
	curFile      *span.File
	release      bool
	modAliases   map[string]string
	handleDepth  int
	curContracts []ast.Contract
	curFnName    string
	orSlotMap    map[string]int
}

type local struct {
	name     string
	depth    int
	slot     int
	captured bool
}

type upval struct {
	isLocal bool
	index   int
	name    string
}

type loopCtx struct {
	breakJumps []int
	contTarget int
}

type fnScope struct {
	fn       *Function
	parent   *fnScope
	locals   []local
	upvalues []upval
	depth    int
	loops    []loopCtx
}

// Compile lowers a resolved and type-checked Program to bytecode.
func Compile(prog *resolve.Program, checked *typecheck.CheckResult, release bool) *Program {
	bc := &Program{
		ConstIdx:     map[string]int{},
		FnByName:     map[string]int{},
		Ctors:        map[string]CtorMeta{},
		Effects:      map[string]bool{},
		MainFn:       -1,
		ListMapFn:    -1,
		ListFilterFn: -1,
		ListFoldFn:   -1,
		Release:      release,
	}
	c := &Compiler{
		prog:     bc,
		checked:  checked,
		constMap: map[Const]int{},
		release:  release,
	}

	// Register constructors and effects metadata.
	if checked != nil {
		for _, td := range checked.Types {
			switch td.Kind {
			case ast.TypeRecord:
				fields := make([]string, len(td.Fields))
				for i, f := range td.Fields {
					fields[i] = f.Name
				}
				bc.Ctors[td.Name] = CtorMeta{Tag: td.Name, TypeName: td.Name, Fields: fields}
			case ast.TypeDistinct:
				bc.Ctors[td.Name] = CtorMeta{Tag: td.Name, TypeName: td.Name, Fields: []string{"value"}, IsDistinct: true}
			case ast.TypeSum:
				for _, v := range td.Variants {
					fields := make([]string, len(v.Fields))
					for i, f := range v.Fields {
						fields[i] = f.Name
					}
					meta := CtorMeta{Tag: td.Name + "." + v.Name, TypeName: td.Name, Fields: fields}
					bc.Ctors[td.Name+"."+v.Name] = meta
					bc.Ctors[v.Name] = meta
				}
			}
		}
		for name := range checked.Effects {
			bc.Effects[name] = true
		}
	}

	// First allocate function slots for all top-level functions and impl methods so mutual calls work.
	type fnItem struct {
		mod  *resolve.Module
		decl *ast.FnDecl
		name string
		idx  int
	}
	var fnItems []fnItem
	for _, mod := range prog.Modules {
		for _, decl := range mod.AST.Decls {
			switch d := decl.(type) {
			case *ast.FnDecl:
				if d.Body == nil {
					continue
				}
				idx := c.allocFn(d.Name, len(d.Params), mod.File.Name)
				bc.FnByName[d.Name] = idx
				bc.FnByName[mod.ID+"."+d.Name] = idx
				bc.FnByName[mod.Name+"."+d.Name] = idx
				if d.Name == "main" && mod.ID == prog.Entry.ID {
					bc.MainFn = idx
				}
				fnItems = append(fnItems, fnItem{mod: mod, decl: d, name: d.Name, idx: idx})
			case *ast.ImplDecl:
				target := ""
				if nt, ok := d.Target.(*ast.NamedType); ok {
					target = nt.Name
				}
				for _, m := range d.Methods {
					if m.Body == nil {
						continue
					}
					qname := target + "." + m.Name
					idx := c.allocFn(qname, len(m.Params), mod.File.Name)
					bc.FnByName[qname] = idx
					fnItems = append(fnItems, fnItem{mod: mod, decl: m, name: qname, idx: idx})
				}
			}
		}
	}

	// Compile top-level globals.
	for _, mod := range prog.Modules {
		c.curFile = mod.File
		c.modAliases = mod.Imports
		for _, decl := range mod.AST.Decls {
			ld, ok := decl.(*ast.LetDecl)
			if !ok {
				continue
			}
			initIdx := c.allocFn("$init_"+ld.Name, 0, mod.File.Name)
			c.pushFn(bc.Fns[initIdx])
			c.compileExpr(ld.Value)
			nameIdx := c.addStr(ld.Name)
			c.emit(OpSetGlobal, nameIdx, 0, ld.Span)
			c.emit(OpNil, 0, 0, ld.Span)
			c.emit(OpReturn, 0, 0, ld.Span)
			c.popFn()
			bc.Globals = append(bc.Globals, ld.Name)
			bc.InitFns = append(bc.InitFns, initIdx)
		}
	}

	// Compile all function bodies.
	for _, item := range fnItems {
		c.curFile = item.mod.File
		c.modAliases = item.mod.Imports
		fn := bc.Fns[item.idx]
		c.pushFn(fn)
		for _, p := range item.decl.Params {
			c.addLocal(p.Name)
		}
		// Precondition contracts (`requires`)
		if !c.release {
			for _, con := range item.decl.Contracts {
				if !con.IsEnsures {
					c.compileExpr(con.Expr)
					msg := c.addStr(fmt.Sprintf("requires contract failed in '%s': %s", item.name, con.Expr.GetSpan().Text()))
					c.emit(OpAssert, msg, 0, con.Span)
				}
			}
		}
		c.curContracts = item.decl.Contracts
		c.curFnName = item.name
		c.compileExpr(item.decl.Body)
		// Postcondition contracts (`ensures`)
		c.emitEnsuresChecks(item.decl.Span)
		c.curContracts = nil
		c.curFnName = ""
		c.emit(OpReturn, 0, 0, item.decl.Span)
		c.popFn()
	}

	// Compile inline tests (skipped in release builds).
	if !c.release {
		for _, mod := range prog.Modules {
			c.curFile = mod.File
			c.modAliases = mod.Imports
			for _, decl := range mod.AST.Decls {
				td, ok := decl.(*ast.TestDecl)
				if !ok {
					continue
				}
				idx := c.allocFn("test:"+td.Name, 0, mod.File.Name)
				c.pushFn(bc.Fns[idx])
				c.compileBlock(td.Body)
				c.emit(OpNil, 0, 0, td.Span)
				c.emit(OpReturn, 0, 0, td.Span)
				c.popFn()
				bc.Tests = append(bc.Tests, TestEntry{Name: td.Name, File: mod.File.Name, FnIdx: idx})
			}
		}
	}

	c.buildListHelpers()
	return bc
}

func (c *Compiler) emitEnsuresChecks(sp span.Span) {
	if c.release || len(c.curContracts) == 0 {
		return
	}
	contracts := c.curContracts
	fnName := c.curFnName
	// Temporarily clear so evaluating a contract lambda/expr doesn't recurse.
	c.curContracts = nil
	for _, con := range contracts {
		if con.IsEnsures {
			c.emit(OpDup, 0, 0, con.Span)
			if lam, isLam := con.Expr.(*ast.LambdaExpr); isLam && len(lam.Params) == 1 {
				c.compileExpr(con.Expr)
				c.emit(OpCall, 1, 0, con.Span)
			} else {
				c.emit(OpPop, 0, 0, con.Span)
				c.compileExpr(con.Expr)
			}
			msg := c.addStr(fmt.Sprintf("ensures contract failed in '%s'", fnName))
			c.emit(OpAssert, msg, 0, con.Span)
		}
	}
	c.curContracts = contracts
}

func (c *Compiler) buildListHelpers() {
	cZero := c.addConst(Const{Kind: ConstInt, Int: 0})
	cOne := c.addConst(Const{Kind: ConstInt, Int: 1})
	cLen := c.addStr("len")
	cPush := c.addStr("push")
	sp := span.Span{}

	// $vela_list_map(xs=0, fn=1) -> out=2, i=3, n=4
	mapIdx := c.allocFn("$vela_list_map", 2, "<builtin>")
	c.pushFn(c.prog.Fns[mapIdx])
	c.curFn.NumLocals = 5
	c.emit(OpBuildList, 0, 0, sp)
	c.emit(OpSetLocal, 2, 0, sp)
	c.emit(OpConst, cZero, 0, sp)
	c.emit(OpSetLocal, 3, 0, sp)
	c.emit(OpGetLocal, 0, 0, sp)
	c.emit(OpCallMethod, cLen, 0, sp)
	c.emit(OpSetLocal, 4, 0, sp)
	mapLoop := len(c.curFn.Code)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpGetLocal, 4, 0, sp)
	c.emit(OpLt, 0, 0, sp)
	mapExit := c.emit(OpJumpIfFalse, 0, 0, sp)
	c.emit(OpGetLocal, 2, 0, sp)
	c.emit(OpGetLocal, 0, 0, sp)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpGetIndex, 0, 0, sp)
	c.emit(OpGetLocal, 1, 0, sp)
	c.emit(OpCall, 1, 0, sp)
	c.emit(OpCallMethod, cPush, 1, sp)
	c.emit(OpSetLocal, 2, 0, sp)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpConst, cOne, 0, sp)
	c.emit(OpAdd, 0, 0, sp)
	c.emit(OpSetLocal, 3, 0, sp)
	c.emit(OpJump, mapLoop, 0, sp)
	c.patchJump(mapExit)
	c.emit(OpGetLocal, 2, 0, sp)
	c.emit(OpReturn, 0, 0, sp)
	c.popFn()
	c.prog.ListMapFn = mapIdx

	// $vela_list_filter(xs=0, fn=1) -> out=2, i=3, n=4, elem=5
	fltIdx := c.allocFn("$vela_list_filter", 2, "<builtin>")
	c.pushFn(c.prog.Fns[fltIdx])
	c.curFn.NumLocals = 6
	c.emit(OpBuildList, 0, 0, sp)
	c.emit(OpSetLocal, 2, 0, sp)
	c.emit(OpConst, cZero, 0, sp)
	c.emit(OpSetLocal, 3, 0, sp)
	c.emit(OpGetLocal, 0, 0, sp)
	c.emit(OpCallMethod, cLen, 0, sp)
	c.emit(OpSetLocal, 4, 0, sp)
	fltLoop := len(c.curFn.Code)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpGetLocal, 4, 0, sp)
	c.emit(OpLt, 0, 0, sp)
	fltExit := c.emit(OpJumpIfFalse, 0, 0, sp)
	c.emit(OpGetLocal, 0, 0, sp)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpGetIndex, 0, 0, sp)
	c.emit(OpSetLocal, 5, 0, sp)
	c.emit(OpGetLocal, 5, 0, sp)
	c.emit(OpGetLocal, 1, 0, sp)
	c.emit(OpCall, 1, 0, sp)
	fltSkip := c.emit(OpJumpIfFalse, 0, 0, sp)
	c.emit(OpGetLocal, 2, 0, sp)
	c.emit(OpGetLocal, 5, 0, sp)
	c.emit(OpCallMethod, cPush, 1, sp)
	c.emit(OpSetLocal, 2, 0, sp)
	c.patchJump(fltSkip)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpConst, cOne, 0, sp)
	c.emit(OpAdd, 0, 0, sp)
	c.emit(OpSetLocal, 3, 0, sp)
	c.emit(OpJump, fltLoop, 0, sp)
	c.patchJump(fltExit)
	c.emit(OpGetLocal, 2, 0, sp)
	c.emit(OpReturn, 0, 0, sp)
	c.popFn()
	c.prog.ListFilterFn = fltIdx

	// $vela_list_fold(xs=0, acc=1, fn=2) -> i=3, n=4
	fldIdx := c.allocFn("$vela_list_fold", 3, "<builtin>")
	c.pushFn(c.prog.Fns[fldIdx])
	c.curFn.NumLocals = 5
	c.emit(OpConst, cZero, 0, sp)
	c.emit(OpSetLocal, 3, 0, sp)
	c.emit(OpGetLocal, 0, 0, sp)
	c.emit(OpCallMethod, cLen, 0, sp)
	c.emit(OpSetLocal, 4, 0, sp)
	fldLoop := len(c.curFn.Code)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpGetLocal, 4, 0, sp)
	c.emit(OpLt, 0, 0, sp)
	fldExit := c.emit(OpJumpIfFalse, 0, 0, sp)
	c.emit(OpGetLocal, 1, 0, sp)
	c.emit(OpGetLocal, 0, 0, sp)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpGetIndex, 0, 0, sp)
	c.emit(OpGetLocal, 2, 0, sp)
	c.emit(OpCall, 2, 0, sp)
	c.emit(OpSetLocal, 1, 0, sp)
	c.emit(OpGetLocal, 3, 0, sp)
	c.emit(OpConst, cOne, 0, sp)
	c.emit(OpAdd, 0, 0, sp)
	c.emit(OpSetLocal, 3, 0, sp)
	c.emit(OpJump, fldLoop, 0, sp)
	c.patchJump(fldExit)
	c.emit(OpGetLocal, 1, 0, sp)
	c.emit(OpReturn, 0, 0, sp)
	c.popFn()
	c.prog.ListFoldFn = fldIdx
}

func (c *Compiler) allocFn(name string, arity int, fileName string) int {
	fn := &Function{Name: name, Arity: arity, FileName: fileName}
	c.prog.Fns = append(c.prog.Fns, fn)
	return len(c.prog.Fns) - 1
}

func (c *Compiler) pushFn(fn *Function) {
	var parent *fnScope
	if len(c.scopes) > 0 {
		parent = c.scopes[len(c.scopes)-1]
	}
	c.scopes = append(c.scopes, &fnScope{fn: fn, parent: parent})
	c.curFn = fn
}

func (c *Compiler) popFn() {
	s := c.scopes[len(c.scopes)-1]
	s.fn.Upvalues = make([]UpvalueDesc, len(s.upvalues))
	for i, u := range s.upvalues {
		s.fn.Upvalues[i] = UpvalueDesc{IsLocal: u.isLocal, Index: u.index}
	}
	c.scopes = c.scopes[:len(c.scopes)-1]
	if len(c.scopes) > 0 {
		c.curFn = c.scopes[len(c.scopes)-1].fn
	} else {
		c.curFn = nil
	}
}

func (c *Compiler) curScope() *fnScope { return c.scopes[len(c.scopes)-1] }

func (c *Compiler) emit(op Op, a, b int, sp span.Span) int {
	line := 0
	if !sp.Zero() {
		line = sp.StartPos().Line
	}
	c.curFn.Code = append(c.curFn.Code, Instr{Op: op, A: a, B: b, Line: line})
	return len(c.curFn.Code) - 1
}

func (c *Compiler) patchJump(idx int) {
	c.curFn.Code[idx].A = len(c.curFn.Code)
}

func (c *Compiler) addConst(cv Const) int {
	if idx, ok := c.constMap[cv]; ok {
		return idx
	}
	idx := len(c.prog.Consts)
	c.prog.Consts = append(c.prog.Consts, cv)
	c.constMap[cv] = idx
	return idx
}

func (c *Compiler) addStr(s string) int {
	return c.addConst(Const{Kind: ConstString, Str: s})
}

func (c *Compiler) addLocal(name string) int {
	s := c.curScope()
	slot := s.fn.NumLocals
	s.fn.NumLocals++
	s.locals = append(s.locals, local{name: name, depth: s.depth, slot: slot})
	return slot
}

func (c *Compiler) resolveLocal(s *fnScope, name string) (int, bool) {
	for i := len(s.locals) - 1; i >= 0; i-- {
		if s.locals[i].name == name {
			return s.locals[i].slot, true
		}
	}
	return -1, false
}

func (c *Compiler) resolveUpvalue(s *fnScope, name string) (int, bool) {
	if s.parent == nil {
		return -1, false
	}
	if slot, ok := c.resolveLocal(s.parent, name); ok {
		s.parent.fn.HasCapturedLocals = true
		return c.addUpval(s, true, slot, name), true
	}
	if uIdx, ok := c.resolveUpvalue(s.parent, name); ok {
		return c.addUpval(s, false, uIdx, name), true
	}
	return -1, false
}

func (c *Compiler) addUpval(s *fnScope, isLocal bool, index int, name string) int {
	for i, u := range s.upvalues {
		if u.isLocal == isLocal && u.index == index {
			return i
		}
	}
	s.upvalues = append(s.upvalues, upval{isLocal: isLocal, index: index, name: name})
	return len(s.upvalues) - 1
}

func (c *Compiler) emitLoadVar(name string, sp span.Span) {
	s := c.curScope()
	if slot, ok := c.resolveLocal(s, name); ok {
		c.emit(OpGetLocal, slot, 0, sp)
		return
	}
	if uIdx, ok := c.resolveUpvalue(s, name); ok {
		c.emit(OpGetUpval, uIdx, 0, sp)
		return
	}
	// Check unit constructor (None, Less, Point, etc.)
	if meta, ok := c.prog.Ctors[name]; ok && len(meta.Fields) == 0 {
		c.emit(OpBuildCtor, c.addStr(meta.Tag), 0, sp)
		return
	}
	c.emit(OpGetGlobal, c.addStr(name), 0, sp)
}

func (c *Compiler) emitStoreVar(name string, sp span.Span) {
	s := c.curScope()
	if slot, ok := c.resolveLocal(s, name); ok {
		c.emit(OpSetLocal, slot, 0, sp)
		return
	}
	if uIdx, ok := c.resolveUpvalue(s, name); ok {
		c.emit(OpSetUpval, uIdx, 0, sp)
		return
	}
	c.emit(OpSetGlobal, c.addStr(name), 0, sp)
}

func (c *Compiler) enterBlockScope() { c.curScope().depth++ }
func (c *Compiler) exitBlockScope() {
	s := c.curScope()
	for len(s.locals) > 0 && s.locals[len(s.locals)-1].depth == s.depth {
		s.locals = s.locals[:len(s.locals)-1]
	}
	s.depth--
}

func (c *Compiler) compileBlock(b *ast.BlockExpr) {
	c.enterBlockScope()
	defer c.exitBlockScope()
	if len(b.Stmts) == 0 {
		c.emit(OpNil, 0, 0, b.Span)
		return
	}
	for i, st := range b.Stmts {
		isLast := i == len(b.Stmts)-1
		switch stmt := st.(type) {
		case *ast.LetStmt:
			c.compileExpr(stmt.Value)
			c.compileBindPattern(stmt.Pat, stmt.Span)
			if isLast {
				c.emit(OpNil, 0, 0, stmt.Span)
			}
		case *ast.AssignStmt:
			if stmt.Op == "=" {
				c.compileExpr(stmt.Value)
			} else {
				c.emitLoadVar(stmt.Target, stmt.Span)
				c.compileExpr(stmt.Value)
				switch stmt.Op {
				case "+=":
					c.emit(OpAdd, 0, 0, stmt.Span)
				case "-=":
					c.emit(OpSub, 0, 0, stmt.Span)
				case "*=":
					c.emit(OpMul, 0, 0, stmt.Span)
				case "/=":
					c.emit(OpDiv, 0, 0, stmt.Span)
				case "%=":
					c.emit(OpMod, 0, 0, stmt.Span)
				}
			}
			c.emitStoreVar(stmt.Target, stmt.Span)
			if isLast {
				c.emit(OpNil, 0, 0, stmt.Span)
			}
		case *ast.ForStmt:
			c.compileFor(stmt)
			if isLast {
				c.emit(OpNil, 0, 0, stmt.Span)
			}
		case *ast.WhileStmt:
			c.compileWhile(stmt)
			if isLast {
				c.emit(OpNil, 0, 0, stmt.Span)
			}
		case *ast.ExprStmt:
			c.compileExpr(stmt.Expr)
			if !isLast {
				c.emit(OpPop, 0, 0, stmt.Span)
			}
		}
	}
}

func (c *Compiler) compileFor(stmt *ast.ForStmt) {
	c.enterBlockScope()
	defer c.exitBlockScope()
	// Fast path: compile `for i in a..b:` and `for i in a..=b:` without allocating a List.
	if bin, ok := stmt.Iter.(*ast.BinaryExpr); ok && (bin.Op == ".." || bin.Op == "..=") {
		c.compileExpr(bin.Left)
		idxSlot := c.addLocal("$ridx")
		c.emit(OpSetLocal, idxSlot, 0, stmt.Span)
		c.compileExpr(bin.Right)
		endSlot := c.addLocal("$rend")
		c.emit(OpSetLocal, endSlot, 0, stmt.Span)

		loopStart := len(c.curFn.Code)
		c.curScope().loops = append(c.curScope().loops, loopCtx{contTarget: -1})

		c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
		c.emit(OpGetLocal, endSlot, 0, stmt.Span)
		if bin.Op == "..=" {
			c.emit(OpLe, 0, 0, stmt.Span)
		} else {
			c.emit(OpLt, 0, 0, stmt.Span)
		}
		exitJump := c.emit(OpJumpIfFalse, 0, 0, stmt.Span)

		c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
		c.compileBindPattern(stmt.Pat, stmt.Span)
		c.compileBlock(stmt.Body)
		c.emit(OpPop, 0, 0, stmt.Span)

		contPos := len(c.curFn.Code)
		incExitJump := -1
		if bin.Op == "..=" {
			c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
			c.emit(OpGetLocal, endSlot, 0, stmt.Span)
			c.emit(OpEq, 0, 0, stmt.Span)
			incExitJump = c.emit(OpJumpIfTrue, 0, 0, stmt.Span)
		}
		c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
		c.emit(OpConst, c.addConst(Const{Kind: ConstInt, Int: 1}), 0, stmt.Span)
		c.emit(OpAdd, 0, 0, stmt.Span)
		c.emit(OpSetLocal, idxSlot, 0, stmt.Span)
		c.emit(OpJump, loopStart, 0, stmt.Span)

		c.patchJump(exitJump)
		if incExitJump >= 0 {
			c.patchJump(incExitJump)
		}
		ctx := c.curScope().loops[len(c.curScope().loops)-1]
		c.curScope().loops = c.curScope().loops[:len(c.curScope().loops)-1]
		for _, bj := range ctx.breakJumps {
			c.curFn.Code[bj].A = len(c.curFn.Code)
		}
		for i := loopStart; i < len(c.curFn.Code); i++ {
			if c.curFn.Code[i].Op == OpJump && c.curFn.Code[i].A == -999 {
				c.curFn.Code[i].A = contPos
			}
		}
		return
	}

	c.compileExpr(stmt.Iter)
	iterSlot := c.addLocal("$iter")
	c.emit(OpSetLocal, iterSlot, 0, stmt.Span)
	c.emit(OpGetLocal, iterSlot, 0, stmt.Span)
	c.emit(OpCallMethod, c.addStr("len"), 0, stmt.Span)
	lenSlot := c.addLocal("$len")
	c.emit(OpSetLocal, lenSlot, 0, stmt.Span)
	idxSlot := c.addLocal("$idx")
	c.emit(OpConst, c.addConst(Const{Kind: ConstInt, Int: 0}), 0, stmt.Span)
	c.emit(OpSetLocal, idxSlot, 0, stmt.Span)

	loopStart := len(c.curFn.Code)
	c.curScope().loops = append(c.curScope().loops, loopCtx{contTarget: -1})

	// idx < len
	c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
	c.emit(OpGetLocal, lenSlot, 0, stmt.Span)
	c.emit(OpLt, 0, 0, stmt.Span)
	exitJump := c.emit(OpJumpIfFalse, 0, 0, stmt.Span)

	// elem = iter[idx]
	c.emit(OpGetLocal, iterSlot, 0, stmt.Span)
	c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
	c.emit(OpGetIndex, 0, 0, stmt.Span)
	c.compileBindPattern(stmt.Pat, stmt.Span)

	c.compileBlock(stmt.Body)
	c.emit(OpPop, 0, 0, stmt.Span)

	contPos := len(c.curFn.Code)
	// idx += 1
	c.emit(OpGetLocal, idxSlot, 0, stmt.Span)
	c.emit(OpConst, c.addConst(Const{Kind: ConstInt, Int: 1}), 0, stmt.Span)
	c.emit(OpAdd, 0, 0, stmt.Span)
	c.emit(OpSetLocal, idxSlot, 0, stmt.Span)
	c.emit(OpJump, loopStart, 0, stmt.Span)

	c.patchJump(exitJump)
	ctx := c.curScope().loops[len(c.curScope().loops)-1]
	c.curScope().loops = c.curScope().loops[:len(c.curScope().loops)-1]
	for _, bj := range ctx.breakJumps {
		c.curFn.Code[bj].A = len(c.curFn.Code)
	}
	// Note: patch continue jumps to contPos
	for i := loopStart; i < len(c.curFn.Code); i++ {
		if c.curFn.Code[i].Op == OpJump && c.curFn.Code[i].A == -999 {
			c.curFn.Code[i].A = contPos
		}
	}
}

func (c *Compiler) compileWhile(stmt *ast.WhileStmt) {
	loopStart := len(c.curFn.Code)
	c.curScope().loops = append(c.curScope().loops, loopCtx{contTarget: loopStart})
	c.compileExpr(stmt.Cond)
	exitJump := c.emit(OpJumpIfFalse, 0, 0, stmt.Span)
	c.compileBlock(stmt.Body)
	c.emit(OpPop, 0, 0, stmt.Span)
	c.emit(OpJump, loopStart, 0, stmt.Span)
	c.patchJump(exitJump)
	ctx := c.curScope().loops[len(c.curScope().loops)-1]
	c.curScope().loops = c.curScope().loops[:len(c.curScope().loops)-1]
	for _, bj := range ctx.breakJumps {
		c.curFn.Code[bj].A = len(c.curFn.Code)
	}
}

func (c *Compiler) compileExpr(e ast.Expr) {
	if e == nil {
		c.emit(OpNil, 0, 0, span.Span{})
		return
	}
	switch x := e.(type) {
	case *ast.IntLit:
		c.emit(OpConst, c.addConst(Const{Kind: ConstInt, Int: x.Value}), 0, x.Span)
	case *ast.FloatLit:
		c.emit(OpConst, c.addConst(Const{Kind: ConstFloat, Float: x.Value}), 0, x.Span)
	case *ast.BoolLit:
		if x.Value {
			c.emit(OpTrue, 0, 0, x.Span)
		} else {
			c.emit(OpFalse, 0, 0, x.Span)
		}
	case *ast.CharLit:
		c.emit(OpConst, c.addConst(Const{Kind: ConstChar, Char: x.Value}), 0, x.Span)
	case *ast.StringLit:
		c.emit(OpConst, c.addStr(x.Value), 0, x.Span)
	case *ast.UnitLit:
		c.emit(OpNil, 0, 0, x.Span)
	case *ast.InterpStringExpr:
		if len(x.Parts) == 0 {
			c.emit(OpConst, c.addStr(""), 0, x.Span)
			return
		}
		for i, p := range x.Parts {
			if p.IsExpr {
				c.compileExpr(p.Expr)
				c.emit(OpGetGlobal, c.addStr("to_string"), 0, p.Expr.GetSpan())
				// Oops — simpler: OpConcat converts both sides via VM formatting!
				c.curFn.Code = c.curFn.Code[:len(c.curFn.Code)-1]
			} else {
				c.emit(OpConst, c.addStr(p.Text), 0, x.Span)
			}
			if i > 0 {
				c.emit(OpConcat, 0, 0, x.Span)
			}
		}
		if len(x.Parts) == 1 && x.Parts[0].IsExpr {
			c.emit(OpConst, c.addStr(""), 0, x.Span)
			c.emit(OpConcat, 0, 0, x.Span)
		}
	case *ast.IdentExpr:
		c.emitLoadVar(x.Name, x.Span)
	case *ast.ListExpr:
		for _, el := range x.Elems {
			c.compileExpr(el)
		}
		c.emit(OpBuildList, len(x.Elems), 0, x.Span)
	case *ast.MapExpr:
		for _, ent := range x.Entries {
			c.compileExpr(ent.Key)
			c.compileExpr(ent.Value)
		}
		c.emit(OpBuildMap, len(x.Entries), 0, x.Span)
	case *ast.TupleExpr:
		for _, el := range x.Elems {
			c.compileExpr(el)
		}
		c.emit(OpBuildTuple, len(x.Elems), 0, x.Span)
	case *ast.BlockExpr:
		c.compileBlock(x)
	case *ast.UnaryExpr:
		c.compileExpr(x.Expr)
		if x.Op == "-" {
			c.emit(OpNeg, 0, 0, x.Span)
		} else {
			c.emit(OpNot, 0, 0, x.Span)
		}
	case *ast.BinaryExpr:
		c.compileBinary(x)
	case *ast.CallExpr:
		c.compileCall(x)
	case *ast.FieldExpr:
		if id, ok := x.Obj.(*ast.IdentExpr); ok {
			if meta, ok := c.prog.Ctors[id.Name+"."+x.Field]; ok && len(meta.Fields) == 0 {
				c.emit(OpBuildCtor, c.addStr(meta.Tag), 0, x.Span)
				return
			}
			if _, isAlias := c.modAliases[id.Name]; isAlias {
				c.emit(OpGetGlobal, c.addStr(id.Name+"."+x.Field), 0, x.Span)
				return
			}
		}
		c.compileExpr(x.Obj)
		c.emit(OpGetField, c.addStr(x.Field), 0, x.Span)
	case *ast.IndexExpr:
		c.compileExpr(x.Obj)
		c.compileExpr(x.Index)
		c.emit(OpGetIndex, 0, 0, x.Span)
	case *ast.TryExpr:
		c.compileExpr(x.Expr)
		tmp := c.addLocal("$try")
		c.emit(OpSetLocal, tmp, 0, x.Span)
		// If Ok(v) or Some(v): yield v; else return Err(e) / None.
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpMatchTag, c.addStr("Result.Ok"), 0, x.Span)
		jOk := c.emit(OpJumpIfTrue, 0, 0, x.Span)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpMatchTag, c.addStr("Option.Some"), 0, x.Span)
		jSome := c.emit(OpJumpIfTrue, 0, 0, x.Span)
		// Propagate early return
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emitEnsuresChecks(x.Span)
		if c.handleDepth > 0 {
			c.emit(OpReturnFn, 0, 0, x.Span)
		} else {
			c.emit(OpReturn, 0, 0, x.Span)
		}
		c.patchJump(jOk)
		c.patchJump(jSome)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpExtract, 0, 0, x.Span)
	case *ast.ReturnExpr:
		if x.Value != nil {
			c.compileExpr(x.Value)
		} else {
			c.emit(OpNil, 0, 0, x.Span)
		}
		c.emitEnsuresChecks(x.Span)
		if c.handleDepth > 0 {
			c.emit(OpReturnFn, 0, 0, x.Span)
		} else {
			c.emit(OpReturn, 0, 0, x.Span)
		}
	case *ast.BreakExpr:
		if len(c.curScope().loops) > 0 {
			j := c.emit(OpJump, 0, 0, x.Span)
			top := &c.curScope().loops[len(c.curScope().loops)-1]
			top.breakJumps = append(top.breakJumps, j)
		}
	case *ast.ContinueExpr:
		if len(c.curScope().loops) > 0 {
			top := c.curScope().loops[len(c.curScope().loops)-1]
			target := top.contTarget
			if target == -1 {
				target = -999 // patched by compileFor
			}
			c.emit(OpJump, target, 0, x.Span)
		}
	case *ast.LambdaExpr:
		c.compileLambda(x)
	case *ast.IfExpr:
		c.compileExpr(x.Cond)
		jElse := c.emit(OpJumpIfFalse, 0, 0, x.Span)
		c.compileExpr(x.Then)
		jEnd := c.emit(OpJump, 0, 0, x.Span)
		c.patchJump(jElse)
		if x.Else != nil {
			c.compileExpr(x.Else)
		} else {
			c.emit(OpNil, 0, 0, x.Span)
		}
		c.patchJump(jEnd)
	case *ast.MatchExpr:
		c.compileMatch(x)
	case *ast.HandleExpr:
		c.compileHandle(x)
	case *ast.ScopeExpr:
		c.enterBlockScope()
		defer c.exitBlockScope()
		c.emit(OpEnterScope, 0, 0, x.Span)
		slot := c.addLocal(x.Name)
		c.emit(OpSetLocal, slot, 0, x.Span)
		c.compileBlock(x.Body)
		c.emit(OpExitScope, 0, 0, x.Span)
	}
}

func (c *Compiler) compileBinary(x *ast.BinaryExpr) {
	if x.Op == "|>" {
		if call, ok := x.Right.(*ast.CallExpr); ok {
			newArgs := append([]ast.CallArg{{Value: x.Left, Span: x.Left.GetSpan()}}, call.Args...)
			c.compileCall(&ast.CallExpr{Callee: call.Callee, Args: newArgs, Span: x.Span})
			return
		}
		c.compileCall(&ast.CallExpr{Callee: x.Right, Args: []ast.CallArg{{Value: x.Left, Span: x.Left.GetSpan()}}, Span: x.Span})
		return
	}
	if x.Op == "??" {
		c.compileExpr(x.Left)
		tmp := c.addLocal("$coal")
		c.emit(OpSetLocal, tmp, 0, x.Span)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpMatchTag, c.addStr("Option.Some"), 0, x.Span)
		jSome := c.emit(OpJumpIfTrue, 0, 0, x.Span)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpMatchTag, c.addStr("Result.Ok"), 0, x.Span)
		jOk := c.emit(OpJumpIfTrue, 0, 0, x.Span)
		c.compileExpr(x.Right)
		jEnd := c.emit(OpJump, 0, 0, x.Span)
		c.patchJump(jSome)
		c.patchJump(jOk)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpExtract, 0, 0, x.Span)
		c.patchJump(jEnd)
		return
	}
	if x.Op == "&&" {
		c.compileExpr(x.Left)
		c.emit(OpDup, 0, 0, x.Span)
		j := c.emit(OpJumpIfFalse, 0, 0, x.Span)
		c.emit(OpPop, 0, 0, x.Span)
		c.compileExpr(x.Right)
		c.patchJump(j)
		return
	}
	if x.Op == "||" {
		c.compileExpr(x.Left)
		c.emit(OpDup, 0, 0, x.Span)
		j := c.emit(OpJumpIfTrue, 0, 0, x.Span)
		c.emit(OpPop, 0, 0, x.Span)
		c.compileExpr(x.Right)
		c.patchJump(j)
		return
	}
	c.compileExpr(x.Left)
	c.compileExpr(x.Right)
	switch x.Op {
	case "+":
		c.emit(OpAdd, 0, 0, x.Span)
	case "-":
		c.emit(OpSub, 0, 0, x.Span)
	case "*":
		c.emit(OpMul, 0, 0, x.Span)
	case "/":
		c.emit(OpDiv, 0, 0, x.Span)
	case "%":
		c.emit(OpMod, 0, 0, x.Span)
	case "==":
		c.emit(OpEq, 0, 0, x.Span)
	case "!=":
		c.emit(OpNeq, 0, 0, x.Span)
	case "<":
		c.emit(OpLt, 0, 0, x.Span)
	case "<=":
		c.emit(OpLe, 0, 0, x.Span)
	case ">":
		c.emit(OpGt, 0, 0, x.Span)
	case ">=":
		c.emit(OpGe, 0, 0, x.Span)
	case "..":
		c.emit(OpRange, 0, 0, x.Span)
	case "..=":
		c.emit(OpRangeInc, 0, 0, x.Span)
	}
}

func (c *Compiler) compileCall(x *ast.CallExpr) {
	// Qualified Effect.op(args), Type.Variant(args), or module.fn(args)
	if fe, ok := x.Callee.(*ast.FieldExpr); ok {
		if id, ok := fe.Obj.(*ast.IdentExpr); ok {
			if c.prog.Effects[id.Name] {
				for _, arg := range x.Args {
					c.compileExpr(arg.Value)
				}
				c.emit(OpPerform, c.addStr(id.Name+"."+fe.Field), len(x.Args), x.Span)
				return
			}
			if meta, ok := c.prog.Ctors[id.Name+"."+fe.Field]; ok {
				c.compileCtorCall(meta, x)
				return
			}
			if _, isAlias := c.modAliases[id.Name]; isAlias {
				for _, arg := range x.Args {
					c.compileExpr(arg.Value)
				}
				c.emit(OpGetGlobal, c.addStr(id.Name+"."+fe.Field), 0, x.Span)
				c.emit(OpCall, len(x.Args), 0, x.Span)
				return
			}
		}
		// Method call: receiver.method(args)
		c.compileExpr(fe.Obj)
		for _, arg := range x.Args {
			c.compileExpr(arg.Value)
		}
		c.emit(OpCallMethod, c.addStr(fe.Field), len(x.Args), x.Span)
		return
	}

	// Direct constructor call (record, distinct, variant)
	if id, ok := x.Callee.(*ast.IdentExpr); ok {
		if meta, ok := c.prog.Ctors[id.Name]; ok {
			if _, hasLocal := c.resolveLocal(c.curScope(), id.Name); !hasLocal {
				if _, hasUp := c.resolveUpvalue(c.curScope(), id.Name); !hasUp {
					c.compileCtorCall(meta, x)
					return
				}
			}
		}
	}

	for _, arg := range x.Args {
		c.compileExpr(arg.Value)
	}
	c.compileExpr(x.Callee)
	c.emit(OpCall, len(x.Args), 0, x.Span)
}

func (c *Compiler) compileCtorCall(meta CtorMeta, x *ast.CallExpr) {
	hasSpread := false
	hasNamed := false
	for _, a := range x.Args {
		if a.Spread {
			hasSpread = true
		}
		if a.Name != "" {
			hasNamed = true
		}
	}
	if hasSpread {
		var base ast.Expr
		pairCount := 0
		for _, a := range x.Args {
			if a.Spread {
				base = a.Value
			}
		}
		c.compileExpr(base)
		for _, a := range x.Args {
			if !a.Spread {
				c.emit(OpConst, c.addStr(a.Name), 0, a.Span)
				c.compileExpr(a.Value)
				pairCount++
			}
		}
		c.emit(OpSpreadCtor, c.addStr(meta.Tag), pairCount, x.Span)
		return
	}
	if hasNamed && len(meta.Fields) > 0 {
		byName := map[string]ast.Expr{}
		for _, a := range x.Args {
			byName[a.Name] = a.Value
		}
		for _, f := range meta.Fields {
			if e, ok := byName[f]; ok {
				c.compileExpr(e)
			} else {
				c.emit(OpNil, 0, 0, x.Span)
			}
		}
		c.emit(OpBuildCtor, c.addStr(meta.Tag), len(meta.Fields), x.Span)
		return
	}
	for _, a := range x.Args {
		c.compileExpr(a.Value)
	}
	c.emit(OpBuildCtor, c.addStr(meta.Tag), len(x.Args), x.Span)
}

func (c *Compiler) compileLambda(x *ast.LambdaExpr) {
	savedHandle := c.handleDepth
	savedContracts := c.curContracts
	savedFnName := c.curFnName
	c.handleDepth = 0
	c.curContracts = nil
	c.curFnName = ""

	idx := c.allocFn("$lambda", len(x.Params), c.curFile.Name)
	fn := c.prog.Fns[idx]
	c.pushFn(fn)
	for _, p := range x.Params {
		c.addLocal(p.Name)
	}
	c.compileExpr(x.Body)
	c.emit(OpReturn, 0, 0, x.Span)
	c.popFn()
	c.emit(OpClosure, idx, 0, x.Span)

	c.handleDepth = savedHandle
	c.curContracts = savedContracts
	c.curFnName = savedFnName
}

func (c *Compiler) compileHandle(x *ast.HandleExpr) {
	// Compile body thunk `() => x.Expr` marked IsHandleBody so OpReturnFn unwinds past it to enclosing fn.
	thunkIdx := c.allocFn("$handle_body", 0, c.curFile.Name)
	c.prog.Fns[thunkIdx].IsHandleBody = true
	c.pushFn(c.prog.Fns[thunkIdx])
	c.handleDepth++
	c.compileExpr(x.Expr)
	c.handleDepth--
	c.emit(OpReturn, 0, 0, x.Span)
	c.popFn()
	c.emit(OpClosure, thunkIdx, 0, x.Span)

	var opCount int
	var retArm *ast.HandleArm
	for i := range x.Arms {
		arm := &x.Arms[i]
		if arm.IsReturn {
			retArm = arm
			continue
		}
		opCount++
		c.emit(OpConst, c.addStr(arm.Effect+"."+arm.Op), 0, arm.Span)
		armIdx := c.allocFn("$arm_"+arm.Effect+"_"+arm.Op, len(arm.Params)+1, c.curFile.Name)
		c.pushFn(c.prog.Fns[armIdx])
		paramSlots := make([]int, len(arm.Params))
		for j := range arm.Params {
			paramSlots[j] = c.addLocal(fmt.Sprintf("$harg%d", j))
		}
		resumeSlot := c.addLocal("resume")
		_ = resumeSlot
		for j, p := range arm.Params {
			c.emit(OpGetLocal, paramSlots[j], 0, p.GetSpan())
			c.compileBindPattern(p, p.GetSpan())
		}
		c.compileExpr(arm.Body)
		c.emit(OpReturn, 0, 0, arm.Span)
		c.popFn()
		c.emit(OpClosure, armIdx, 0, arm.Span)
	}
	hasRet := 0
	if retArm != nil {
		hasRet = 1
		retIdx := c.allocFn("$handle_return", 1, c.curFile.Name)
		c.pushFn(c.prog.Fns[retIdx])
		argSlot := c.addLocal("$retv")
		if len(retArm.Params) > 0 {
			c.emit(OpGetLocal, argSlot, 0, retArm.Span)
			c.compileBindPattern(retArm.Params[0], retArm.Span)
		}
		c.compileExpr(retArm.Body)
		c.emit(OpReturn, 0, 0, retArm.Span)
		c.popFn()
		c.emit(OpClosure, retIdx, 0, retArm.Span)
	}
	c.emit(OpPushHandle, opCount, hasRet, x.Span)
}

func (c *Compiler) compileMatch(x *ast.MatchExpr) {
	c.enterBlockScope()
	defer c.exitBlockScope()
	c.compileExpr(x.Scrutinee)
	scrutSlot := c.addLocal("$scrut")
	c.emit(OpSetLocal, scrutSlot, 0, x.Span)

	var endJumps []int
	for _, arm := range x.Arms {
		c.enterBlockScope()
		var failJumps []int
		c.emit(OpGetLocal, scrutSlot, 0, arm.Span)
		c.compileTestPattern(arm.Pat, &failJumps)
		c.emit(OpGetLocal, scrutSlot, 0, arm.Span)
		c.compileBindPattern(arm.Pat, arm.Span)
		if arm.Guard != nil {
			c.compileExpr(arm.Guard)
			failJumps = append(failJumps, c.emit(OpJumpIfFalse, 0, 0, arm.Guard.GetSpan()))
		}
		c.compileExpr(arm.Body)
		endJumps = append(endJumps, c.emit(OpJump, 0, 0, arm.Span))
		for _, fj := range failJumps {
			c.patchJump(fj)
		}
		c.exitBlockScope()
	}
	// Exhaustive matches won't reach here; safety fallback emits Unit.
	c.emit(OpNil, 0, 0, x.Span)
	for _, ej := range endJumps {
		c.patchJump(ej)
	}
}

// compileTestPattern expects the value to test on top of stack (consumes it) and appends jump-if-fail indices.
func (c *Compiler) compileTestPattern(p ast.Pattern, failJumps *[]int) {
	switch x := p.(type) {
	case *ast.WildPat, *ast.VarPat:
		c.emit(OpPop, 0, 0, p.GetSpan())
	case *ast.AsPat:
		c.compileTestPattern(x.Pat, failJumps)
	case *ast.OrPat:
		tmp := c.addLocal("$or")
		c.emit(OpSetLocal, tmp, 0, x.Span)
		var lFail []int
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.compileTestPattern(x.Left, &lFail)
		okJump := c.emit(OpJump, 0, 0, x.Span)
		for _, fj := range lFail {
			c.patchJump(fj)
		}
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.compileTestPattern(x.Right, failJumps)
		c.patchJump(okJump)
	case *ast.LitPat:
		c.compileExpr(x.Value)
		c.emit(OpEq, 0, 0, x.Span)
		*failJumps = append(*failJumps, c.emit(OpJumpIfFalse, 0, 0, x.Span))
	case *ast.TuplePat:
		tmp := c.addLocal("$tup")
		c.emit(OpSetLocal, tmp, 0, x.Span)
		for i, el := range x.Elems {
			c.emit(OpGetLocal, tmp, 0, el.GetSpan())
			c.emit(OpExtract, i, 0, el.GetSpan())
			c.compileTestPattern(el, failJumps)
		}
	case *ast.ListPat:
		tmp := c.addLocal("$list")
		c.emit(OpSetLocal, tmp, 0, x.Span)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		if x.HasRest {
			c.emit(OpMatchLen, len(x.Elems), 0, x.Span)
		} else {
			c.emit(OpMatchLenEq, len(x.Elems), 0, x.Span)
		}
		*failJumps = append(*failJumps, c.emit(OpJumpIfFalse, 0, 0, x.Span))
		for i, el := range x.Elems {
			c.emit(OpGetLocal, tmp, 0, el.GetSpan())
			c.emit(OpExtract, i, 0, el.GetSpan())
			c.compileTestPattern(el, failJumps)
		}
	case *ast.CtorPat:
		tag := x.Name
		if x.Qual != "" {
			tag = x.Qual + "." + x.Name
		}
		if meta, ok := c.prog.Ctors[tag]; ok {
			tag = meta.Tag
		}
		tmp := c.addLocal("$ctor")
		c.emit(OpSetLocal, tmp, 0, x.Span)
		c.emit(OpGetLocal, tmp, 0, x.Span)
		c.emit(OpMatchTag, c.addStr(tag), 0, x.Span)
		*failJumps = append(*failJumps, c.emit(OpJumpIfFalse, 0, 0, x.Span))
		meta := c.prog.Ctors[tag]
		for i, f := range x.Fields {
			idx := i
			if f.Name != "" {
				for j, fn := range meta.Fields {
					if fn == f.Name {
						idx = j
						break
					}
				}
			}
			c.emit(OpGetLocal, tmp, 0, f.Span)
			c.emit(OpExtract, idx, 0, f.Span)
			c.compileTestPattern(f.Pat, failJumps)
		}
	}
}

func hasPatternVars(p ast.Pattern) bool {
	if p == nil {
		return false
	}
	switch x := p.(type) {
	case *ast.VarPat, *ast.AsPat:
		return true
	case *ast.OrPat:
		return hasPatternVars(x.Left) || hasPatternVars(x.Right)
	case *ast.TuplePat:
		for _, el := range x.Elems {
			if hasPatternVars(el) {
				return true
			}
		}
	case *ast.ListPat:
		for _, el := range x.Elems {
			if hasPatternVars(el) {
				return true
			}
		}
		return x.HasRest && x.Rest != "_"
	case *ast.CtorPat:
		for _, f := range x.Fields {
			if hasPatternVars(f.Pat) {
				return true
			}
		}
	}
	return false
}

func (c *Compiler) addVarLocal(name string) int {
	if c.orSlotMap != nil {
		if slot, ok := c.orSlotMap[name]; ok {
			return slot
		}
	}
	slot := c.addLocal(name)
	if c.orSlotMap != nil {
		c.orSlotMap[name] = slot
	}
	return slot
}

// compileBindPattern consumes the value on top of stack and binds all variables in p.
func (c *Compiler) compileBindPattern(p ast.Pattern, sp span.Span) {
	switch x := p.(type) {
	case *ast.WildPat, *ast.LitPat:
		c.emit(OpPop, 0, 0, sp)
	case *ast.VarPat:
		slot := c.addVarLocal(x.Name)
		c.emit(OpSetLocal, slot, 0, x.Span)
	case *ast.AsPat:
		c.emit(OpDup, 0, 0, x.Span)
		slot := c.addVarLocal(x.Name)
		c.emit(OpSetLocal, slot, 0, x.Span)
		c.compileBindPattern(x.Pat, sp)
	case *ast.OrPat:
		if !hasPatternVars(x.Left) && !hasPatternVars(x.Right) {
			c.emit(OpPop, 0, 0, sp)
			return
		}
		tmp := c.addLocal("$bor")
		c.emit(OpSetLocal, tmp, 0, sp)
		var lFail []int
		c.emit(OpGetLocal, tmp, 0, sp)
		c.compileTestPattern(x.Left, &lFail)
		saved := c.orSlotMap
		slots := map[string]int{}
		for k, v := range saved {
			slots[k] = v
		}
		c.orSlotMap = slots
		c.emit(OpGetLocal, tmp, 0, sp)
		c.compileBindPattern(x.Left, sp)
		okJump := c.emit(OpJump, 0, 0, sp)
		for _, fj := range lFail {
			c.patchJump(fj)
		}
		c.emit(OpGetLocal, tmp, 0, sp)
		c.compileBindPattern(x.Right, sp)
		c.patchJump(okJump)
		c.orSlotMap = saved
	case *ast.TuplePat:
		tmp := c.addLocal("$btup")
		c.emit(OpSetLocal, tmp, 0, sp)
		for i, el := range x.Elems {
			c.emit(OpGetLocal, tmp, 0, el.GetSpan())
			c.emit(OpExtract, i, 0, el.GetSpan())
			c.compileBindPattern(el, el.GetSpan())
		}
	case *ast.ListPat:
		tmp := c.addLocal("$blist")
		c.emit(OpSetLocal, tmp, 0, sp)
		for i, el := range x.Elems {
			c.emit(OpGetLocal, tmp, 0, el.GetSpan())
			c.emit(OpExtract, i, 0, el.GetSpan())
			c.compileBindPattern(el, el.GetSpan())
		}
		if x.HasRest && x.Rest != "_" {
			c.emit(OpGetLocal, tmp, 0, sp)
			c.emit(OpListTail, len(x.Elems), 0, sp)
			slot := c.addVarLocal(x.Rest)
			c.emit(OpSetLocal, slot, 0, sp)
		}
	case *ast.CtorPat:
		tag := x.Name
		if x.Qual != "" {
			tag = x.Qual + "." + x.Name
		}
		if meta, ok := c.prog.Ctors[tag]; ok {
			tag = meta.Tag
		}
		meta := c.prog.Ctors[tag]
		tmp := c.addLocal("$bctor")
		c.emit(OpSetLocal, tmp, 0, sp)
		for i, f := range x.Fields {
			idx := i
			if f.Name != "" {
				for j, fn := range meta.Fields {
					if fn == f.Name {
						idx = j
						break
					}
				}
			}
			c.emit(OpGetLocal, tmp, 0, f.Span)
			c.emit(OpExtract, idx, 0, f.Span)
			c.compileBindPattern(f.Pat, f.Span)
		}
	}
}

// Disassemble renders readable bytecode for `vela disasm`.
func (p *Program) Disassemble() string {
	var sb strings.Builder
	for i, fn := range p.Fns {
		fmt.Fprintf(&sb, "fn #%d %s (arity=%d, locals=%d, upvals=%d) [%s]\n", i, fn.Name, fn.Arity, fn.NumLocals, len(fn.Upvalues), fn.FileName)
		for ip, ins := range fn.Code {
			extra := ""
			switch ins.Op {
			case OpConst, OpGetGlobal, OpSetGlobal, OpGetField, OpCallMethod, OpMatchTag, OpBuildCtor, OpSpreadCtor, OpPerform, OpAssert:
				if ins.A >= 0 && ins.A < len(p.Consts) {
					cv := p.Consts[ins.A]
					switch cv.Kind {
					case ConstString:
						extra = fmt.Sprintf(" ; %q", cv.Str)
					case ConstInt:
						extra = fmt.Sprintf(" ; %d", cv.Int)
					case ConstFloat:
						extra = fmt.Sprintf(" ; %g", cv.Float)
					case ConstChar:
						extra = fmt.Sprintf(" ; %q", string(cv.Char))
					}
				}
			case OpClosure:
				if ins.A >= 0 && ins.A < len(p.Fns) {
					extra = fmt.Sprintf(" ; %s", p.Fns[ins.A].Name)
				}
			}
			fmt.Fprintf(&sb, "  %04d  %-15s %4d %4d%s\n", ip, ins.Op, ins.A, ins.B, extra)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}
