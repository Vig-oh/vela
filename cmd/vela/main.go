// Command vela is the unified CLI for the Vela programming language toolchain:
// run, check, build, fmt, test, doc, repl, disasm, and lsp.
package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vela/internal/bytecode"
	"vela/internal/cache"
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

const version = "1.3.0"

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
	case "cache":
		cmdCache(args)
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
  run <file.vela> [--no-cache] [-- <args>]   Compile to bytecode and run on the Vela VM
  check <file|dir...> [--no-cache]           Parse, type-check, effect-check, and verify exhaustiveness
  build <file.vela> [options]                Compile to standalone native binary via C99 + GCC
        -o <path>                            Output binary path
        --release                            Strip contracts and optimize with -O3
        --sanitize                           Enable AddressSanitizer + UBSan
        --emit-c <path>                      Save generated C99 source
        --no-cache                           Disable runtime and native binary cache
  cache <stats|clear|prune> [options]        Inspect, clear, or prune the incremental cache
        prune [--max-mb N] [--dry-run]       Evict oldest entries down to 85% of max MB
  fmt <file|dir...> [--check]                Format Vela files canonically (preserves comments)
  test [path...] [--filter str] [--no-cache] Run inline test "..." blocks in parallel
  doc <file.vela> [--html]                   Generate Markdown or standalone HTML API docs
  repl                                       Start interactive Vela REPL
  disasm <file.vela>                         Print compiled bytecode disassembly
  lsp                                        Run Language Server Protocol over stdio
  version                                    Print Vela version`)
}

func openCache(noCache bool) *cache.Store {
	if noCache {
		return nil
	}
	store, err := cache.Open("")
	if err != nil {
		if os.Getenv("VELA_CACHE_DIR") != "" {
			fmt.Fprintf(os.Stderr, "warning: cache disabled: %v\n", err)
		}
		return nil
	}
	return store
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
	noCache := false
	file := ""
	var progArgs []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			progArgs = args[i+1:]
			break
		}
		if args[i] == "--no-cache" {
			noCache = true
			continue
		}
		if file == "" {
			file = args[i]
		} else {
			progArgs = append(progArgs, args[i])
		}
	}
	if file == "" {
		fmt.Fprintln(os.Stderr, "usage: vela run <file.vela> [--no-cache] [-- args...]")
		os.Exit(1)
	}

	var bag diag.Bag
	prog := resolve.LoadFile(file, &bag)
	if prog == nil || bag.HasErrors() {
		if len(bag.Items) > 0 {
			fmt.Fprint(os.Stderr, bag.RenderAll(color))
		}
		os.Exit(1)
	}

	store := openCache(noCache)
	var bc *bytecode.Program
	if store != nil {
		progHash := cache.ProgramSourceHash(cache.CompilerID(version), prog)
		if cached, ok := store.LoadBytecode(progHash); ok {
			bc = cached
		} else {
			checked := typecheck.Check(prog, &bag)
			if len(bag.Items) > 0 {
				fmt.Fprint(os.Stderr, bag.RenderAll(color))
			}
			if bag.HasErrors() {
				os.Exit(1)
			}
			bc = bytecode.Compile(prog, checked, false)
			if len(bag.Items) == 0 {
				if store.SaveBytecode(progHash, bc) == nil {
					store.MaybePrune()
				}
			}
		}
	} else {
		checked := typecheck.Check(prog, &bag)
		if len(bag.Items) > 0 {
			fmt.Fprint(os.Stderr, bag.RenderAll(color))
		}
		if bag.HasErrors() {
			os.Exit(1)
		}
		bc = bytecode.Compile(prog, checked, false)
	}

	engine := vm.New(bc, vm.Options{Args: progArgs})
	if _, err := engine.RunMain(); err != nil {
		fmt.Fprintf(os.Stderr, "runtime error: %v\n", err)
		os.Exit(1)
	}
}

func cmdCheck(args []string, color bool) {
	noCache := false
	var paths []string
	for _, a := range args {
		if a == "--no-cache" {
			noCache = true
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

	store := openCache(noCache)
	compID := ""
	checkedSet := map[string]bool{}
	if store != nil {
		compID = cache.CompilerID(version)
		for _, f := range files {
			if abs, err := filepath.Abs(f); err == nil {
				checkedSet[filepath.Clean(abs)] = true
			}
		}
	}

	failed := false
	cachedCount := 0
	wroteCache := false
	for _, f := range files {
		var bag diag.Bag
		prog := resolve.LoadFile(f, &bag)
		if prog == nil || bag.HasErrors() {
			if len(bag.Items) > 0 {
				fmt.Fprint(os.Stderr, bag.RenderAll(color))
			}
			failed = true
			continue
		}

		if store != nil {
			fullKey := cache.ProgramSourceHash(compID, prog)
			entry, hit := store.LoadCheck(fullKey)
			if !hit && allLocalDepsInSet(prog, checkedSet) {
				entry, hit = store.LoadCheck(cache.ProgramCheckKey(compID, prog))
			}
			if hit && entry.OK {
				warns := entry.Warnings
				if color && len(entry.WarningsColor) > 0 {
					warns = entry.WarningsColor
				}
				for _, w := range warns {
					fmt.Fprint(os.Stderr, w)
				}
				cachedCount++
				continue
			}

			typecheck.Check(prog, &bag)
			if len(bag.Items) > 0 {
				fmt.Fprint(os.Stderr, bag.RenderAll(color))
			}
			if bag.HasErrors() {
				failed = true
				continue
			}
			ce := cache.CheckEntry{OK: true, CreatedAt: time.Now().Unix()}
			if len(bag.Items) > 0 {
				ce.Warnings = []string{bag.RenderAll(false)}
				ce.WarningsColor = []string{bag.RenderAll(true)}
			}
			if store.SaveCheck(fullKey, ce) == nil {
				wroteCache = true
			}
			// Only store under the interface-hashed key when there are no diagnostics so
			// warnings from dependency private bodies cannot become stale on replay.
			if len(bag.Items) == 0 {
				if store.SaveCheck(cache.ProgramCheckKey(compID, prog), ce) == nil {
					wroteCache = true
				}
			}
			continue
		}

		typecheck.Check(prog, &bag)
		if len(bag.Items) > 0 {
			fmt.Fprint(os.Stderr, bag.RenderAll(color))
		}
		if bag.HasErrors() {
			failed = true
		}
	}
	if store != nil && wroteCache {
		store.MaybePrune()
	}
	if failed {
		os.Exit(1)
	}
	if cachedCount > 0 {
		fmt.Printf("checked %d file(s): ok (%d cached)\n", len(files), cachedCount)
	} else {
		fmt.Printf("checked %d file(s): ok\n", len(files))
	}
}

// allLocalDepsInSet reports whether every non-std dependency module of prog is
// also being checked in the current `vela check` batch, making interface-keyed
// skipping sound even if a private function body in a dependency has a type error.
func allLocalDepsInSet(prog *resolve.Program, checkedSet map[string]bool) bool {
	if prog == nil || prog.Entry == nil {
		return false
	}
	for _, m := range prog.Modules {
		if m == nil || m.IsStd || m.ID == prog.Entry.ID {
			continue
		}
		if !checkedSet[filepath.Clean(m.ID)] {
			return false
		}
	}
	return true
}

func cmdBuild(args []string, color bool) {
	file := ""
	var opts cgen.BuildOptions
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-o":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "error: -o requires a path argument")
				os.Exit(1)
			}
			i++
			opts.OutPath = args[i]
		case "--release":
			opts.Release = true
		case "--sanitize":
			opts.Sanitize = true
		case "--emit-c":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "error: --emit-c requires a path argument")
				os.Exit(1)
			}
			i++
			opts.KeepC = args[i]
		case "--no-cache":
			opts.NoCache = true
		default:
			if file == "" {
				file = args[i]
			} else {
				fmt.Fprintf(os.Stderr, "unexpected argument %q\n", args[i])
				os.Exit(1)
			}
		}
	}
	if file == "" {
		fmt.Fprintln(os.Stderr, "usage: vela build <file.vela> [-o out] [--release] [--sanitize] [--emit-c path] [--no-cache]")
		os.Exit(1)
	}
	if !opts.NoCache && os.Getenv("VELA_CACHE_DIR") != "" {
		if openCache(false) == nil {
			opts.NoCache = true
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

func cmdCache(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: vela cache <stats|clear|prune [--max-mb N] [--dry-run]>")
		os.Exit(1)
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "stats":
		store, err := cache.OpenReadOnly("")
		if err != nil {
			fmt.Fprintf(os.Stderr, "cache error: %v\n", err)
			os.Exit(1)
		}
		st, err := store.Stats()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cache stats error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("cache dir: %s\n", st.Root)
		for _, cat := range []string{"check", "test", "bc", "rt", "native"} {
			cs := st.Categories[cat]
			fmt.Printf("  %-8s %6d file(s)  %s\n", cat+":", cs.Files, formatBytes(cs.Bytes))
		}
		fmt.Printf("total:     %6d file(s)  %s\n", st.TotalFiles, formatBytes(st.TotalBytes))
	case "clear":
		store, err := cache.Open("")
		if err != nil {
			fmt.Fprintf(os.Stderr, "cache error: %v\n", err)
			os.Exit(1)
		}
		before, _ := store.Stats()
		if err := store.Clear(); err != nil {
			fmt.Fprintf(os.Stderr, "cache clear error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("cleared %d file(s) (%s) from %s\n", before.TotalFiles, formatBytes(before.TotalBytes), store.Root())
	case "prune":
		maxMB := int64(cache.DefaultMaxMB)
		maxSet := false
		dryRun := false
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--dry-run":
				dryRun = true
			case a == "--max-mb":
				if i+1 >= len(rest) {
					fmt.Fprintln(os.Stderr, "error: --max-mb requires an integer value")
					os.Exit(1)
				}
				i++
				n, err := strconv.ParseInt(rest[i], 10, 64)
				if err != nil || n < 0 {
					fmt.Fprintf(os.Stderr, "error: invalid --max-mb value %q\n", rest[i])
					os.Exit(1)
				}
				maxMB = n
				maxSet = true
			case strings.HasPrefix(a, "--max-mb="):
				raw := strings.TrimPrefix(a, "--max-mb=")
				n, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || n < 0 {
					fmt.Fprintf(os.Stderr, "error: invalid --max-mb value %q\n", raw)
					os.Exit(1)
				}
				maxMB = n
				maxSet = true
			default:
				fmt.Fprintf(os.Stderr, "unknown prune option %q\n", a)
				os.Exit(1)
			}
		}
		var (
			store *cache.Store
			err   error
		)
		if dryRun {
			store, err = cache.OpenReadOnly("")
		} else {
			store, err = cache.Open("")
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "cache error: %v\n", err)
			os.Exit(1)
		}
		var maxBytes int64
		if !maxSet {
			if envMax, ok := cache.MaxBytesFromEnv(); ok {
				maxMB = envMax / (1024 * 1024)
				maxBytes = envMax
			} else {
				maxBytes = maxMB * 1024 * 1024
			}
		} else if maxMB > math.MaxInt64/(1024*1024) {
			maxBytes = math.MaxInt64
		} else {
			maxBytes = maxMB * 1024 * 1024
		}
		res, err := store.Prune(maxBytes, dryRun)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cache prune error: %v\n", err)
			os.Exit(1)
		}
		if dryRun {
			fmt.Printf("dry-run: would remove %d file(s) (%s); %s -> %s (limit %d MB, target %s)\n",
				res.RemovedFiles, formatBytes(res.RemovedBytes), formatBytes(res.TotalBefore), formatBytes(res.TotalAfter), maxMB, formatBytes(res.TargetBytes))
		} else {
			fmt.Printf("pruned %d file(s) (%s); %s -> %s (limit %d MB, target %s)\n",
				res.RemovedFiles, formatBytes(res.RemovedBytes), formatBytes(res.TotalBefore), formatBytes(res.TotalAfter), maxMB, formatBytes(res.TargetBytes))
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown cache subcommand %q (expected stats, clear, or prune)\n", sub)
		os.Exit(1)
	}
}

func formatBytes(b int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.2f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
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
	file   string
	name   string
	err    error
	out    string
	dur    time.Duration
	cached bool
}

func cmdTest(args []string, color bool) {
	filter := ""
	noCache := false
	var paths []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--filter" && i+1 < len(args) {
			i++
			filter = args[i]
		} else if strings.HasPrefix(args[i], "--filter=") {
			filter = strings.TrimPrefix(args[i], "--filter=")
		} else if args[i] == "--no-cache" {
			noCache = true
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

	store := openCache(noCache)
	compID := ""
	if store != nil {
		compID = cache.CompilerID(version)
	}

	type testJob struct {
		idx     int
		file    string
		testKey string
		bc      *bytecode.Program
		entry   bytecode.TestEntry
	}
	var results []testResult
	var jobs []testJob
	var wroteCache atomic.Bool
	for _, f := range files {
		var bag diag.Bag
		prog := resolve.LoadFile(f, &bag)
		if prog == nil || bag.HasErrors() {
			if len(bag.Items) > 0 {
				fmt.Fprint(os.Stderr, bag.RenderAll(color))
			}
			os.Exit(1)
		}

		progHash := ""
		var bc *bytecode.Program
		if store != nil {
			progHash = cache.ProgramSourceHash(compID, prog)
			if cachedBC, ok := store.LoadBytecode(progHash); ok {
				bc = cachedBC
			}
		}
		if bc == nil {
			checked := typecheck.Check(prog, &bag)
			if len(bag.Items) > 0 {
				fmt.Fprint(os.Stderr, bag.RenderAll(color))
			}
			if bag.HasErrors() {
				os.Exit(1)
			}
			bc = bytecode.Compile(prog, checked, false)
			if store != nil && len(bag.Items) == 0 {
				if store.SaveBytecode(progHash, bc) == nil {
					wroteCache.Store(true)
				}
			}
		}

		abs, _ := filepath.Abs(f)
		absClean := filepath.Clean(abs)
		// Skip test-result caching for duplicate test names within the same file so
		// a passing test cannot shadow a failing test that shares the same name.
		nameCount := map[string]int{}
		for _, tc := range bc.Tests {
			tcAbs, _ := filepath.Abs(tc.File)
			if filepath.Clean(tcAbs) != absClean {
				continue
			}
			nameCount[tc.Name]++
		}
		for _, tc := range bc.Tests {
			// Only run tests declared in the target file itself (not imported std/prelude tests twice).
			tcAbs, _ := filepath.Abs(tc.File)
			if filepath.Clean(tcAbs) != absClean {
				continue
			}
			if filter != "" && !strings.Contains(tc.Name, filter) {
				continue
			}
			idx := len(results)
			tKey := ""
			if store != nil && nameCount[tc.Name] == 1 {
				tKey = cache.TestKey(progHash, absClean, tc.Name)
				if entry, ok := store.LoadTest(tKey); ok && entry.Passed {
					results = append(results, testResult{
						file:   f,
						name:   tc.Name,
						out:    entry.Output,
						dur:    time.Duration(entry.DurationNS),
						cached: true,
					})
					continue
				}
			}
			results = append(results, testResult{file: f, name: tc.Name})
			jobs = append(jobs, testJob{idx: idx, file: f, testKey: tKey, bc: bc, entry: tc})
		}
	}

	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Add(1)
		go func(j testJob) {
			defer wg.Done()
			start := time.Now()
			var buf bytes.Buffer
			engine := vm.New(j.bc, vm.Options{Stdout: &buf})
			err := engine.RunTest(j.entry)
			dur := time.Since(start)
			out := buf.String()
			results[j.idx] = testResult{file: j.file, name: j.entry.Name, err: err, out: out, dur: dur}
			if err == nil && store != nil && j.testKey != "" {
				if store.SaveTest(j.testKey, cache.TestCacheEntry{
					Passed:     true,
					Output:     out,
					DurationNS: dur.Nanoseconds(),
					CreatedAt:  time.Now().Unix(),
				}) == nil {
					wroteCache.Store(true)
				}
			}
		}(job)
	}
	wg.Wait()
	if store != nil && wroteCache.Load() {
		store.MaybePrune()
	}

	passed, failed := 0, 0
	for _, r := range results {
		if r.err == nil {
			passed++
			if r.cached {
				fmt.Printf("  ok   %s :: %s (cached)\n", r.file, r.name)
			} else {
				fmt.Printf("  ok   %s :: %s (%s)\n", r.file, r.name, r.dur.Truncate(time.Millisecond))
			}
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
