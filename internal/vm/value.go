// Package vm executes Vela bytecode with a segmented-stack VM supporting
// true multi-shot algebraic effect continuations and goroutine-backed
// structured concurrency.
package vm

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"vela/internal/bytecode"
)

// Kind identifies the runtime tag of a Value.
type Kind byte

const (
	KindUnit Kind = iota
	KindInt
	KindFloat
	KindBool
	KindChar
	KindString
	KindList
	KindMap
	KindCtor
	KindTuple
	KindClosure
	KindBuiltin
	KindCont
	KindScope
	KindTask
	KindChan
)

// Value is a tagged immutable runtime value in the Vela VM.
type Value struct {
	Kind        Kind
	Int         int64
	Float       float64
	Bool        bool
	Char        rune
	Str         string
	List        []Value
	listClaimed *atomic.Int64 // tracks exclusively claimed append frontier for race-free O(1) amortized push
	Map         *VMap
	Ctor        *VCtor
	Tuple       []Value
	Closure     *Closure
	Builtin     *BuiltinFn
	Cont        *Continuation
	Scope       *TaskScope
	Task        *TaskHandle
	Chan        *VChan
}

// Cell is a mutable slot wrapper allowing closures and handler arms to share lexical `let mut` bindings.
type Cell struct {
	Val Value
}

// VCtor represents an algebraic sum variant, record instance, or distinct newtype value.
type VCtor struct {
	Tag    string
	Fields []Value
}

// VMap is an immutable-interface map using structural string keys for arbitrary Vela keys.
type VMap struct {
	Keys []Value
	Vals map[string]Value
	RawK map[string]Value
}

func NewMap() *VMap {
	return &VMap{Vals: map[string]Value{}, RawK: map[string]Value{}}
}

func (m *VMap) Clone() *VMap {
	nm := &VMap{
		Keys: append([]Value(nil), m.Keys...),
		Vals: make(map[string]Value, len(m.Vals)),
		RawK: make(map[string]Value, len(m.RawK)),
	}
	for k, v := range m.Vals {
		nm.Vals[k] = v
		nm.RawK[k] = m.RawK[k]
	}
	return nm
}

func MapKey(v Value) string {
	switch v.Kind {
	case KindUnit:
		return "u:"
	case KindInt:
		return fmt.Sprintf("i:%d", v.Int)
	case KindFloat:
		f := v.Float
		if f == 0 {
			f = 0 // normalize -0.0 to +0.0
		}
		return fmt.Sprintf("f:%016x", math.Float64bits(f))
	case KindBool:
		if v.Bool {
			return "b:1"
		}
		return "b:0"
	case KindChar:
		return fmt.Sprintf("c:%d", v.Char)
	case KindString:
		return fmt.Sprintf("s%d:%s", len(v.Str), v.Str)
	case KindCtor:
		var sb strings.Builder
		fmt.Fprintf(&sb, "k%d:%s#%d(", len(v.Ctor.Tag), v.Ctor.Tag, len(v.Ctor.Fields))
		for _, f := range v.Ctor.Fields {
			fk := MapKey(f)
			fmt.Fprintf(&sb, "%d:%s", len(fk), fk)
		}
		sb.WriteByte(')')
		return sb.String()
	case KindTuple:
		var sb strings.Builder
		fmt.Fprintf(&sb, "t#%d(", len(v.Tuple))
		for _, el := range v.Tuple {
			ek := MapKey(el)
			fmt.Fprintf(&sb, "%d:%s", len(ek), ek)
		}
		sb.WriteByte(')')
		return sb.String()
	case KindList:
		var sb strings.Builder
		fmt.Fprintf(&sb, "l#%d[", len(v.List))
		for _, el := range v.List {
			ek := MapKey(el)
			fmt.Fprintf(&sb, "%d:%s", len(ek), ek)
		}
		sb.WriteByte(']')
		return sb.String()
	default:
		d := v.Display()
		return fmt.Sprintf("x%d:%s", len(d), d)
	}
}

// Closure pairs a compiled bytecode Function with its captured upvalue cells.
type Closure struct {
	Fn     *bytecode.Function
	Upvals []*Cell
}

// BuiltinFn is a Go-backed intrinsic function or bound method.
type BuiltinFn struct {
	Name string
	Fn   func(vm *VM, args []Value) (Value, error)
}

// Continuation captures a delimited execution slice for deep algebraic effect handling.
type Continuation struct {
	Frames   []Frame
	Stack    []Value
	Locals   []Value
	Handlers []HandlerFrame
	Arms     map[string]*Closure
	RetArm   *Closure
}

// HandlerFrame sits on the VM handler stack while executing inside `handle`.
type HandlerFrame struct {
	FrameIdx int // frame index where OpPushHandle ran (below the thunk)
	StackLen int // value stack length before the thunk frame was pushed
	Arms     map[string]*Closure
	RetArm   *Closure
}

// Frame is a single bytecode activation record.
type Frame struct {
	Closure    *Closure
	IP         int
	Base       int // base index into VM value stack
	LocalsBase int // base index into VM locals slab (used when Cells == nil)
	Cells      []*Cell
}

// TaskScope tracks goroutines spawned inside a `scope s:` block.
type TaskScope struct {
	wg sync.WaitGroup
}

// TaskHandle holds the result of a spawned concurrent task.
type TaskHandle struct {
	done chan struct{}
	val  Value
	err  error
}

// VChan is a typed concurrent message channel backed by a mutex/condvar ring buffer.
type VChan struct {
	mu       sync.Mutex
	notEmpty *sync.Cond
	notFull  *sync.Cond
	buf      []Value
	head     int
	tail     int
	count    int
	closed   bool
}

func newVChan(cap int) *VChan {
	if cap <= 0 {
		cap = 64
	}
	ch := &VChan{buf: make([]Value, cap)}
	ch.notEmpty = sync.NewCond(&ch.mu)
	ch.notFull = sync.NewCond(&ch.mu)
	return ch
}

func (ch *VChan) Send(val Value) error {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	for ch.count == len(ch.buf) && !ch.closed {
		ch.notFull.Wait()
	}
	if ch.closed {
		return fmt.Errorf("send on closed channel")
	}
	ch.buf[ch.tail] = val
	ch.tail = (ch.tail + 1) % len(ch.buf)
	ch.count++
	ch.notEmpty.Signal()
	return nil
}

func (ch *VChan) Recv() Value {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	for ch.count == 0 && !ch.closed {
		ch.notEmpty.Wait()
	}
	if ch.count == 0 {
		return CtorVal("Option.None")
	}
	out := ch.buf[ch.head]
	ch.buf[ch.head] = Value{}
	ch.head = (ch.head + 1) % len(ch.buf)
	ch.count--
	ch.notFull.Signal()
	return CtorVal("Option.Some", out)
}

func (ch *VChan) TryRecv() Value {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.count == 0 {
		return CtorVal("Option.None")
	}
	out := ch.buf[ch.head]
	ch.buf[ch.head] = Value{}
	ch.head = (ch.head + 1) % len(ch.buf)
	ch.count--
	ch.notFull.Signal()
	return CtorVal("Option.Some", out)
}

func (ch *VChan) Close() {
	ch.mu.Lock()
	ch.closed = true
	ch.notEmpty.Broadcast()
	ch.notFull.Broadcast()
	ch.mu.Unlock()
}

// Constructors
func UnitVal() Value           { return Value{Kind: KindUnit} }
func IntVal(n int64) Value     { return Value{Kind: KindInt, Int: n} }
func FloatVal(f float64) Value { return Value{Kind: KindFloat, Float: f} }
func BoolVal(b bool) Value     { return Value{Kind: KindBool, Bool: b} }
func CharVal(r rune) Value     { return Value{Kind: KindChar, Char: r} }
func StrVal(s string) Value    { return Value{Kind: KindString, Str: s} }
func ListVal(xs []Value) Value { return Value{Kind: KindList, List: xs} }
func ListValWithCap(xs []Value) Value {
	var frontier atomic.Int64
	frontier.Store(int64(len(xs)))
	return Value{Kind: KindList, List: xs, listClaimed: &frontier}
}
func MapVal(m *VMap) Value        { return Value{Kind: KindMap, Map: m} }
func TupleVal(xs []Value) Value   { return Value{Kind: KindTuple, Tuple: xs} }
func ClosureVal(c *Closure) Value { return Value{Kind: KindClosure, Closure: c} }
func CtorVal(tag string, fields ...Value) Value {
	return Value{Kind: KindCtor, Ctor: &VCtor{Tag: tag, Fields: fields}}
}

// Equal performs structural deep equality across all Vela values.
func Equal(a, b Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindUnit:
		return true
	case KindInt:
		return a.Int == b.Int
	case KindFloat:
		return a.Float == b.Float
	case KindBool:
		return a.Bool == b.Bool
	case KindChar:
		return a.Char == b.Char
	case KindString:
		return a.Str == b.Str
	case KindList:
		if len(a.List) != len(b.List) {
			return false
		}
		for i := range a.List {
			if !Equal(a.List[i], b.List[i]) {
				return false
			}
		}
		return true
	case KindTuple:
		if len(a.Tuple) != len(b.Tuple) {
			return false
		}
		for i := range a.Tuple {
			if !Equal(a.Tuple[i], b.Tuple[i]) {
				return false
			}
		}
		return true
	case KindMap:
		if len(a.Map.Vals) != len(b.Map.Vals) {
			return false
		}
		for k, va := range a.Map.Vals {
			vb, ok := b.Map.Vals[k]
			if !ok || !Equal(va, vb) {
				return false
			}
		}
		return true
	case KindCtor:
		if a.Ctor.Tag != b.Ctor.Tag || len(a.Ctor.Fields) != len(b.Ctor.Fields) {
			return false
		}
		for i := range a.Ctor.Fields {
			if !Equal(a.Ctor.Fields[i], b.Ctor.Fields[i]) {
				return false
			}
		}
		return true
	case KindClosure:
		return a.Closure == b.Closure
	default:
		return false
	}
}

// Display renders a human-readable string representation of v.
func (v Value) Display() string {
	switch v.Kind {
	case KindUnit:
		return "()"
	case KindInt:
		return fmt.Sprintf("%d", v.Int)
	case KindFloat:
		return fmt.Sprintf("%g", v.Float)
	case KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case KindChar:
		return string(v.Char)
	case KindString:
		return v.Str
	case KindList:
		parts := make([]string, len(v.List))
		for i, el := range v.List {
			parts[i] = el.Debug()
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case KindTuple:
		parts := make([]string, len(v.Tuple))
		for i, el := range v.Tuple {
			parts[i] = el.Debug()
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case KindMap:
		keys := make([]string, 0, len(v.Map.Vals))
		for k := range v.Map.Vals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, v.Map.RawK[k].Debug()+": "+v.Map.Vals[k].Debug())
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case KindCtor:
		if len(v.Ctor.Fields) == 0 {
			return v.Ctor.Tag
		}
		if len(v.Ctor.Fields) == 1 && !strings.Contains(v.Ctor.Tag, ".") {
			return v.Ctor.Fields[0].Display()
		}
		parts := make([]string, len(v.Ctor.Fields))
		for i, f := range v.Ctor.Fields {
			parts[i] = f.Debug()
		}
		return v.Ctor.Tag + "(" + strings.Join(parts, ", ") + ")"
	case KindClosure:
		return fmt.Sprintf("<fn %s>", v.Closure.Fn.Name)
	case KindBuiltin:
		return fmt.Sprintf("<builtin %s>", v.Builtin.Name)
	case KindCont:
		return "<continuation>"
	case KindScope:
		return "<scope>"
	case KindTask:
		return "<task>"
	case KindChan:
		return "<chan>"
	}
	return "()"
}

// Debug renders a quoted developer-friendly string representation of v.
func (v Value) Debug() string {
	switch v.Kind {
	case KindString:
		return fmt.Sprintf("%q", v.Str)
	case KindChar:
		return fmt.Sprintf("'%c'", v.Char)
	default:
		return v.Display()
	}
}
