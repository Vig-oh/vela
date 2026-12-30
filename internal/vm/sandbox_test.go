package vm_test

import (
	"bytes"
	"strings"
	"testing"

	"vela/internal/bytecode"
	"vela/internal/diag"
	"vela/internal/resolve"
	"vela/internal/typecheck"
	"vela/internal/vm"
)

func TestSandboxBlocksHostFsAndEnv(t *testing.T) {
	t.Setenv("VELA_SANDBOX_SECRET", "should_not_leak")
	src := `import std/fs.{exists, read_text, write_text}
import std/env.{get}

fn main() ! {Fs, Env, IO}:
    let has = exists("/etc/hosts")
    println("exists={has}")
    match read_text("/etc/hosts"):
        Ok(_): println("read=LEAKED")
        Err(e): println("read=BLOCKED:{e}")
    match write_text("/tmp/vela_sandbox_should_not_exist", "x"):
        Ok(_): println("write=LEAKED")
        Err(e): println("write=BLOCKED:{e}")
    match get("VELA_SANDBOX_SECRET"):
        Some(_): println("env=LEAKED")
        None: println("env=BLOCKED")
`
	var bag diag.Bag
	prog := resolve.LoadSource("sandbox_test.vela", src, &bag)
	checked := typecheck.Check(prog, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected typecheck errors:\n%s", bag.RenderAll(false))
	}
	bc := bytecode.Compile(prog, checked, false)
	var out bytes.Buffer
	m := vm.New(bc, vm.Options{Stdout: &out, Stdin: strings.NewReader(""), Sandbox: true})
	if err := m.Init(); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if _, err := m.RunMain(); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	got := out.String()
	for _, want := range []string{"exists=false", "read=BLOCKED:", "write=BLOCKED:", "env=BLOCKED"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in sandbox output, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "LEAKED") {
		t.Fatalf("sandbox leaked host resource:\n%s", got)
	}
}
