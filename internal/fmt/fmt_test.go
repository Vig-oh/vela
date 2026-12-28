package fmt

import (
	"io/fs"
	"strings"
	"testing"

	"vela/std"
)

func TestFmtIdempotentOnStdlib(t *testing.T) {
	entries, err := fs.ReadDir(std.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".vela") {
			continue
		}
		data, err := fs.ReadFile(std.FS, ent.Name())
		if err != nil {
			t.Fatal(err)
		}
		first, bag1 := Format(ent.Name(), string(data))
		if bag1.HasErrors() {
			t.Fatalf("%s parse error:\n%s", ent.Name(), bag1.RenderAll(false))
		}
		second, bag2 := Format(ent.Name(), first)
		if bag2.HasErrors() {
			t.Fatalf("%s formatted output failed re-parse:\n%s\noutput:\n%s", ent.Name(), bag2.RenderAll(false), first)
		}
		if first != second {
			t.Errorf("%s formatter is not idempotent!\n--- FIRST ---\n%s\n--- SECOND ---\n%s", ent.Name(), first, second)
		}
	}
}
