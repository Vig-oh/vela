// Package differential verifies that Vela's bytecode VM and C99 native backend
// produce byte-for-byte identical output and exit codes across core language features.
package differential

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"vela/internal/bytecode"
	cgen "vela/internal/codegen/c"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/vm"
)

func runBoth(t *testing.T, name, path string, sanitize bool) {
	t.Helper()
	var bag diag.Bag
	prog := resolve.LoadFile(path, &bag)
	if bag.HasErrors() {
		t.Fatalf("%s parse/resolve error:\n%s", name, bag.RenderAll(false))
	}
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("%s typecheck error:\n%s", name, bag.RenderAll(false))
	}

	// 1. Run on bytecode VM
	bc := bytecode.Compile(prog, checked, false)
	var vmOut bytes.Buffer
	engine := vm.New(bc, vm.Options{Stdout: &vmOut})
	if _, err := engine.RunMain(); err != nil {
		t.Fatalf("%s VM runtime error: %v", name, err)
	}

	// 2. Compile to C99 + GCC native binary and execute
	binPath := filepath.Join(t.TempDir(), name+"_bin")
	var cBag diag.Bag
	if err := cgen.Build(prog, checked, cgen.BuildOptions{OutPath: binPath, Sanitize: sanitize}, &cBag); err != nil {
		t.Fatalf("%s C99 build failed: %v\n%s", name, err, cBag.RenderAll(false))
	}
	cmd := exec.Command(binPath)
	var natOut bytes.Buffer
	var natErr bytes.Buffer
	cmd.Stdout = &natOut
	cmd.Stderr = &natErr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s native binary failed: %v\nstderr:\n%s", name, err, natErr.String())
	}

	if vmOut.String() != natOut.String() {
		t.Fatalf("%s output mismatch!\n--- VM ---\n%s\n--- NATIVE ---\n%s", name, vmOut.String(), natOut.String())
	}
	t.Logf("%s parity OK (%d bytes stdout)", name, len(vmOut.String()))
}

func TestDifferentialParity(t *testing.T) {
	root := filepath.Join("..", "..", "examples")
	cases := []struct {
		name string
		file string
	}{
		{"json_tool", "json_tool.vela"},
		{"todo_effects", "todo_effects.vela"},
		{"concurrent_wordfreq", "concurrent_wordfreq.vela"},
		{"contracts_bank", "contracts_bank.vela"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runBoth(t, tc.name, filepath.Join(root, tc.file), false)
		})
	}
}

func TestDifferentialInlineEffectsAndPipelines(t *testing.T) {
	src := `effect Ask:
    fn value() -> Int

effect Abort:
    fn stop(code: Int) -> Int

fn compute() -> Int ! Ask:
    let base = Ask.value()
    [1, 2, 3, 4] |> filter(x => x % 2 == 0) |> map(x => x * base) |> sum

fn guarded(x: Int) -> Int ! Abort:
    if x < 0:
        return Abort.stop(-1)
    x + 10

fn main():
    let total = handle compute():
        Ask.value() => resume(10)
    println("total={total}")
    let a = handle guarded(-5):
        Abort.stop(c) => c
    let b = handle guarded(7):
        Abort.stop(c) => c
    println("a={a}, b={b}")
`
	tmp := filepath.Join(t.TempDir(), "effects_parity.vela")
	if err := os.WriteFile(tmp, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	runBoth(t, "effects_parity", tmp, false)
}

func TestMultiShotRejectedCleanlyOnNative(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "backtrack_nqueens.vela")
	var bag diag.Bag
	prog := resolve.LoadFile(path, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected front-end errors:\n%s", bag.RenderAll(false))
	}
	var cBag diag.Bag
	_, err := cgen.EmitC(prog, checked, false, &cBag)
	if err == nil || !strings.Contains(cBag.RenderAll(false), "E0501") {
		t.Fatalf("expected E0501 multi-shot diagnostic on C99 target, got err=%v\n%s", err, cBag.RenderAll(false))
	}
}

func runBothInline(t *testing.T, name, src string) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), name+".vela")
	if err := os.WriteFile(tmp, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	runBoth(t, name, tmp, false)
}

func TestDifferentialAuditRegressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "unboxed_float",
			src: `fn add_f(a: Float, b: Float) -> Float:
    let c = a + b
    let d = if c > 2.0: c * 2.0 else: c
    d

fn main():
    println(add_f(1.5, 2.25))
`,
		},
		{
			name: "deep_handler_delegate",
			src: `effect Ask:
    fn get() -> Int

fn use_ask() -> Int ! Ask:
    Ask.get() + 1

fn main():
    let out = handle (handle use_ask():
        Ask.get() => resume(Ask.get() * 10)
    ):
        Ask.get() => resume(4)
    println(out)
`,
		},
		{
			name: "impl_method",
			src: `type Bag:
    n: Int

impl Bag:
    fn len(self) -> Int = self.n + 100

fn main():
    let b = Bag(n: 5)
    println(b.len())
`,
		},
		{
			name: "return_in_handle",
			src: `effect Ask:
    fn get() -> Int

fn f() -> Int:
    let x = handle (return 99):
        Ask.get() => resume(1)
    x + 1

fn main():
    println(f())
`,
		},
		{
			name: "closed_channel_recv",
			src: `fn main():
    let ch = chan_new()
    ch.send(7)
    ch.close()
    ch.close()
    println(ch.recv())
    println(ch.recv())
`,
		},
		{
			name: "mapkey_tuple_collision",
			src: `fn main():
    let mut m: Map[(String, String), Int] = {}
    m = m.insert(("a,b", "c"), 1)
    m = m.insert(("a", "b,c"), 2)
    println(m.get(("a,b", "c")))
    println(m.get(("a", "b,c")))
`,
		},
		{
			name: "nan_eq",
			src: `fn main():
    let nan = 0.0 / 0.0
    println(nan == nan)
`,
		},
		{
			name: "json_bad_num",
			src: `fn main():
    println(parse_int("42abc").is_err())
    println(parse_float("1.2.3").is_err())
    println(parse_int(" 42 ").unwrap())
`,
		},
		{
			name: "utf8_chars",
			src: `fn main():
    let s = "čćđšž"
    println(s.chars().len())
    println(char_code("č"))
    println(from_char_code(269))
`,
		},
		{
			name: "result_ok_format",
			src: `fn main():
    let ok: Result[Int, String] = Ok(42)
    println(ok)
    let opt: Option[Int] = Some(7)
    println(opt)
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runBothInline(t, tc.name, tc.src)
		})
	}
}

func TestInt64MinDivFailsCleanlyBothBackends(t *testing.T) {
	src := `fn div(a: Int, b: Int) -> Int = a / b

fn main():
    let m = -9223372036854775807 - 1
    println(div(m, -1))
`
	tmp := filepath.Join(t.TempDir(), "int64_min_div.vela")
	if err := os.WriteFile(tmp, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	var bag diag.Bag
	prog := resolve.LoadFile(tmp, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected front-end errors:\n%s", bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)
	engine := vm.New(bc, vm.Options{})
	if _, err := engine.RunMain(); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("expected VM integer overflow error, got %v", err)
	}

	binPath := filepath.Join(t.TempDir(), "int64_min_div_bin")
	var cBag diag.Bag
	if err := cgen.Build(prog, checked, cgen.BuildOptions{OutPath: binPath}, &cBag); err != nil {
		t.Fatalf("C99 build failed: %v\n%s", err, cBag.RenderAll(false))
	}
	out, err := exec.Command(binPath).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "overflow") {
		t.Fatalf("expected native integer overflow panic, got err=%v out=%s", err, string(out))
	}
}
