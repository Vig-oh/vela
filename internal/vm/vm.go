package vm

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"vela/internal/bytecode"
)

// VM executes a compiled bytecode.Program.
type VM struct {
	prog      *bytecode.Program
	globals   map[string]Value
	globalMu  *sync.RWMutex
	stack     []Value
	locals    []Value
	frames    []Frame
	handlers  []HandlerFrame
	scopes    []*TaskScope
	stdout    io.Writer
	stdin     *bufio.Reader
	ioMu      *sync.Mutex
	args      []string
	randSrc   *rand.Rand
	preloaded map[string]Value
	sandbox   bool
}

// Options configures VM I/O streams and CLI arguments (great for tests and WASM!).
type Options struct {
	Stdout    io.Writer
	Stdin     io.Reader
	Args      []string
	Preloaded map[string]Value
	Sandbox   bool // Disables host filesystem and env access (for browser/WASM execution).
}

// New creates a VM ready to run prog.
func New(prog *bytecode.Program, opts Options) *VM {
	out := opts.Stdout
	if out == nil {
		out = os.Stdout
	}
	var in *bufio.Reader
	if opts.Stdin != nil {
		in = bufio.NewReader(opts.Stdin)
	} else {
		in = bufio.NewReader(os.Stdin)
	}
	vm := &VM{
		prog:      prog,
		globals:   map[string]Value{},
		globalMu:  &sync.RWMutex{},
		stack:     make([]Value, 0, 256),
		locals:    make([]Value, 0, 256),
		frames:    make([]Frame, 0, 64),
		stdout:    out,
		stdin:     in,
		ioMu:      &sync.Mutex{},
		args:      opts.Args,
		randSrc:   rand.New(rand.NewSource(time.Now().UnixNano())),
		preloaded: opts.Preloaded,
		sandbox:   opts.Sandbox,
	}
	vm.registerGlobals()
	for k, val := range opts.Preloaded {
		vm.globals[k] = val
	}
	return vm
}

func (v *VM) fork() *VM {
	// Snapshot immutable globals map safely for spawned concurrent task.
	v.globalMu.RLock()
	snap := make(map[string]Value, len(v.globals))
	for k, val := range v.globals {
		snap[k] = val
	}
	v.globalMu.RUnlock()
	return &VM{
		prog:     v.prog,
		globals:  snap,
		globalMu: &sync.RWMutex{},
		stack:    make([]Value, 0, 256),
		locals:   make([]Value, 0, 256),
		frames:   make([]Frame, 0, 64),
		stdout:   v.stdout,
		stdin:    v.stdin,
		ioMu:     v.ioMu,
		args:     v.args,
		randSrc:  rand.New(rand.NewSource(time.Now().UnixNano())),
		sandbox:  v.sandbox,
	}
}

func (v *VM) registerGlobals() {
	for name, idx := range v.prog.FnByName {
		v.globals[name] = ClosureVal(&Closure{Fn: v.prog.Fns[idx]})
	}
	// Built-in functions
	v.globals["print"] = builtin("print", func(vm *VM, args []Value) (Value, error) {
		vm.ioMu.Lock()
		for _, a := range args {
			fmt.Fprint(vm.stdout, a.Display())
		}
		vm.ioMu.Unlock()
		return UnitVal(), nil
	})
	v.globals["println"] = builtin("println", func(vm *VM, args []Value) (Value, error) {
		vm.ioMu.Lock()
		for i, a := range args {
			if i > 0 {
				fmt.Fprint(vm.stdout, " ")
			}
			fmt.Fprint(vm.stdout, a.Display())
		}
		fmt.Fprintln(vm.stdout)
		vm.ioMu.Unlock()
		return UnitVal(), nil
	})
	v.globals["assert"] = builtin("assert", func(vm *VM, args []Value) (Value, error) {
		if len(args) != 1 || !args[0].Bool {
			return UnitVal(), fmt.Errorf("assertion failed")
		}
		return UnitVal(), nil
	})
	v.globals["assert_eq"] = builtin("assert_eq", func(vm *VM, args []Value) (Value, error) {
		if len(args) != 2 {
			return UnitVal(), fmt.Errorf("assert_eq expects 2 arguments")
		}
		if !Equal(args[0], args[1]) {
			return UnitVal(), fmt.Errorf("assertion failed: left = %s, right = %s", args[0].Debug(), args[1].Debug())
		}
		return UnitVal(), nil
	})
	v.globals["panic"] = builtin("panic", func(vm *VM, args []Value) (Value, error) {
		if len(args) > 0 {
			return UnitVal(), fmt.Errorf("panic: %s", args[0].Display())
		}
		return UnitVal(), fmt.Errorf("panic")
	})
	v.globals["todo"] = builtin("todo", func(vm *VM, args []Value) (Value, error) {
		msg := "not yet implemented"
		if len(args) > 0 {
			msg = args[0].Display()
		}
		return UnitVal(), fmt.Errorf("todo: %s", msg)
	})
	v.globals["to_string"] = builtin("to_string", func(vm *VM, args []Value) (Value, error) {
		return StrVal(args[0].Display()), nil
	})
	v.globals["parse_int"] = builtin("parse_int", func(vm *VM, args []Value) (Value, error) {
		n, err := strconv.ParseInt(strings.TrimSpace(args[0].Str), 10, 64)
		if err != nil {
			return CtorVal("Result.Err", StrVal(err.Error())), nil
		}
		return CtorVal("Result.Ok", IntVal(n)), nil
	})
	v.globals["parse_float"] = builtin("parse_float", func(vm *VM, args []Value) (Value, error) {
		f, err := strconv.ParseFloat(strings.TrimSpace(args[0].Str), 64)
		if err != nil {
			return CtorVal("Result.Err", StrVal(err.Error())), nil
		}
		return CtorVal("Result.Ok", FloatVal(f)), nil
	})
	v.globals["int_to_float"] = builtin("int_to_float", func(vm *VM, args []Value) (Value, error) {
		return FloatVal(float64(args[0].Int)), nil
	})
	v.globals["float_to_int"] = builtin("float_to_int", func(vm *VM, args []Value) (Value, error) {
		return IntVal(int64(args[0].Float)), nil
	})
	v.globals["char_code"] = builtin("char_code", func(vm *VM, args []Value) (Value, error) {
		for _, r := range args[0].Str {
			return IntVal(int64(r)), nil
		}
		return IntVal(0), nil
	})
	v.globals["from_char_code"] = builtin("from_char_code", func(vm *VM, args []Value) (Value, error) {
		return StrVal(string(rune(args[0].Int))), nil
	})
	v.globals["range"] = builtin("range", func(vm *VM, args []Value) (Value, error) {
		start, end := args[0].Int, args[1].Int
		var xs []Value
		for i := start; i < end; i++ {
			xs = append(xs, IntVal(i))
		}
		return ListVal(xs), nil
	})
	v.globals["len"] = builtin("len", func(vm *VM, args []Value) (Value, error) {
		return valLen(args[0])
	})
	v.globals["chan_new"] = builtin("chan_new", func(vm *VM, args []Value) (Value, error) {
		return Value{Kind: KindChan, Chan: newVChan(64)}, nil
	})
	v.globals["chan_buffered"] = builtin("chan_buffered", func(vm *VM, args []Value) (Value, error) {
		return Value{Kind: KindChan, Chan: newVChan(int(args[0].Int))}, nil
	})
	v.globals["map"] = builtin("map", func(vm *VM, args []Value) (Value, error) {
		xs, fn := args[0].List, args[1]
		out := make([]Value, len(xs))
		for i, x := range xs {
			r, err := vm.callValue(fn, []Value{x})
			if err != nil {
				return UnitVal(), err
			}
			out[i] = r
		}
		return ListVal(out), nil
	})
	v.globals["filter"] = builtin("filter", func(vm *VM, args []Value) (Value, error) {
		xs, fn := args[0].List, args[1]
		var out []Value
		for _, x := range xs {
			r, err := vm.callValue(fn, []Value{x})
			if err != nil {
				return UnitVal(), err
			}
			if r.Bool {
				out = append(out, x)
			}
		}
		return ListVal(out), nil
	})
	v.globals["fold"] = builtin("fold", func(vm *VM, args []Value) (Value, error) {
		xs, acc, fn := args[0].List, args[1], args[2]
		for _, x := range xs {
			r, err := vm.callValue(fn, []Value{acc, x})
			if err != nil {
				return UnitVal(), err
			}
			acc = r
		}
		return acc, nil
	})
	v.globals["sum"] = builtin("sum", func(vm *VM, args []Value) (Value, error) {
		var total int64
		for _, x := range args[0].List {
			total += x.Int
		}
		return IntVal(total), nil
	})
}

func builtin(name string, fn func(vm *VM, args []Value) (Value, error)) Value {
	return Value{Kind: KindBuiltin, Builtin: &BuiltinFn{Name: name, Fn: fn}}
}

// Init runs all top-level global constant initializers.
func (v *VM) Init() error {
	for _, fnIdx := range v.prog.InitFns {
		fn := v.prog.Fns[fnIdx]
		if v.preloaded != nil && strings.HasPrefix(fn.Name, "$init_") {
			if _, ok := v.preloaded[strings.TrimPrefix(fn.Name, "$init_")]; ok {
				continue
			}
		}
		if _, err := v.callClosure(&Closure{Fn: fn}, nil); err != nil {
			return err
		}
	}
	return nil
}

// RunMain executes init functions and then `main()`.
func (v *VM) RunMain() (Value, error) {
	if err := v.Init(); err != nil {
		return UnitVal(), err
	}
	if v.prog.MainFn < 0 {
		return UnitVal(), nil
	}
	return v.callClosure(&Closure{Fn: v.prog.Fns[v.prog.MainFn]}, nil)
}

// RunTest executes a single compiled inline test function.
func (v *VM) RunTest(t bytecode.TestEntry) error {
	if err := v.Init(); err != nil {
		return err
	}
	_, err := v.callClosure(&Closure{Fn: v.prog.Fns[t.FnIdx]}, nil)
	return err
}

func (v *VM) callValue(callee Value, args []Value) (Value, error) {
	switch callee.Kind {
	case KindClosure:
		return v.callClosure(callee.Closure, args)
	case KindBuiltin:
		return callee.Builtin.Fn(v, args)
	case KindCont:
		if len(args) != 1 {
			return UnitVal(), fmt.Errorf("resume expects 1 argument, got %d", len(args))
		}
		res, _, err := v.invokeContinuation(callee.Cont, args[0])
		return res, err
	default:
		return UnitVal(), fmt.Errorf("value %s is not callable", callee.Debug())
	}
}

func (v *VM) callClosure(cl *Closure, args []Value) (Value, error) {
	baseFrames := len(v.frames)
	v.pushFrame(cl, args)
	res, _, err := v.runUntil(baseFrames)
	return res, err
}

func (v *VM) pushFrame(cl *Closure, args []Value) {
	n := cl.Fn.NumLocals
	localsBase := len(v.locals)
	var cells []*Cell
	if cl.Fn.HasCapturedLocals {
		cells = make([]*Cell, n)
		for i := range cells {
			var val Value
			if i < len(args) {
				val = args[i]
			}
			cells[i] = &Cell{Val: val}
		}
	} else if n > 0 {
		end := localsBase + n
		if end <= cap(v.locals) {
			v.locals = v.locals[:end]
		} else {
			newCap := cap(v.locals) * 2
			if newCap < end {
				newCap = end
			}
			grown := make([]Value, end, newCap)
			copy(grown, v.locals)
			v.locals = grown
		}
		if len(args) > 0 {
			limit := len(args)
			if limit > n {
				limit = n
			}
			copy(v.locals[localsBase:end], args[:limit])
		}
	}
	v.frames = append(v.frames, Frame{
		Closure:    cl,
		IP:         0,
		Base:       len(v.stack),
		LocalsBase: localsBase,
		Cells:      cells,
	})
}

func (v *VM) releaseFrameLocals(f *Frame) {
	if f.Cells == nil && f.Closure.Fn.NumLocals > 0 {
		base := f.LocalsBase
		clear(v.locals[base:])
		v.locals = v.locals[:base]
	}
}

func (v *VM) pop() Value {
	n := len(v.stack) - 1
	val := v.stack[n]
	v.stack = v.stack[:n]
	return val
}

func (v *VM) peek() Value {
	return v.stack[len(v.stack)-1]
}

func (v *VM) push(val Value) {
	v.stack = append(v.stack, val)
}

func (v *VM) constStr(idx int) string {
	return v.prog.Consts[idx].Str
}

func (v *VM) runUntil(targetDepth int) (Value, bool, error) {
	for len(v.frames) > targetDepth {
		fi := len(v.frames) - 1
		frame := &v.frames[fi]
		if frame.IP >= len(frame.Closure.Fn.Code) {
			v.releaseFrameLocals(frame)
			v.frames = v.frames[:fi]
			if len(v.frames) == targetDepth {
				return UnitVal(), false, nil
			}
			v.push(UnitVal())
			continue
		}
		ins := frame.Closure.Fn.Code[frame.IP]
		frame.IP++

		switch ins.Op {
		case bytecode.OpConst:
			cv := v.prog.Consts[ins.A]
			switch cv.Kind {
			case bytecode.ConstInt:
				v.push(IntVal(cv.Int))
			case bytecode.ConstFloat:
				v.push(FloatVal(cv.Float))
			case bytecode.ConstString:
				v.push(StrVal(cv.Str))
			case bytecode.ConstChar:
				v.push(CharVal(cv.Char))
			}
		case bytecode.OpNil:
			v.push(UnitVal())
		case bytecode.OpTrue:
			v.push(BoolVal(true))
		case bytecode.OpFalse:
			v.push(BoolVal(false))
		case bytecode.OpPop:
			v.pop()
		case bytecode.OpDup:
			v.push(v.peek())
		case bytecode.OpGetLocal:
			if frame.Cells != nil {
				v.push(frame.Cells[ins.A].Val)
			} else {
				v.push(v.locals[frame.LocalsBase+ins.A])
			}
		case bytecode.OpSetLocal:
			val := v.pop()
			if frame.Cells != nil {
				frame.Cells[ins.A].Val = val
			} else {
				v.locals[frame.LocalsBase+ins.A] = val
			}
		case bytecode.OpGetUpval:
			v.push(frame.Closure.Upvals[ins.A].Val)
		case bytecode.OpSetUpval:
			frame.Closure.Upvals[ins.A].Val = v.pop()
		case bytecode.OpGetGlobal:
			name := v.constStr(ins.A)
			v.globalMu.RLock()
			val, ok := v.globals[name]
			v.globalMu.RUnlock()
			if !ok {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "undefined global '%s'", name)
			}
			v.push(val)
		case bytecode.OpSetGlobal:
			name := v.constStr(ins.A)
			val := v.pop()
			v.globalMu.Lock()
			v.globals[name] = val
			v.globalMu.Unlock()
		case bytecode.OpBuildList:
			elems := make([]Value, ins.A)
			for i := ins.A - 1; i >= 0; i-- {
				elems[i] = v.pop()
			}
			v.push(ListVal(elems))
		case bytecode.OpBuildTuple:
			elems := make([]Value, ins.A)
			for i := ins.A - 1; i >= 0; i-- {
				elems[i] = v.pop()
			}
			v.push(TupleVal(elems))
		case bytecode.OpBuildMap:
			m := NewMap()
			pairs := make([][2]Value, ins.A)
			for i := ins.A - 1; i >= 0; i-- {
				val := v.pop()
				key := v.pop()
				pairs[i] = [2]Value{key, val}
			}
			for _, pr := range pairs {
				mk := MapKey(pr[0])
				if _, exists := m.Vals[mk]; !exists {
					m.Keys = append(m.Keys, pr[0])
				}
				m.RawK[mk] = pr[0]
				m.Vals[mk] = pr[1]
			}
			v.push(MapVal(m))
		case bytecode.OpBuildCtor:
			tag := v.constStr(ins.A)
			fields := make([]Value, ins.B)
			for i := ins.B - 1; i >= 0; i-- {
				fields[i] = v.pop()
			}
			v.push(CtorVal(tag, fields...))
		case bytecode.OpSpreadCtor:
			tag := v.constStr(ins.A)
			meta := v.prog.Ctors[tag]
			updates := map[string]Value{}
			for i := 0; i < ins.B; i++ {
				val := v.pop()
				name := v.pop().Str
				updates[name] = val
			}
			base := v.pop()
			fields := make([]Value, len(base.Ctor.Fields))
			copy(fields, base.Ctor.Fields)
			for name, val := range updates {
				for idx, fname := range meta.Fields {
					if fname == name && idx < len(fields) {
						fields[idx] = val
					}
				}
			}
			v.push(CtorVal(tag, fields...))
		case bytecode.OpGetField:
			name := v.constStr(ins.A)
			obj := v.pop()
			val, err := v.getField(obj, name)
			if err != nil {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%v", err)
			}
			v.push(val)
		case bytecode.OpGetIndex:
			idx := v.pop()
			obj := v.pop()
			val, err := v.getIndex(obj, idx)
			if err != nil {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%v", err)
			}
			v.push(val)
		case bytecode.OpConcat:
			b := v.pop()
			a := v.pop()
			v.push(StrVal(a.Display() + b.Display()))
		case bytecode.OpAdd:
			b, a := v.pop(), v.pop()
			if a.Kind == KindString {
				v.push(StrVal(a.Str + b.Display()))
			} else if a.Kind == KindFloat {
				v.push(FloatVal(a.Float + b.Float))
			} else {
				v.push(IntVal(a.Int + b.Int))
			}
		case bytecode.OpSub:
			b, a := v.pop(), v.pop()
			if a.Kind == KindFloat {
				v.push(FloatVal(a.Float - b.Float))
			} else {
				v.push(IntVal(a.Int - b.Int))
			}
		case bytecode.OpMul:
			b, a := v.pop(), v.pop()
			if a.Kind == KindFloat {
				v.push(FloatVal(a.Float * b.Float))
			} else {
				v.push(IntVal(a.Int * b.Int))
			}
		case bytecode.OpDiv:
			b, a := v.pop(), v.pop()
			if a.Kind == KindFloat {
				v.push(FloatVal(a.Float / b.Float))
			} else {
				if b.Int == 0 {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "division by zero")
				}
				if a.Int == math.MinInt64 && b.Int == -1 {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "integer overflow in division")
				}
				v.push(IntVal(a.Int / b.Int))
			}
		case bytecode.OpMod:
			b, a := v.pop(), v.pop()
			if b.Int == 0 {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "modulo by zero")
			}
			if a.Int == math.MinInt64 && b.Int == -1 {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "integer overflow in modulo")
			}
			v.push(IntVal(a.Int % b.Int))
		case bytecode.OpNeg:
			a := v.pop()
			if a.Kind == KindFloat {
				v.push(FloatVal(-a.Float))
			} else {
				if a.Int == math.MinInt64 {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "integer overflow in negation")
				}
				v.push(IntVal(-a.Int))
			}
		case bytecode.OpNot:
			v.push(BoolVal(!v.pop().Bool))
		case bytecode.OpEq:
			b, a := v.pop(), v.pop()
			v.push(BoolVal(Equal(a, b)))
		case bytecode.OpNeq:
			b, a := v.pop(), v.pop()
			v.push(BoolVal(!Equal(a, b)))
		case bytecode.OpLt:
			b, a := v.pop(), v.pop()
			v.push(BoolVal(compareVals(a, b) < 0))
		case bytecode.OpLe:
			b, a := v.pop(), v.pop()
			v.push(BoolVal(compareVals(a, b) <= 0))
		case bytecode.OpGt:
			b, a := v.pop(), v.pop()
			v.push(BoolVal(compareVals(a, b) > 0))
		case bytecode.OpGe:
			b, a := v.pop(), v.pop()
			v.push(BoolVal(compareVals(a, b) >= 0))
		case bytecode.OpRange, bytecode.OpRangeInc:
			b, a := v.pop().Int, v.pop().Int
			var xs []Value
			if ins.Op == bytecode.OpRangeInc {
				if a <= b {
					for i := a; ; i++ {
						xs = append(xs, IntVal(i))
						if i == b {
							break
						}
					}
				}
			} else {
				for i := a; i < b; i++ {
					xs = append(xs, IntVal(i))
				}
			}
			v.push(ListVal(xs))
		case bytecode.OpJump:
			frame.IP = ins.A
		case bytecode.OpJumpIfFalse:
			if !v.pop().Bool {
				frame.IP = ins.A
			}
		case bytecode.OpJumpIfTrue:
			if v.pop().Bool {
				frame.IP = ins.A
			}
		case bytecode.OpMatchTag:
			tag := v.constStr(ins.A)
			val := v.pop()
			ok := val.Kind == KindCtor && (val.Ctor.Tag == tag || strings.HasSuffix(val.Ctor.Tag, "."+tag))
			v.push(BoolVal(ok))
		case bytecode.OpMatchLen:
			val := v.pop()
			v.push(BoolVal(val.Kind == KindList && len(val.List) >= ins.A))
		case bytecode.OpMatchLenEq:
			val := v.pop()
			v.push(BoolVal(val.Kind == KindList && len(val.List) == ins.A))
		case bytecode.OpExtract:
			val := v.pop()
			switch val.Kind {
			case KindCtor:
				v.push(val.Ctor.Fields[ins.A])
			case KindTuple:
				v.push(val.Tuple[ins.A])
			case KindList:
				v.push(val.List[ins.A])
			default:
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "cannot destructure %s", val.Debug())
			}
		case bytecode.OpListTail:
			val := v.pop()
			tail := make([]Value, len(val.List)-ins.A)
			copy(tail, val.List[ins.A:])
			v.push(ListVal(tail))
		case bytecode.OpAssert:
			cond := v.pop()
			if !cond.Bool {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%s", v.constStr(ins.A))
			}
		case bytecode.OpClosure:
			fn := v.prog.Fns[ins.A]
			upvals := make([]*Cell, len(fn.Upvalues))
			for i, desc := range fn.Upvalues {
				if desc.IsLocal {
					upvals[i] = frame.Cells[desc.Index]
				} else {
					upvals[i] = frame.Closure.Upvals[desc.Index]
				}
			}
			v.push(ClosureVal(&Closure{Fn: fn, Upvals: upvals}))
		case bytecode.OpCall:
			callee := v.pop()
			if callee.Kind == KindClosure {
				base := len(v.stack) - ins.A
				v.pushFrame(callee.Closure, v.stack[base:])
				v.stack = v.stack[:base]
			} else if callee.Kind == KindCont {
				if ins.A != 1 {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "resume expects 1 argument, got %d", ins.A)
				}
				arg := v.pop()
				res, unwound, err := v.invokeContinuation(callee.Cont, arg)
				if err != nil {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%v", err)
				}
				if unwound {
					if len(v.frames) <= targetDepth {
						return res, true, nil
					}
					continue
				}
				v.push(res)
			} else if callee.Kind == KindBuiltin && v.tryPushListHelper(callee.Builtin.Name, ins.A) {
				// Pushed bytecode helper frame so algebraic effects/continuations unwind cleanly.
			} else {
				var args []Value
				if ins.A > 0 {
					base := len(v.stack) - ins.A
					args = make([]Value, ins.A)
					copy(args, v.stack[base:])
					v.stack = v.stack[:base]
				}
				res, err := v.callValue(callee, args)
				if err != nil {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%v", err)
				}
				v.push(res)
			}
		case bytecode.OpCallMethod:
			method := v.constStr(ins.A)
			args := make([]Value, ins.B)
			for i := ins.B - 1; i >= 0; i-- {
				args[i] = v.pop()
			}
			recv := v.pop()
			res, pushedFrame, err := v.callMethod(recv, method, args)
			if err != nil {
				return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%v", err)
			}
			if !pushedFrame {
				v.push(res)
			}
		case bytecode.OpReturn:
			retVal := v.pop()
			v.releaseFrameLocals(frame)
			v.frames = v.frames[:fi]
			// If a handler's body thunk just exited normally, pop the handler and apply RetArm!
			if len(v.handlers) > 0 && v.handlers[len(v.handlers)-1].FrameIdx == len(v.frames)-1 {
				// Wait: check if stack depth returned to the handler's base!
				h := v.handlers[len(v.handlers)-1]
				if len(v.stack) == h.StackLen {
					v.handlers = v.handlers[:len(v.handlers)-1]
					if h.RetArm != nil {
						v.pushFrame(h.RetArm, []Value{retVal})
						continue
					}
				}
			}
			if len(v.frames) == targetDepth {
				return retVal, false, nil
			}
			v.push(retVal)
		case bytecode.OpReturnFn:
			retVal := v.pop()
			// Unwind any enclosing handle-body thunks plus the enclosing non-handle-body fn frame.
			baseLocals := len(v.locals)
			for len(v.frames) > 0 && v.frames[len(v.frames)-1].Closure.Fn.IsHandleBody {
				baseLocals = v.frames[len(v.frames)-1].LocalsBase
				v.frames = v.frames[:len(v.frames)-1]
			}
			baseStack := len(v.stack)
			if len(v.frames) > 0 {
				f := &v.frames[len(v.frames)-1]
				baseStack = f.Base
				baseLocals = f.LocalsBase
				v.frames = v.frames[:len(v.frames)-1]
			}
			if baseStack <= len(v.stack) {
				v.stack = v.stack[:baseStack]
			}
			if baseLocals < len(v.locals) {
				clear(v.locals[baseLocals:])
				v.locals = v.locals[:baseLocals]
			}
			// Drop any handler frames installed inside the unwound function(s).
			for len(v.handlers) > 0 && v.handlers[len(v.handlers)-1].FrameIdx >= len(v.frames) {
				v.handlers = v.handlers[:len(v.handlers)-1]
			}
			if len(v.frames) <= targetDepth {
				return retVal, false, nil
			}
			v.push(retVal)
		case bytecode.OpPushHandle:
			var retArm *Closure
			if ins.B == 1 {
				retArm = v.pop().Closure
			}
			arms := make(map[string]*Closure, ins.A)
			for i := 0; i < ins.A; i++ {
				armCl := v.pop().Closure
				opName := v.pop().Str
				arms[opName] = armCl
			}
			thunk := v.pop().Closure
			v.handlers = append(v.handlers, HandlerFrame{
				FrameIdx: len(v.frames) - 1,
				StackLen: len(v.stack),
				Arms:     arms,
				RetArm:   retArm,
			})
			v.pushFrame(thunk, nil)
		case bytecode.OpPerform:
			opName := v.constStr(ins.A)
			args := make([]Value, ins.B)
			for i := ins.B - 1; i >= 0; i-- {
				args[i] = v.pop()
			}
			// Search handler stack from innermost to outermost.
			found := -1
			for hi := len(v.handlers) - 1; hi >= 0; hi-- {
				if _, ok := v.handlers[hi].Arms[opName]; ok {
					found = hi
					break
				}
			}
			if found < 0 {
				res, err := v.defaultEffect(opName, args)
				if err != nil {
					return UnitVal(), false, v.runtimeErr(frame, ins.Line, "%v", err)
				}
				v.push(res)
				continue
			}
			h := v.handlers[found]
			armCl := h.Arms[opName]
			// Capture delimited continuation slice above handler h (deep handler!).
			baseFrameIdx := h.FrameIdx + 1
			baseStackLen := h.StackLen
			baseLocalsLen := v.frames[baseFrameIdx].LocalsBase
			capFrames := cloneFrames(v.frames[baseFrameIdx:], baseStackLen, baseLocalsLen)
			capStack := make([]Value, len(v.stack)-baseStackLen)
			copy(capStack, v.stack[baseStackLen:])
			var capLocals []Value
			if len(v.locals) > baseLocalsLen {
				capLocals = make([]Value, len(v.locals)-baseLocalsLen)
				copy(capLocals, v.locals[baseLocalsLen:])
			}
			capHandlers := cloneHandlers(v.handlers[found+1:], baseFrameIdx, baseStackLen)
			cont := &Continuation{
				Frames:   capFrames,
				Stack:    capStack,
				Locals:   capLocals,
				Handlers: capHandlers,
				Arms:     h.Arms,
				RetArm:   h.RetArm,
			}
			// Unwind to handler's enclosing frame & invoke handler arm outside h.
			v.frames = v.frames[:baseFrameIdx]
			v.stack = v.stack[:baseStackLen]
			if baseLocalsLen < len(v.locals) {
				clear(v.locals[baseLocalsLen:])
				v.locals = v.locals[:baseLocalsLen]
			}
			v.handlers = v.handlers[:found]
			callArgs := append(args, Value{Kind: KindCont, Cont: cont})
			v.pushFrame(armCl, callArgs)
			if len(v.frames) <= targetDepth {
				return UnitVal(), true, nil
			}
		case bytecode.OpEnterScope:
			sc := &TaskScope{}
			v.scopes = append(v.scopes, sc)
			v.push(Value{Kind: KindScope, Scope: sc})
		case bytecode.OpExitScope:
			if len(v.scopes) > 0 {
				sc := v.scopes[len(v.scopes)-1]
				v.scopes = v.scopes[:len(v.scopes)-1]
				sc.wg.Wait()
			}
		default:
			return UnitVal(), false, v.runtimeErr(frame, ins.Line, "unknown opcode %s", ins.Op)
		}
	}
	return UnitVal(), false, nil
}

// invokeContinuation resumes a captured delimited continuation with val (deep handler).
// Because we clone Frames, Stack, Locals, Handlers, and each Frame's Cells slice on every entry,
// multi-shot `resume` (calling resume multiple times) works with total isolation!
func (v *VM) invokeContinuation(cont *Continuation, val Value) (Value, bool, error) {
	baseFrameIdx := len(v.frames)
	baseStackLen := len(v.stack)
	baseLocalsLen := len(v.locals)
	targetDepth := baseFrameIdx

	// Re-push deep handler frame right below resumed continuation frames.
	v.handlers = append(v.handlers, HandlerFrame{
		FrameIdx: baseFrameIdx - 1,
		StackLen: baseStackLen,
		Arms:     cont.Arms,
		RetArm:   cont.RetArm,
	})
	// Restore cloned stack with resumed value pushed as OpPerform's result.
	resStack := make([]Value, len(cont.Stack)+1)
	copy(resStack, cont.Stack)
	resStack[len(cont.Stack)] = val
	v.stack = append(v.stack, resStack...)

	// Restore cloned flat locals snapshot.
	if len(cont.Locals) > 0 {
		v.locals = append(v.locals, cont.Locals...)
	}

	// Restore cloned frames shifted by baseStackLen and baseLocalsLen.
	for _, cf := range cont.Frames {
		var ncells []*Cell
		if cf.Cells != nil {
			ncells = make([]*Cell, len(cf.Cells))
			for i, c := range cf.Cells {
				ncells[i] = &Cell{Val: c.Val}
			}
		}
		v.frames = append(v.frames, Frame{
			Closure:    cf.Closure,
			IP:         cf.IP,
			Base:       cf.Base + baseStackLen,
			LocalsBase: cf.LocalsBase + baseLocalsLen,
			Cells:      ncells,
		})
	}
	// Restore cloned inner handlers shifted to new offsets.
	for _, ch := range cont.Handlers {
		v.handlers = append(v.handlers, HandlerFrame{
			FrameIdx: ch.FrameIdx + baseFrameIdx,
			StackLen: ch.StackLen + baseStackLen,
			Arms:     ch.Arms,
			RetArm:   ch.RetArm,
		})
	}
	// Wait: when the resumed thunk finishes normally inside invokeContinuation, OpReturn checks
	// FrameIdx == len(v.frames)-1 (which is baseFrameIdx-1!). Wait: if targetDepth == baseFrameIdx,
	// ensure we save/restore caller stack frame cleanly!
	res, unwound, err := v.runUntil(targetDepth)
	// Clean up handler if aborted inside resume without normal return (already popped on OpPerform).
	for len(v.handlers) > 0 && v.handlers[len(v.handlers)-1].FrameIdx >= baseFrameIdx {
		v.handlers = v.handlers[:len(v.handlers)-1]
	}
	return res, unwound, err
}

func cloneFrames(src []Frame, baseStack, baseLocals int) []Frame {
	out := make([]Frame, len(src))
	for i, f := range src {
		var ncells []*Cell
		if f.Cells != nil {
			ncells = make([]*Cell, len(f.Cells))
			for j, c := range f.Cells {
				ncells[j] = &Cell{Val: c.Val}
			}
		}
		out[i] = Frame{
			Closure:    f.Closure,
			IP:         f.IP,
			Base:       f.Base - baseStack,
			LocalsBase: f.LocalsBase - baseLocals,
			Cells:      ncells,
		}
	}
	return out
}

func cloneHandlers(src []HandlerFrame, baseFrame, baseStack int) []HandlerFrame {
	if len(src) == 0 {
		return nil
	}
	out := make([]HandlerFrame, len(src))
	for i, h := range src {
		out[i] = HandlerFrame{
			FrameIdx: h.FrameIdx - baseFrame,
			StackLen: h.StackLen - baseStack,
			Arms:     h.Arms,
			RetArm:   h.RetArm,
		}
	}
	return out
}

func (v *VM) tryPushListHelper(name string, argc int) bool {
	fnIdx := -1
	switch name {
	case "map":
		if argc == 2 && v.prog.ListMapFn >= 0 {
			fnIdx = v.prog.ListMapFn
		}
	case "filter":
		if argc == 2 && v.prog.ListFilterFn >= 0 {
			fnIdx = v.prog.ListFilterFn
		}
	case "fold":
		if argc == 3 && v.prog.ListFoldFn >= 0 {
			fnIdx = v.prog.ListFoldFn
		}
	}
	if fnIdx < 0 {
		return false
	}
	base := len(v.stack) - argc
	v.pushFrame(&Closure{Fn: v.prog.Fns[fnIdx]}, v.stack[base:])
	v.stack = v.stack[:base]
	return true
}

func (v *VM) defaultEffect(opName string, args []Value) (Value, error) {
	switch opName {
	case "IO.print":
		v.ioMu.Lock()
		fmt.Fprint(v.stdout, args[0].Display())
		v.ioMu.Unlock()
		return UnitVal(), nil
	case "IO.println":
		v.ioMu.Lock()
		fmt.Fprintln(v.stdout, args[0].Display())
		v.ioMu.Unlock()
		return UnitVal(), nil
	case "IO.read_line":
		v.ioMu.Lock()
		line, err := v.stdin.ReadString('\n')
		v.ioMu.Unlock()
		if err != nil && len(line) == 0 {
			return StrVal(""), nil
		}
		return StrVal(strings.TrimRight(line, "\r\n")), nil
	case "Fs.read_text":
		if v.sandbox {
			return CtorVal("Result.Err", StrVal("filesystem disabled in browser sandbox")), nil
		}
		data, err := os.ReadFile(args[0].Str)
		if err != nil {
			return CtorVal("Result.Err", StrVal(err.Error())), nil
		}
		return CtorVal("Result.Ok", StrVal(string(data))), nil
	case "Fs.write_text":
		if v.sandbox {
			return CtorVal("Result.Err", StrVal("filesystem disabled in browser sandbox")), nil
		}
		if err := os.WriteFile(args[0].Str, []byte(args[1].Str), 0644); err != nil {
			return CtorVal("Result.Err", StrVal(err.Error())), nil
		}
		return CtorVal("Result.Ok", UnitVal()), nil
	case "Fs.exists":
		if v.sandbox {
			return BoolVal(false), nil
		}
		_, err := os.Stat(args[0].Str)
		return BoolVal(err == nil), nil
	case "Clock.now_ms":
		return IntVal(time.Now().UnixMilli()), nil
	case "Clock.sleep_ms":
		if args[0].Int > 0 {
			time.Sleep(time.Duration(args[0].Int) * time.Millisecond)
		}
		return UnitVal(), nil
	case "Rand.int":
		n := args[0].Int
		if n <= 0 {
			return IntVal(0), nil
		}
		return IntVal(v.randSrc.Int63n(n)), nil
	case "Env.get":
		if v.sandbox {
			return CtorVal("Option.None"), nil
		}
		val, ok := os.LookupEnv(args[0].Str)
		if !ok {
			return CtorVal("Option.None"), nil
		}
		return CtorVal("Option.Some", StrVal(val)), nil
	case "Env.args":
		xs := make([]Value, len(v.args))
		for i, a := range v.args {
			xs[i] = StrVal(a)
		}
		return ListVal(xs), nil
	default:
		return UnitVal(), fmt.Errorf("unhandled effect operation '%s'", opName)
	}
}

func (v *VM) callMethod(recv Value, method string, args []Value) (Value, bool, error) {
	switch method {
	case "display", "to_string":
		if recv.Kind == KindCtor {
			if fnIdx, ok := v.prog.FnByName[recv.Ctor.Tag+"."+method]; ok {
				v.pushFrame(&Closure{Fn: v.prog.Fns[fnIdx]}, append([]Value{recv}, args...))
				return UnitVal(), true, nil
			}
		}
		return StrVal(recv.Display()), false, nil
	case "debug":
		return StrVal(recv.Debug()), false, nil
	}

	switch recv.Kind {
	case KindList:
		switch method {
		case "len":
			return IntVal(int64(len(recv.List))), false, nil
		case "is_empty":
			return BoolVal(len(recv.List) == 0), false, nil
		case "push":
			n := len(recv.List)
			if recv.listClaimed != nil && n < cap(recv.List) && recv.listClaimed.CompareAndSwap(int64(n), int64(n+1)) {
				next := recv.List[:n+1]
				next[n] = args[0]
				return Value{Kind: KindList, List: next, listClaimed: recv.listClaimed}, false, nil
			}
			newCap := n * 2
			if newCap < 8 {
				newCap = 8
			}
			out := make([]Value, n+1, newCap)
			copy(out, recv.List)
			out[n] = args[0]
			return ListValWithCap(out), false, nil
		case "pop":
			if len(recv.List) == 0 {
				return CtorVal("Option.None"), false, nil
			}
			return CtorVal("Option.Some", recv.List[len(recv.List)-1]), false, nil
		case "get":
			idx := int(args[0].Int)
			if idx < 0 || idx >= len(recv.List) {
				return CtorVal("Option.None"), false, nil
			}
			return CtorVal("Option.Some", recv.List[idx]), false, nil
		case "concat":
			out := make([]Value, 0, len(recv.List)+len(args[0].List))
			out = append(out, recv.List...)
			out = append(out, args[0].List...)
			return ListVal(out), false, nil
		case "slice":
			a, b := int(args[0].Int), int(args[1].Int)
			if a < 0 {
				a = 0
			}
			if b > len(recv.List) {
				b = len(recv.List)
			}
			if a > b {
				return ListVal(nil), false, nil
			}
			out := make([]Value, b-a)
			copy(out, recv.List[a:b])
			return ListVal(out), false, nil
		case "reverse":
			out := make([]Value, len(recv.List))
			for i := range recv.List {
				out[len(recv.List)-1-i] = recv.List[i]
			}
			return ListVal(out), false, nil
		case "join":
			sep := args[0].Str
			parts := make([]string, len(recv.List))
			for i, el := range recv.List {
				parts[i] = el.Display()
			}
			return StrVal(strings.Join(parts, sep)), false, nil
		case "contains":
			for _, el := range recv.List {
				if Equal(el, args[0]) {
					return BoolVal(true), false, nil
				}
			}
			return BoolVal(false), false, nil
		case "map":
			if v.prog.ListMapFn >= 0 && len(args) == 1 {
				v.pushFrame(&Closure{Fn: v.prog.Fns[v.prog.ListMapFn]}, []Value{recv, args[0]})
				return UnitVal(), true, nil
			}
			out := make([]Value, len(recv.List))
			for i, x := range recv.List {
				r, err := v.callValue(args[0], []Value{x})
				if err != nil {
					return UnitVal(), false, err
				}
				out[i] = r
			}
			return ListVal(out), false, nil
		case "filter":
			if v.prog.ListFilterFn >= 0 && len(args) == 1 {
				v.pushFrame(&Closure{Fn: v.prog.Fns[v.prog.ListFilterFn]}, []Value{recv, args[0]})
				return UnitVal(), true, nil
			}
			var out []Value
			for _, x := range recv.List {
				r, err := v.callValue(args[0], []Value{x})
				if err != nil {
					return UnitVal(), false, err
				}
				if r.Bool {
					out = append(out, x)
				}
			}
			return ListVal(out), false, nil
		case "fold":
			if v.prog.ListFoldFn >= 0 && len(args) == 2 {
				v.pushFrame(&Closure{Fn: v.prog.Fns[v.prog.ListFoldFn]}, []Value{recv, args[0], args[1]})
				return UnitVal(), true, nil
			}
			acc := args[0]
			for _, x := range recv.List {
				r, err := v.callValue(args[1], []Value{acc, x})
				if err != nil {
					return UnitVal(), false, err
				}
				acc = r
			}
			return acc, false, nil
		case "sum":
			var total int64
			for _, x := range recv.List {
				total += x.Int
			}
			return IntVal(total), false, nil
		}
	case KindMap:
		switch method {
		case "len":
			return IntVal(int64(len(recv.Map.Vals))), false, nil
		case "is_empty":
			return BoolVal(len(recv.Map.Vals) == 0), false, nil
		case "get":
			if val, ok := recv.Map.Vals[MapKey(args[0])]; ok {
				return CtorVal("Option.Some", val), false, nil
			}
			return CtorVal("Option.None"), false, nil
		case "insert":
			nm := recv.Map.Clone()
			mk := MapKey(args[0])
			if _, ok := nm.Vals[mk]; !ok {
				nm.Keys = append(nm.Keys, args[0])
			}
			nm.RawK[mk] = args[0]
			nm.Vals[mk] = args[1]
			return MapVal(nm), false, nil
		case "remove":
			nm := recv.Map.Clone()
			mk := MapKey(args[0])
			delete(nm.Vals, mk)
			delete(nm.RawK, mk)
			var nks []Value
			for _, k := range nm.Keys {
				if MapKey(k) != mk {
					nks = append(nks, k)
				}
			}
			nm.Keys = nks
			return MapVal(nm), false, nil
		case "contains":
			_, ok := recv.Map.Vals[MapKey(args[0])]
			return BoolVal(ok), false, nil
		case "keys":
			out := make([]Value, len(recv.Map.Keys))
			copy(out, recv.Map.Keys)
			return ListVal(out), false, nil
		case "values":
			out := make([]Value, 0, len(recv.Map.Keys))
			for _, k := range recv.Map.Keys {
				out = append(out, recv.Map.Vals[MapKey(k)])
			}
			return ListVal(out), false, nil
		}
	case KindString:
		switch method {
		case "len":
			return IntVal(int64(len(recv.Str))), false, nil
		case "is_empty":
			return BoolVal(len(recv.Str) == 0), false, nil
		case "char_at":
			idx := int(args[0].Int)
			if idx < 0 || idx >= len(recv.Str) {
				return StrVal(""), false, nil
			}
			return StrVal(recv.Str[idx : idx+1]), false, nil
		case "byte_at":
			idx := int(args[0].Int)
			if idx < 0 || idx >= len(recv.Str) {
				return IntVal(-1), false, nil
			}
			return IntVal(int64(recv.Str[idx])), false, nil
		case "slice":
			a, b := int(args[0].Int), int(args[1].Int)
			if a < 0 {
				a = 0
			}
			if b > len(recv.Str) {
				b = len(recv.Str)
			}
			if a > b {
				return StrVal(""), false, nil
			}
			return StrVal(recv.Str[a:b]), false, nil
		case "split":
			parts := strings.Split(recv.Str, args[0].Str)
			out := make([]Value, len(parts))
			for i, p := range parts {
				out[i] = StrVal(p)
			}
			return ListVal(out), false, nil
		case "trim":
			return StrVal(strings.TrimSpace(recv.Str)), false, nil
		case "lower":
			return StrVal(strings.ToLower(recv.Str)), false, nil
		case "upper":
			return StrVal(strings.ToUpper(recv.Str)), false, nil
		case "starts_with":
			return BoolVal(strings.HasPrefix(recv.Str, args[0].Str)), false, nil
		case "ends_with":
			return BoolVal(strings.HasSuffix(recv.Str, args[0].Str)), false, nil
		case "contains":
			return BoolVal(strings.Contains(recv.Str, args[0].Str)), false, nil
		case "replace":
			return StrVal(strings.ReplaceAll(recv.Str, args[0].Str, args[1].Str)), false, nil
		case "chars":
			runes := []rune(recv.Str)
			out := make([]Value, len(runes))
			for i, r := range runes {
				out[i] = StrVal(string(r))
			}
			return ListVal(out), false, nil
		case "to_int":
			n, err := strconv.ParseInt(strings.TrimSpace(recv.Str), 10, 64)
			if err != nil {
				return CtorVal("Result.Err", StrVal(err.Error())), false, nil
			}
			return CtorVal("Result.Ok", IntVal(n)), false, nil
		case "to_float":
			f, err := strconv.ParseFloat(strings.TrimSpace(recv.Str), 64)
			if err != nil {
				return CtorVal("Result.Err", StrVal(err.Error())), false, nil
			}
			return CtorVal("Result.Ok", FloatVal(f)), false, nil
		}
	case KindCtor:
		switch recv.Ctor.Tag {
		case "Option.Some":
			switch method {
			case "is_some":
				return BoolVal(true), false, nil
			case "is_none":
				return BoolVal(false), false, nil
			case "unwrap_or", "unwrap":
				return recv.Ctor.Fields[0], false, nil
			}
		case "Option.None":
			switch method {
			case "is_some":
				return BoolVal(false), false, nil
			case "is_none":
				return BoolVal(true), false, nil
			case "unwrap_or":
				return args[0], false, nil
			case "unwrap":
				return UnitVal(), false, fmt.Errorf("called unwrap() on None")
			}
		case "Result.Ok":
			switch method {
			case "is_ok":
				return BoolVal(true), false, nil
			case "is_err":
				return BoolVal(false), false, nil
			case "unwrap_or", "unwrap":
				return recv.Ctor.Fields[0], false, nil
			}
		case "Result.Err":
			switch method {
			case "is_ok":
				return BoolVal(false), false, nil
			case "is_err":
				return BoolVal(true), false, nil
			case "unwrap_or":
				return args[0], false, nil
			case "unwrap":
				return UnitVal(), false, fmt.Errorf("called unwrap() on Err(%s)", recv.Ctor.Fields[0].Debug())
			}
		}
		// User-defined impl method
		if fnIdx, ok := v.prog.FnByName[recv.Ctor.Tag+"."+method]; ok {
			v.pushFrame(&Closure{Fn: v.prog.Fns[fnIdx]}, append([]Value{recv}, args...))
			return UnitVal(), true, nil
		}
	case KindScope:
		if method == "spawn" {
			cl := args[0].Closure
			th := &TaskHandle{done: make(chan struct{})}
			recv.Scope.wg.Add(1)
			child := v.fork()
			go func() {
				defer recv.Scope.wg.Done()
				defer close(th.done)
				th.val, th.err = child.callClosure(cl, nil)
			}()
			return Value{Kind: KindTask, Task: th}, false, nil
		}
	case KindTask:
		if method == "join" {
			<-recv.Task.done
			return recv.Task.val, false, recv.Task.err
		}
	case KindChan:
		switch method {
		case "send":
			if err := recv.Chan.Send(args[0]); err != nil {
				return UnitVal(), false, err
			}
			return UnitVal(), false, nil
		case "recv":
			return recv.Chan.Recv(), false, nil
		case "try_recv":
			return recv.Chan.TryRecv(), false, nil
		case "close":
			recv.Chan.Close()
			return UnitVal(), false, nil
		}
	case KindInt:
		switch method {
		case "abs":
			if recv.Int < 0 {
				return IntVal(-recv.Int), false, nil
			}
			return recv, false, nil
		case "to_float":
			return FloatVal(float64(recv.Int)), false, nil
		}
	case KindFloat:
		if method == "to_int" {
			return IntVal(int64(recv.Float)), false, nil
		}
	}

	// UFCS fallback to global function `method(recv, args...)`
	v.globalMu.RLock()
	fn, ok := v.globals[method]
	v.globalMu.RUnlock()
	if ok {
		allArgs := append([]Value{recv}, args...)
		if fn.Kind == KindClosure {
			v.pushFrame(fn.Closure, allArgs)
			return UnitVal(), true, nil
		}
		res, err := v.callValue(fn, allArgs)
		return res, false, err
	}
	return UnitVal(), false, fmt.Errorf("type does not have method '%s'", method)
}

func (v *VM) getField(obj Value, name string) (Value, error) {
	if obj.Kind == KindCtor {
		meta := v.prog.Ctors[obj.Ctor.Tag]
		for i, f := range meta.Fields {
			if f == name && i < len(obj.Ctor.Fields) {
				return obj.Ctor.Fields[i], nil
			}
		}
		if name == "value" && len(obj.Ctor.Fields) == 1 {
			return obj.Ctor.Fields[0], nil
		}
		return UnitVal(), fmt.Errorf("type '%s' has no field '%s'", obj.Ctor.Tag, name)
	}
	if obj.Kind == KindTuple && len(name) == 1 && name[0] >= '0' && name[0] <= '9' {
		idx := int(name[0] - '0')
		if idx < len(obj.Tuple) {
			return obj.Tuple[idx], nil
		}
	}
	return UnitVal(), fmt.Errorf("value %s has no field '%s'", obj.Debug(), name)
}

func (v *VM) getIndex(obj, idx Value) (Value, error) {
	switch obj.Kind {
	case KindList:
		i := int(idx.Int)
		if i < 0 || i >= len(obj.List) {
			return UnitVal(), fmt.Errorf("list index %d out of bounds (len %d)", i, len(obj.List))
		}
		return obj.List[i], nil
	case KindString:
		i := int(idx.Int)
		if i < 0 || i >= len(obj.Str) {
			return UnitVal(), fmt.Errorf("string index %d out of bounds (len %d)", i, len(obj.Str))
		}
		return StrVal(obj.Str[i : i+1]), nil
	case KindMap:
		if val, ok := obj.Map.Vals[MapKey(idx)]; ok {
			return CtorVal("Option.Some", val), nil
		}
		return CtorVal("Option.None"), nil
	default:
		return UnitVal(), fmt.Errorf("cannot index value %s", obj.Debug())
	}
}

func valLen(val Value) (Value, error) {
	switch val.Kind {
	case KindList:
		return IntVal(int64(len(val.List))), nil
	case KindString:
		return IntVal(int64(len(val.Str))), nil
	case KindMap:
		return IntVal(int64(len(val.Map.Vals))), nil
	default:
		return UnitVal(), fmt.Errorf("len() unsupported on %s", val.Debug())
	}
}

func compareVals(a, b Value) int {
	switch a.Kind {
	case KindInt:
		if a.Int < b.Int {
			return -1
		}
		if a.Int > b.Int {
			return 1
		}
		return 0
	case KindFloat:
		if a.Float < b.Float {
			return -1
		}
		if a.Float > b.Float {
			return 1
		}
		return 0
	case KindString:
		return strings.Compare(a.Str, b.Str)
	case KindChar:
		if a.Char < b.Char {
			return -1
		}
		if a.Char > b.Char {
			return 1
		}
		return 0
	default:
		return 0
	}
}

func (v *VM) runtimeErr(frame *Frame, line int, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if frame != nil && frame.Closure != nil {
		return fmt.Errorf("%s\n  at %s (%s:%d)", msg, frame.Closure.Fn.Name, frame.Closure.Fn.FileName, line)
	}
	return fmt.Errorf("%s", msg)
}
