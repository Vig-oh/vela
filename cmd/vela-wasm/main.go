//go:build js && wasm

// Command vela-wasm exposes the Vela compiler, type/effect checker, formatter,
// disassembler, and bytecode VM to JavaScript for the browser playground.
package main

import (
	"bytes"
	"fmt"
	"strings"
	"syscall/js"
	"time"

	"vela/internal/bytecode"
	"vela/internal/diag"
	vfmt "vela/internal/fmt"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/types"
	"vela/internal/vm"
)

const version = "1.3.0"

func main() {
	js.Global().Set("velaVersion", js.ValueOf(version))
	js.Global().Set("velaRun", js.FuncOf(jsRun))
	js.Global().Set("velaCheck", js.FuncOf(jsCheck))
	js.Global().Set("velaTest", js.FuncOf(jsTest))
	js.Global().Set("velaFormat", js.FuncOf(jsFormat))
	js.Global().Set("velaDisasm", js.FuncOf(jsDisasm))
	if cb := js.Global().Get("onVelaReady"); cb.Type() == js.TypeFunction {
		cb.Invoke(version)
	}
	select {}
}

func compileSource(src string) (*resolve.Program, *typecheck.CheckResult, *diag.Bag) {
	var bag diag.Bag
	prog := resolve.LoadSource("playground.vela", src, &bag)
	if prog == nil || bag.HasErrors() {
		return prog, nil, &bag
	}
	checked := typecheck.Check(prog, &bag)
	return prog, checked, &bag
}

func collectEffects(checked *typecheck.CheckResult, entryID string) string {
	if checked == nil {
		return ""
	}
	var sb strings.Builder
	for _, fn := range checked.AllFns {
		if fn.ModID != entryID || strings.HasPrefix(fn.Name, "__") {
			continue
		}
		vis := "fn"
		if fn.Pub {
			vis = "pub fn"
		}
		sig := types.Pretty(fn.Scheme.Body)
		eff := ""
		if fn.Effects != nil {
			pruned := types.PruneRow(fn.Effects)
			if len(pruned.Effects) > 0 || pruned.Tail != nil {
				eff = " ! " + types.FormatRow(pruned)
			} else if fn.Pub {
				eff = "  // pure"
			}
		} else if fn.Pub {
			eff = "  // pure"
		}
		fmt.Fprintf(&sb, "%s %s: %s%s\n", vis, fn.Name, sig, eff)
	}
	return strings.TrimRight(sb.String(), "\n")
}

func resultObj(ok bool, stdout, diags, effects, disasm, errMsg string, elapsedMs float64) map[string]any {
	return map[string]any{
		"ok":        ok,
		"stdout":    stdout,
		"diags":     diags,
		"effects":   effects,
		"disasm":    disasm,
		"err":       errMsg,
		"elapsedMs": elapsedMs,
	}
}

func jsRun(_ js.Value, args []js.Value) any {
	if len(args) < 1 {
		return resultObj(false, "", "", "", "", "missing source string", 0)
	}
	src := args[0].String()
	t0 := time.Now()
	prog, checked, bag := compileSource(src)
	diagText := ""
	if len(bag.Items) > 0 {
		diagText = bag.RenderAll(false)
	}
	if prog == nil || bag.HasErrors() {
		return resultObj(false, "", diagText, "", "", "", float64(time.Since(t0).Microseconds())/1000.0)
	}
	effects := collectEffects(checked, prog.Entry.ID)
	bc := bytecode.Compile(prog, checked, false)
	var out bytes.Buffer
	m := vm.New(bc, vm.Options{
		Stdout:  &out,
		Stdin:   strings.NewReader(""),
		Sandbox: true,
	})
	if err := m.Init(); err != nil {
		return resultObj(false, out.String(), diagText, effects, "", err.Error(), float64(time.Since(t0).Microseconds())/1000.0)
	}
	if bc.MainFn < 0 {
		return resultObj(true, out.String(), diagText, effects, "", "", float64(time.Since(t0).Microseconds())/1000.0)
	}
	if _, err := m.RunMain(); err != nil {
		return resultObj(false, out.String(), diagText, effects, "", err.Error(), float64(time.Since(t0).Microseconds())/1000.0)
	}
	return resultObj(true, out.String(), diagText, effects, "", "", float64(time.Since(t0).Microseconds())/1000.0)
}

func jsCheck(_ js.Value, args []js.Value) any {
	if len(args) < 1 {
		return resultObj(false, "", "", "", "", "missing source string", 0)
	}
	src := args[0].String()
	t0 := time.Now()
	prog, checked, bag := compileSource(src)
	diagText := ""
	if len(bag.Items) > 0 {
		diagText = bag.RenderAll(false)
	}
	effects := ""
	if prog != nil && checked != nil {
		effects = collectEffects(checked, prog.Entry.ID)
	}
	ok := prog != nil && !bag.HasErrors()
	return resultObj(ok, "", diagText, effects, "", "", float64(time.Since(t0).Microseconds())/1000.0)
}

func jsTest(_ js.Value, args []js.Value) any {
	if len(args) < 1 {
		return resultObj(false, "", "", "", "", "missing source string", 0)
	}
	src := args[0].String()
	t0 := time.Now()
	prog, checked, bag := compileSource(src)
	diagText := ""
	if len(bag.Items) > 0 {
		diagText = bag.RenderAll(false)
	}
	if prog == nil || bag.HasErrors() {
		return resultObj(false, "", diagText, "", "", "", float64(time.Since(t0).Microseconds())/1000.0)
	}
	effects := collectEffects(checked, prog.Entry.ID)
	bc := bytecode.Compile(prog, checked, false)
	var out bytes.Buffer
	if len(bc.Tests) == 0 {
		return resultObj(true, "No inline `test \"...\"` blocks found in playground.vela.\n", diagText, effects, "", "", float64(time.Since(t0).Microseconds())/1000.0)
	}
	passed, failed := 0, 0
	for _, t := range bc.Tests {
		var testBuf bytes.Buffer
		m := vm.New(bc, vm.Options{
			Stdout:  &testBuf,
			Stdin:   strings.NewReader(""),
			Sandbox: true,
		})
		if err := m.RunTest(t); err != nil {
			failed++
			fmt.Fprintf(&out, "FAIL  %s\n      %s\n", t.Name, err.Error())
		} else {
			passed++
			fmt.Fprintf(&out, "PASS  %s\n", t.Name)
		}
	}
	fmt.Fprintf(&out, "\n%d passed, %d failed\n", passed, failed)
	return resultObj(failed == 0, out.String(), diagText, effects, "", "", float64(time.Since(t0).Microseconds())/1000.0)
}

func jsFormat(_ js.Value, args []js.Value) any {
	if len(args) < 1 {
		return map[string]any{"ok": false, "formatted": "", "diags": "", "err": "missing source string"}
	}
	formatted, bag := vfmt.Format("playground.vela", args[0].String())
	if bag != nil && bag.HasErrors() {
		return map[string]any{"ok": false, "formatted": "", "diags": bag.RenderAll(false), "err": ""}
	}
	return map[string]any{"ok": true, "formatted": formatted, "diags": "", "err": ""}
}

func jsDisasm(_ js.Value, args []js.Value) any {
	if len(args) < 1 {
		return resultObj(false, "", "", "", "", "missing source string", 0)
	}
	t0 := time.Now()
	prog, checked, bag := compileSource(args[0].String())
	diagText := ""
	if len(bag.Items) > 0 {
		diagText = bag.RenderAll(false)
	}
	if prog == nil || bag.HasErrors() {
		return resultObj(false, "", diagText, "", "", "", float64(time.Since(t0).Microseconds())/1000.0)
	}
	bc := bytecode.Compile(prog, checked, false)
	return resultObj(true, "", diagText, collectEffects(checked, prog.Entry.ID), bc.Disassemble(), "", float64(time.Since(t0).Microseconds())/1000.0)
}
