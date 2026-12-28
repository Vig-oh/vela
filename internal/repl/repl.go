// Package repl provides Vela's interactive REPL with persistent definitions,
// :type, :effects, :ast, :disasm, and :load commands.
package repl

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"vela/internal/bytecode"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/types"
	"vela/internal/vm"
)

// Run starts an interactive Vela REPL loop reading from in and writing to out.
func Run(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	var decls []string
	var bindings []string
	color := diag.UseColor()

	fmt.Fprintln(out, "Vela 1.0 REPL — type :help for commands, :quit to exit")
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
			decls = append(decls, string(data))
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

		src := buildREPLSource(decls, bindings, input, isDecl, isLet)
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
			bindings = append(bindings, input)
			continue
		}

		engine := vm.New(bc, vm.Options{Stdout: out})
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

func startsDecl(s string) bool {
	for _, kw := range []string{"fn ", "pub fn ", "type ", "pub type ", "effect ", "pub effect ", "trait ", "impl ", "import "} {
		if strings.HasPrefix(s, kw) {
			return true
		}
	}
	return false
}

func buildREPLSource(decls, bindings []string, input string, isDecl, isLet bool) string {
	var sb strings.Builder
	for _, d := range decls {
		sb.WriteString(d + "\n\n")
	}
	if isDecl {
		sb.WriteString(input + "\n")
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
