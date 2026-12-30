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

func phase2ACases() []struct {
	name string
	src  string
} {
	return []struct {
		name string
		src  string
	}{
		{
			name: "list_push_int_aliasing",
			src: `fn sum_len(xs: List[Int]) -> Int:
    xs.len() * 10 + (xs.get(0) ?? 0)

fn main():
    let mut xs: List[Int] = []
    for i in 0..20:
        xs = xs.push(i)
    xs = xs.push(xs.len())
    xs = xs.push(sum_len(xs))
    let snap = xs
    xs = xs.push(999)
    println("xs_len={xs.len()}, snap_len={snap.len()}")
    println("xs_last={xs.get(xs.len() - 1) ?? -1}")
    println("snap_last={snap.get(snap.len() - 1) ?? -1}")
    println("xs_20={xs.get(20) ?? -1}, xs_21={xs.get(21) ?? -1}")
`,
		},
		{
			name: "list_push_non_int_and_generic",
			src: `fn push_twice[T](init: List[T], a: T, b: T) -> List[T]:
    let mut xs = init
    xs = xs.push(a)
    xs = xs.push(b)
    xs

fn main():
    let mut ss: List[String] = []
    ss = ss.push("one")
    ss = ss.push(to_string(ss.len()))
    let snap = ss
    ss = ss.push("three")
    println("ss={ss.len()}:{ss.join(",")}")
    println("snap={snap.len()}:{snap.join(",")}")
    let gs = push_twice([], 10, 20)
    println("gs={gs.len()}:{gs.get(0) ?? -1},{gs.get(1) ?? -1}")
    let gs2 = push_twice(["x"], "y", "z")
    println("gs2={gs2.join("-")}")
`,
		},
		{
			name: "map_insert_remove_aliasing",
			src: `fn next_val(m: Map[Int, Int]) -> Int:
    m.len() * 100

fn main():
    let mut m: Map[Int, Int] = {}
    for i in 0..32:
        m = m.insert(i, i * 2)
    m = m.insert(m.len(), next_val(m))
    m = m.insert(2, 222)
    let snap = m
    m = m.insert(100, 1000)
    m = m.remove(0)
    m = m.remove(1)
    m = m.remove(m.len())
    m = m.remove(9999)
    m = m.insert(0, 42)
    println("m_len={m.len()}, snap_len={snap.len()}")
    println("m_0={m.get(0) ?? -1}, snap_0={snap.get(0) ?? -1}")
    println("m_1={m.get(1) ?? -1}, snap_1={snap.get(1) ?? -1}")
    println("m_2={m.get(2) ?? -1}, m_32={m.get(32) ?? -1}")
    println("m_100={m.get(100) ?? -1}, snap_100={snap.get(100) ?? -1}")
`,
		},
		{
			name: "map_string_keys_tombstones",
			src: `fn main():
    let mut m: Map[String, Int] = {}
    for i in 0..25:
        m = m.insert("k{i}", i)
    for i in 0..20:
        m = m.remove("k{i}")
    m = m.remove("missing")
    m = m.insert("k5", 500)
    m = m.insert("čćđ", 77)
    println("len={m.len()}, k5={m.get("k5") ?? -1}, k24={m.get("k24") ?? -1}, utf={m.get("čćđ") ?? -1}, k0={m.get("k0") ?? -1}")
`,
		},
		{
			name: "str_concat_bytes_nul_utf8",
			src: `fn dump_bytes(label: String, s: String):
    let mut out = "{label}:len={s.len()}:bytes="
    for i in 0..s.len():
        if i > 0:
            out += ","
        out += to_string(s.byte_at(i))
    println(out)

fn main():
    let mut s = ""
    s = s + ""
    s += ""
    s = s + "a\0b"
    s += "čćđšž"
    s = s + "\0\x07\x7f??(???(??/end"
    s += "\u{1f600}"
    let snap = s
    s = s + "!"
    dump_bytes("snap", snap)
    dump_bytes("s", s)
    let expected = "a\0bčćđšž\0\x07\x7f??(???(??/end\u{1f600}"
    println("eq={snap == expected}, chars={snap.chars().len()}, neq={s == snap}")
`,
		},
		{
			name: "custom_impl_push_insert_remove",
			src: `type Acc:
    total: Int

impl Acc:
    fn push(self, x: Int) -> Acc = Acc(total: self.total + x)
    fn insert(self, k: Int, v: Int) -> Acc = Acc(total: self.total + k * 10 + v)
    fn remove(self, k: Int) -> Acc = Acc(total: self.total - k)

fn main():
    let mut a = Acc(total: 1)
    a = a.push(5)
    a = a.insert(2, 3)
    a = a.remove(4)
    println("acc={a.total}")
`,
		},
		{
			name: "fbip_self_concat_and_mutate_recv",
			src: `fn main():
    let mut xs: List[Int] = [1, 2, 3]
    xs = xs.concat(xs)
    println("lc={xs.join(",")}")

    let mut xs2: List[Int] = [1, 2]
    xs2 = xs2.push(if true:
        xs2 = [10, 20, 30]
        99
    else:
        0
    )
    println("pm={xs2.join(",")}")

    let mut xs3: List[Int] = [1, 2]
    xs3 = xs3.concat(if true:
        xs3 = [10, 20, 30]
        [99]
    else:
        []
    )
    println("cm={xs3.join(",")}")

    let mut m: Map[Int, Int] = {1: 10}
    m = m.insert(if true:
        m = {2: 20}
        3
    else:
        0
    , if true:
        m = m.insert(4, 40)
        30
    else:
        0
    )
    println("mi={m.len()}:{m.get(1) ?? -1},{m.get(2) ?? -1},{m.get(3) ?? -1},{m.get(4) ?? -1}")

    let mut m2: Map[Int, Int] = {1: 10, 2: 20}
    m2 = m2.remove(if true:
        m2 = {2: 200, 3: 300}
        2
    else:
        0
    )
    println("mr={m2.len()}:{m2.get(1) ?? -1},{m2.get(2) ?? -1},{m2.get(3) ?? -1}")

    let mut s = "ab"
    s = s + s
    s += s
    println("ss={s}")

    let mut s2 = "hello"
    s2 = s2 + (if true:
        s2 = "world"
        "!"
    else:
        ""
    )
    let mut s3 = "hello"
    s3 += (if true:
        s3 = "world"
        "!"
    else:
        ""
    )
    let mut x = 10
    x += (if true:
        x = 100
        5
    else:
        0
    )
    println("sm={s2},{s3},{x}")
`,
		},
		{
			name: "str_concat_trigraph_octal_high_bytes",
			src: `fn dump(label: String, s: String):
    let mut out = "{label}:{s.len()}:"
    for i in 0..s.len():
        if i > 0:
            out += ","
        out += to_string(s.byte_at(i))
    println(out)

fn main():
    let mut s = ""
    s = s + "\\??("
    s += "\x000\x007\x009"
    s = s + "??=??/??'??(??)??!??<??>??-"
    s += "a\0b\x7f\x01\x80\xff"
    dump("esc", s)
`,
		},
	}
}

func TestDifferentialPhase2AFastPaths(t *testing.T) {
	for _, tc := range phase2ACases() {
		t.Run(tc.name, func(t *testing.T) {
			runBothInline(t, tc.name, tc.src)
		})
	}
}

func emitCFromSrc(t *testing.T, name, src string) string {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), name+".vela")
	if err := os.WriteFile(tmp, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	var bag diag.Bag
	prog := resolve.LoadFile(tmp, &bag)
	if bag.HasErrors() {
		t.Fatalf("%s parse/resolve error:\n%s", name, bag.RenderAll(false))
	}
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("%s typecheck error:\n%s", name, bag.RenderAll(false))
	}
	var cBag diag.Bag
	cSrc, err := cgen.EmitC(prog, checked, false, &cBag)
	if err != nil {
		t.Fatalf("%s EmitC failed: %v\n%s", name, err, cBag.RenderAll(false))
	}
	return cSrc
}

func TestEmitCPhase2AFastPaths(t *testing.T) {
	cList := emitCFromSrc(t, "fast_list", `fn push_gen[T](init: List[T], x: T) -> List[T]:
    let mut xs = init
    xs = xs.push(x)
    xs

fn main():
    let mut ints: List[Int] = []
    ints = ints.push(1)
    ints = ints.push(ints.len())
    let mut strs: List[String] = []
    strs = strs.push("a")
    let _ = push_gen([], 1)
    println("{ints.len()},{strs.len()}")
`)
	if !strings.Contains(cList, "vela_list_push_int_own(") {
		t.Fatalf("expected vela_list_push_int_own in generated C")
	}
	if !strings.Contains(cList, "vela_list_push_own(") {
		t.Fatalf("expected vela_list_push_own in generated C")
	}

	cMap := emitCFromSrc(t, "fast_map", `fn main():
    let mut m: Map[Int, Int] = {}
    m = m.insert(1, 2)
    m = m.remove(1)
    println(m.len())
`)
	if !strings.Contains(cMap, "vela_map_insert_own(") || !strings.Contains(cMap, "vela_map_remove_own(") {
		t.Fatalf("expected vela_map_insert_own and vela_map_remove_own in generated C")
	}

	cStr := emitCFromSrc(t, "fast_str", `fn main():
    let mut s = ""
    s = s + "a\0č"
    s += "b"
    println(s.len())
`)
	if strings.Count(cStr, "vela_concat_bytes_own(") < 2 {
		t.Fatalf("expected at least 2 vela_concat_bytes_own calls in generated C")
	}
	if !strings.Contains(cStr, `(size_t)4`) {
		t.Fatalf("expected exact UTF-8 byte length (size_t)4 for \"a\\0č\" in generated C")
	}

	cCustom := emitCFromSrc(t, "custom_impl", `type Acc:
    total: Int

impl Acc:
    fn push(self, x: Int) -> Acc = Acc(total: self.total + x)
    fn insert(self, k: Int, v: Int) -> Acc = Acc(total: self.total + k + v)
    fn remove(self, k: Int) -> Acc = Acc(total: self.total - k)

fn main():
    let mut a = Acc(total: 0)
    a = a.push(1)
    a = a.insert(2, 3)
    a = a.remove(1)
    println(a.total)
`)
	for _, bad := range []string{"vela_list_push_int_own(", "vela_list_push_own(", "vela_map_insert_own(", "vela_map_remove_own("} {
		if strings.Contains(cCustom, bad) {
			t.Fatalf("custom impl method unexpectedly lowered to %s", bad)
		}
	}
}
