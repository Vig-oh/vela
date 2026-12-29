// Command vela is the unified CLI for the Vela programming language toolchain:
// run, check, build, fmt, test, doc, repl, disasm, and lsp.
package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"vela/internal/bytecode"
	cgen "vela/internal/codegen/c"
	"vela/internal/diag"
	"vela/internal/docgen"
	vfmt "vela/internal/fmt"
	"vela/internal/lsp"
	"vela/internal/repl"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/vm"
)

const version = "1.2.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	color := diag.UseColor()

	switch cmd {
	case "run":
		cmdRun(args, color)
	case "check":
		cmdCheck(args, color)
	case "build":
		cmdBuild(args, color)
	case "fmt":
		cmdFmt(args, color)
	case "test":
		cmdTest(args, color)
	case "doc":
		cmdDoc(args, color)
	case "repl":
		if err := repl.Run(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "repl error: %v\n", err)
			os.Exit(1)
		}
	case "disasm":
		cmdDisasm(args, color)
	case "lsp":
		if err := lsp.Run(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "lsp error: %v\n", err)
			os.Exit(1)
		}
	case "version", "--version", "-v":
		fmt.Printf("vela %s\n", version)
	case "help", "--help", "-h":
		printUsage()
	default:
		// Convenience: `vela file.vela` acts like `vela run file.vela`.
		if strings.HasSuffix(cmd, ".vela") {
			cmdRun(os.Args[1:], color)
			return
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`Vela — clarity as prose, guarantees by the compiler

Usage:
  vela <command> [arguments]

Commands:
  run <file.vela> [-- <args>]   Compile to bytecode and run on the Vela VM
  check <file|dir...>           Parse, type-check, effect-check, and verify exhaustiveness
  build <file.vela> [options]   Compile to standalone native binary via C99 + GCC
        -o <path>               Output binary path
        --release               Strip contracts and optimize with -O3
        --sanitize              Enable AddressSanitizer + UBSan
        --emit-c <path>         Save generated C99 source
  fmt <file|dir...> [--check]   Format Vela files canonically (preserves comments)
  test [path...] [--filter str] Run inline test "..." blocks in parallel
  doc <file.vela> [--html]      Generate Markdown or standalone HTML API docs
  repl                          Start interactive Vela REPL
  disasm <file.vela>            Print compiled bytecode disassembly
  lsp                           Run Language Server Protocol over stdio
  version                       Print Vela version`)
}

func loadAndCheck(path string, color bool) (*resolve.Program, *typecheck.CheckResult, bool) {
	var bag diag.Bag
	prog := resolve.LoadFile(path, &bag)
	var checked *typecheck.CheckResult
	if prog != nil && !bag.HasErrors() {
		checked = typecheck.Check(prog, &bag)
	}
	if len(bag.Items) > 0 {
		fmt.Fprint(os.Stderr, bag.RenderAll(color))
	}
	return prog, checked, !bag.HasErrors()
}

func cmdRun(args []string, color bool) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: vela run <file.vela> [-- args...]")
		os.Exit(1)
	}
	file := args[0]
	var progArgs []string
	for i := 1; i < len(args); i++ {
		if args[i] == "--" {
			progArgs = args[i+1:]
			break
		}
		progArgs = append(progArgs, args[i])
	}
	prog, checked, ok := loadAndCheck(file, color)
	if !ok {
		os.Exit(1)
	}
	bc := bytecode.Compile(prog, checked, false)
	engine := vm.New(bc, vm.Options{Args: progArgs})
	if _, err := engine.RunMain(); err != nil {
		fmt.Fprintf(os.Stderr, "runtime error: %v\n", err)
		os.Exit(1)
	}
}

func cmdCheck(args []string, color bool) {
	if len(args) == 0 {
		args = []string{"."}
	}
	files, err := collectVelaFiles(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	failed := false
	for _, f := range files {
		if _, _, ok := loadAndCheck(f, color); !ok {
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Printf("checked %d file(s): ok\n", len(files))
}

func cmdBuild(args []string, color bool) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: vela build <file.vela> [-o out] [--release] [--sanitize] [--emit-c path]")
		os.Exit(1)
	}
	file := args[0]
	var opts cgen.BuildOptions
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "-o":
			if i+1 < len(args) {
				i++
				opts.OutPath = args[i]
			}
		case "--release":
			opts.Release = true
		case "--sanitize":
			opts.Sanitize = true
		case "--emit-c":
			if i+1 < len(args) {
				i++
				opts.KeepC = args[i]
			}
		}
	}
	prog, checked, ok := loadAndCheck(file, color)
	if !ok {
		os.Exit(1)
	}
	var bag diag.Bag
	if err := cgen.Build(prog, checked, opts, &bag); err != nil {
		if len(bag.Items) > 0 {
			fmt.Fprint(os.Stderr, bag.RenderAll(color))
		} else {
			fmt.Fprintf(os.Stderr, "build error: %v\n", err)
		}
		os.Exit(1)
	}
	outName := opts.OutPath
	if outName == "" {
		outName = strings.TrimSuffix(filepath.Base(file), ".vela")
	}
	fmt.Printf("built native binary: %s\n", outName)
}

func cmdFmt(args []string, color bool) {
	checkOnly := false
	var paths []string
	for _, a := range args {
		if a == "--check" {
			checkOnly = true
		} else {
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	files, err := collectVelaFiles(paths)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	dirty := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error reading %s: %v\n", f, err)
			os.Exit(1)
		}
		formatted, bag := vfmt.Format(f, string(raw))
		if bag.HasErrors() {
			fmt.Fprint(os.Stderr, bag.RenderAll(color))
			os.Exit(1)
		}
		if formatted != string(raw) {
			dirty++
			if checkOnly {
				fmt.Fprintf(os.Stderr, "would reformat: %s\n", f)
			} else {
				if err := os.WriteFile(f, []byte(formatted), 0644); err != nil {
					fmt.Fprintf(os.Stderr, "error writing %s: %v\n", f, err)
					os.Exit(1)
				}
				fmt.Printf("formatted: %s\n", f)
			}
		}
	}
	if checkOnly && dirty > 0 {
		os.Exit(1)
	}
}

type testResult struct {
	file string
	name string
	err  error
	out  string
	dur  time.Duration
}

func cmdTest(args []string, color bool) {
	filter := ""
	var paths []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--filter" && i+1 < len(args) {
			i++
			filter = args[i]
		} else {
			paths = append(paths, args[i])
		}
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	files, err := collectVelaFiles(paths)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	type testJob struct {
		file  string
		bc    *bytecode.Program
		entry bytecode.TestEntry
	}
	var jobs []testJob
	for _, f := range files {
		prog, checked, ok := loadAndCheck(f, color)
		if !ok {
			os.Exit(1)
		}
		bc := bytecode.Compile(prog, checked, false)
		for _, tc := range bc.Tests {
			// Only run tests declared in the target file itself (not imported std/prelude tests twice).
			abs, _ := filepath.Abs(f)
			tcAbs, _ := filepath.Abs(tc.File)
			if filepath.Clean(tcAbs) != filepath.Clean(abs) {
				continue
			}
			if filter != "" && !strings.Contains(tc.Name, filter) {
				continue
			}
			jobs = append(jobs, testJob{file: f, bc: bc, entry: tc})
		}
	}

	results := make([]testResult, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Add(1)
		go func(idx int, j testJob) {
			defer wg.Done()
			start := time.Now()
			var buf bytes.Buffer
			engine := vm.New(j.bc, vm.Options{Stdout: &buf})
			err := engine.RunTest(j.entry)
			results[idx] = testResult{file: j.file, name: j.entry.Name, err: err, out: buf.String(), dur: time.Since(start)}
		}(i, job)
	}
	wg.Wait()

	passed, failed := 0, 0
	for _, r := range results {
		if r.err == nil {
			passed++
			fmt.Printf("  ok   %s :: %s (%s)\n", r.file, r.name, r.dur.Truncate(time.Millisecond))
		} else {
			failed++
			fmt.Printf("  FAIL %s :: %s\n       %v\n", r.file, r.name, r.err)
			if r.out != "" {
				fmt.Printf("       output:\n%s\n", r.out)
			}
		}
	}
	fmt.Printf("\ntest summary: %d passed, %d failed (out of %d)\n", passed, failed, len(results))
	if failed > 0 {
		os.Exit(1)
	}
}

func cmdDoc(args []string, color bool) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: vela doc <file.vela> [--html]")
		os.Exit(1)
	}
	file := args[0]
	asHTML := false
	for _, a := range args[1:] {
		if a == "--html" {
			asHTML = true
		}
	}
	out, bag := docgen.GenerateFromFile(file, asHTML)
	if bag.HasErrors() {
		fmt.Fprint(os.Stderr, bag.RenderAll(color))
		os.Exit(1)
	}
	fmt.Print(out)
}

func cmdDisasm(args []string, color bool) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: vela disasm <file.vela>")
		os.Exit(1)
	}
	prog, checked, ok := loadAndCheck(args[0], color)
	if !ok {
		os.Exit(1)
	}
	bc := bytecode.Compile(prog, checked, false)
	fmt.Print(bc.Disassemble())
}

func collectVelaFiles(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			out = append(out, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(path, ".vela") {
				out = append(out, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
