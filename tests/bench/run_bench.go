// Command run_bench compares Vela's bytecode VM against its GCC-compiled C99 native binary.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"vela/internal/bytecode"
	cgen "vela/internal/codegen/c"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/vm"
)

const benchSrc = `fn fib(n: Int) -> Int:
    if n <= 1: n
    else: fib(n - 1) + fib(n - 2)

fn main():
    let f = fib(28)
    let mut xs: List[Int] = []
    let mut i = 0
    while i < 5000:
        xs = xs.push(i)
        i += 1
    println("fib(28)={f}, list_len={xs.len()}")
`

func main() {
	tmpDir, err := os.MkdirTemp("", "vela_bench_*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "bench.vela")
	_ = os.WriteFile(srcPath, []byte(benchSrc), 0644)

	var bag diag.Bag
	prog := resolve.LoadFile(srcPath, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		fmt.Fprint(os.Stderr, bag.RenderAll(false))
		os.Exit(1)
	}

	// Benchmark VM
	bc := bytecode.Compile(prog, checked, true)
	var vmOut bytes.Buffer
	t0 := time.Now()
	if _, err := vm.New(bc, vm.Options{Stdout: &vmOut}).RunMain(); err != nil {
		panic(err)
	}
	vmDur := time.Since(t0)

	// Compile native --release
	binPath := filepath.Join(tmpDir, "bench_bin")
	if err := cgen.Build(prog, checked, cgen.BuildOptions{OutPath: binPath, Release: true}, &bag); err != nil {
		fmt.Fprint(os.Stderr, bag.RenderAll(false))
		panic(err)
	}
	var natOut bytes.Buffer
	t1 := time.Now()
	cmd := exec.Command(binPath)
	cmd.Stdout = &natOut
	if err := cmd.Run(); err != nil {
		panic(err)
	}
	natDur := time.Since(t1)

	fmt.Printf("Benchmark: fib(28) + 5,000 list pushes\n")
	fmt.Printf("  VM output:     %s", vmOut.String())
	fmt.Printf("  Native output: %s", natOut.String())
	fmt.Printf("  VM time:       %s\n", vmDur.Truncate(time.Millisecond))
	fmt.Printf("  Native (-O3):  %s\n", natDur.Truncate(time.Millisecond))
	if natDur > 0 {
		fmt.Printf("  Speedup:       %.1fx faster on native C99 backend!\n", float64(vmDur)/float64(natDur))
	}
}
