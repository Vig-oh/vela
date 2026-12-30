// Package repl provides Vela's interactive REPL with persistent definitions,
// :type, :effects, :ast, :disasm, and :load commands.
package repl

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"vela/internal/ast"
	"vela/internal/bytecode"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/types"
	"vela/internal/vm"
)

type savedLet struct {
	name    string
	typeStr string
}

// Run starts an interactive Vela REPL loop reading from in and writing to out.
func Run(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	var decls []string
	var bindings []string
	var savedLets []savedLet
	preloaded := map[string]vm.Value{}
	color := diag.UseColor()

	fmt.Fprintln(out, "Vela 1.3.0 REPL — type :help for commands, :quit to exit")
	for {
		fmt.Fprint(out, "vela> ")
		if !scanner.Scan() {
			fmt.Fprintln(out)
			return scanner.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if line == ":quit" || line == ":q" || line == ":exit" {
			return nil
		}
		if line == ":help" {
			fmt.Fprintln(out, "Commands:")
			fmt.Fprintln(out, "  :type <expr>     show inferred type")
			fmt.Fprintln(out, "  :effects <expr>  show inferred effect row")
			fmt.Fprintln(out, "  :disasm <expr>   print compiled bytecode")
			fmt.Fprintln(out, "  :load <file>     load declarations from a .vela file")
			fmt.Fprintln(out, "  :reset           clear session bindings")
			fmt.Fprintln(out, "  :quit            exit REPL")
			continue
		}
		if line == ":reset" {
			decls = nil
			bindings = nil
			savedLets = nil
			preloaded = map[string]vm.Value{}
			fmt.Fprintln(out, "session cleared")
			continue
		}
		if strings.HasPrefix(line, ":load ") {
			path := strings.TrimSpace(strings.TrimPrefix(line, ":load "))
			data, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintf(out, "error: %v\n", err)
				continue
			}
			candDecls := append(append([]string(nil), decls...), string(data))
			candSrc := buildREPLSource(candDecls, savedLets, bindings, "", true, false)
			var bag diag.Bag
			prog := resolve.LoadSource("<repl>", candSrc, &bag)
			if !bag.HasErrors() && prog != nil {
				_ = typecheck.Check(prog, &bag)
			}
			if bag.HasErrors() {
				fmt.Fprint(out, bag.RenderAll(color))
				continue
			}
			decls = candDecls
			fmt.Fprintf(out, "loaded %s\n", path)
			continue
		}

		mode := "eval"
		input := line
		switch {
		case strings.HasPrefix(line, ":type ") || strings.HasPrefix(line, ":t "):
			mode = "type"
			input = strings.TrimSpace(strings.SplitN(line, " ", 2)[1])
		case strings.HasPrefix(line, ":effects ") || strings.HasPrefix(line, ":e "):
			mode = "effects"
			input = strings.TrimSpace(strings.SplitN(line, " ", 2)[1])
		case strings.HasPrefix(line, ":disasm "):
			mode = "disasm"
			input = strings.TrimSpace(strings.SplitN(line, " ", 2)[1])
		}

		// Multi-line block input when line ends with ':'
		if strings.HasSuffix(input, ":") {
			var buf strings.Builder
			buf.WriteString(input + "\n")
			for {
				fmt.Fprint(out, " ...> ")
				if !scanner.Scan() {
					break
				}
				sub := scanner.Text()
				if strings.TrimSpace(sub) == "" {
					break
				}
				buf.WriteString(sub + "\n")
			}
			input = strings.TrimRight(buf.String(), "\n")
		}

		// Top-level declaration?
		isDecl := mode == "eval" && startsDecl(input)
		isLet := mode == "eval" && strings.HasPrefix(input, "let ")

		src := buildREPLSource(decls, savedLets, bindings, input, isDecl, isLet)
		var bag diag.Bag
		prog := resolve.LoadSource("<repl>", src, &bag)
		if bag.HasErrors() {
			fmt.Fprint(out, bag.RenderAll(color))
			continue
		}
		checked := typecheck.Check(prog, &bag)
		if bag.HasErrors() {
			fmt.Fprint(out, bag.RenderAll(color))
			continue
		}

		if mode == "type" || mode == "effects" {
			if info, ok := checked.Functions["<repl>.__vela_repl_eval"]; ok {
				if fnTy, ok := info.Scheme.Body.(*types.Fn); ok {
					if mode == "type" {
						fmt.Fprintf(out, "%s\n", types.Pretty(fnTy.Ret))
					} else {
						fmt.Fprintf(out, "%s\n", types.FormatRow(fnTy.Effects))
					}
					continue
				}
			}
		}

		bc := bytecode.Compile(prog, checked, false)
		if mode == "disasm" {
			fmt.Fprint(out, bc.Disassemble())
			continue
		}
		if isDecl {
			decls = append(decls, input)
			continue
		}
		if isLet {
			if ls := lastEvalLetStmt(prog.Entry.AST); ls != nil && !ls.Mut {
				if vp, ok := ls.Pat.(*ast.VarPat); ok && vp.Name != "_" {
					tyStr := types.Pretty(types.Prune(checked.ExprTypes[ls.Value]))
					if tyStr != "" && !strings.Contains(tyStr, "?") && !strings.Contains(tyStr, "fn(") {
						evalSrc := buildREPLSource(decls, savedLets, bindings, input+"\n"+vp.Name, false, false)
						var eBag diag.Bag
						eProg := resolve.LoadSource("<repl>", evalSrc, &eBag)
						if !eBag.HasErrors() && eProg != nil {
							eChecked := typecheck.Check(eProg, &eBag)
							if !eBag.HasErrors() {
								eBC := bytecode.Compile(eProg, eChecked, false)
								engine := vm.New(eBC, vm.Options{Stdout: out, Preloaded: preloaded})
								val, err := engine.RunMain()
								if err != nil {
									fmt.Fprintf(out, "runtime error: %v\n", err)
									continue
								}
								preloaded[vp.Name] = val
								replaced := false
								for i := range savedLets {
									if savedLets[i].name == vp.Name {
										savedLets[i].typeStr = tyStr
										replaced = true
										break
									}
								}
								if !replaced {
									savedLets = append(savedLets, savedLet{name: vp.Name, typeStr: tyStr})
								}
								continue
							}
						}
					}
				}
			}
			bindings = append(bindings, input)
			continue
		}

		engine := vm.New(bc, vm.Options{Stdout: out, Preloaded: preloaded})
		res, err := engine.RunMain()
		if err != nil {
			fmt.Fprintf(out, "runtime error: %v\n", err)
			continue
		}
		if res.Kind != vm.KindUnit {
			fmt.Fprintln(out, res.Debug())
		}
	}
}

func lastEvalLetStmt(file *ast.File) *ast.LetStmt {
	if file == nil {
		return nil
	}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FnDecl); ok && fn.Name == "__vela_repl_eval" {
			if blk, ok := fn.Body.(*ast.BlockExpr); ok {
				for i := len(blk.Stmts) - 1; i >= 0; i-- {
					if ls, ok := blk.Stmts[i].(*ast.LetStmt); ok {
						return ls
					}
				}
			}
		}
	}
	return nil
}

func startsDecl(s string) bool {
	for _, kw := range []string{"fn ", "pub fn ", "type ", "pub type ", "effect ", "pub effect ", "trait ", "pub trait ", "impl ", "import ", "pub let ", "@"} {
		if strings.HasPrefix(s, kw) {
			return true
		}
	}
	return false
}

func buildREPLSource(decls []string, savedLets []savedLet, bindings []string, input string, isDecl, isLet bool) string {
	var sb strings.Builder
	for _, d := range decls {
		sb.WriteString(d + "\n\n")
	}
	for _, sl := range savedLets {
		fmt.Fprintf(&sb, "let %s: %s = todo(\"repl\")\n", sl.name, sl.typeStr)
	}
	if len(savedLets) > 0 {
		sb.WriteByte('\n')
	}
	if isDecl {
		if input != "" {
			sb.WriteString(input + "\n")
		}
		return sb.String()
	}
	sb.WriteString("fn __vela_repl_eval():\n")
	for _, b := range bindings {
		for _, ln := range strings.Split(b, "\n") {
			sb.WriteString("    " + ln + "\n")
		}
	}
	if isLet {
		for _, ln := range strings.Split(input, "\n") {
			sb.WriteString("    " + ln + "\n")
		}
		sb.WriteString("    ()\n")
	} else {
		for _, ln := range strings.Split(input, "\n") {
			sb.WriteString("    " + ln + "\n")
		}
	}
	sb.WriteString("\nfn main():\n    __vela_repl_eval()\n")
	return sb.String()
}
