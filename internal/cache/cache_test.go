package cache

import (
	"bytes"
	"encoding/gob"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"vela/internal/bytecode"
	"vela/internal/diag"
	"vela/internal/parser"
	"vela/internal/resolve"
	"vela/internal/span"
)

func parseModuleForTest(t *testing.T, id, name, src string, imports map[string]string) *resolve.Module {
	t.Helper()
	var bag diag.Bag
	sf := span.NewFile(name, src)
	parsed := parser.Parse(sf, &bag)
	if bag.HasErrors() {
		t.Fatalf("unexpected parse errors in %s: %s", id, bag.RenderAll(false))
	}
	if imports == nil {
		imports = map[string]string{}
	}
	return &resolve.Module{
		ID:      id,
		Name:    name,
		File:    sf,
		AST:     parsed,
		Imports: imports,
	}
}

func TestCacheRoundTripCheckTestBytecode(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if want := filepath.Join(dir, "v1", "f1"); s.Root() != want {
		t.Fatalf("Root() = %q, want %q", s.Root(), want)
	}

	// Check entry round-trip; non-OK must not persist.
	ckKey := ContentHash("check-1")
	if err := s.SaveCheck(ckKey, CheckEntry{OK: false, Warnings: []string{"nope"}}); err != nil {
		t.Fatalf("SaveCheck(false) err: %v", err)
	}
	if _, ok := s.LoadCheck(ckKey); ok {
		t.Fatalf("expected non-OK check entry to miss")
	}
	wantCheck := CheckEntry{OK: true, Warnings: []string{"warn plain"}, WarningsColor: []string{"warn color"}, CreatedAt: 123}
	if err := s.SaveCheck(ckKey, wantCheck); err != nil {
		t.Fatalf("SaveCheck err: %v", err)
	}
	gotCheck, ok := s.LoadCheck(ckKey)
	if !ok || !gotCheck.OK || len(gotCheck.Warnings) != 1 || gotCheck.Warnings[0] != "warn plain" {
		t.Fatalf("LoadCheck mismatch: ok=%v got=%+v", ok, gotCheck)
	}

	// Test entry round-trip; failed test must not persist.
	tKey := TestKey(ckKey, "/tmp/foo.vela", "adds")
	if err := s.SaveTest(tKey, TestCacheEntry{Passed: false, Output: "boom"}); err != nil {
		t.Fatalf("SaveTest(false) err: %v", err)
	}
	if _, ok := s.LoadTest(tKey); ok {
		t.Fatalf("expected failing test entry to miss")
	}
	wantTest := TestCacheEntry{Passed: true, Output: "hello", DurationNS: 4200, CreatedAt: 456}
	if err := s.SaveTest(tKey, wantTest); err != nil {
		t.Fatalf("SaveTest err: %v", err)
	}
	gotTest, ok := s.LoadTest(tKey)
	if !ok || !gotTest.Passed || gotTest.Output != "hello" || gotTest.DurationNS != 4200 {
		t.Fatalf("LoadTest mismatch: ok=%v got=%+v", ok, gotTest)
	}

	// Bytecode round-trip.
	bcKey := ContentHash("bc-1")
	origBC := &bytecode.Program{
		Consts:   []bytecode.Const{{Kind: bytecode.ConstInt, Int: 99}, {Kind: bytecode.ConstString, Str: "hi"}},
		ConstIdx: map[string]int{"hi": 1},
		Fns: []*bytecode.Function{
			{Name: "main", Arity: 0, NumLocals: 2, Code: []bytecode.Instr{{Op: bytecode.OpConst, A: 0, Line: 1}}, FileName: "a.vela"},
		},
		FnByName:     map[string]int{"main": 0},
		Ctors:        map[string]bytecode.CtorMeta{"Some": {Tag: "Option.Some", TypeName: "Option", Fields: []string{"0"}}},
		Effects:      map[string]bool{"IO": true},
		Globals:      []string{"g"},
		Tests:        []bytecode.TestEntry{{Name: "t", File: "a.vela", FnIdx: 0}},
		MainFn:       0,
		ListMapFn:    -1,
		ListFilterFn: -1,
		ListFoldFn:   -1,
	}
	if err := s.SaveBytecode(bcKey, origBC); err != nil {
		t.Fatalf("SaveBytecode err: %v", err)
	}
	gotBC, ok := s.LoadBytecode(bcKey)
	if !ok || gotBC.MainFn != 0 || len(gotBC.Fns) != 1 || gotBC.Fns[0].Name != "main" || gotBC.Consts[0].Int != 99 {
		t.Fatalf("LoadBytecode mismatch: ok=%v got=%+v", ok, gotBC)
	}

	// Runtime object and native binary round-trips.
	srcObj := filepath.Join(t.TempDir(), "rt.o")
	if err := os.WriteFile(srcObj, []byte("fake-object-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	rtKey := RuntimeKey("gcc 13.2", "-std=c99 -O2")
	savedRT, err := s.SaveRuntimeObj(rtKey, srcObj)
	if err != nil {
		t.Fatalf("SaveRuntimeObj err: %v", err)
	}
	loadedRT, ok := s.LoadRuntimeObj(rtKey)
	if !ok || loadedRT != savedRT {
		t.Fatalf("LoadRuntimeObj mismatch: ok=%v got=%q want=%q", ok, loadedRT, savedRT)
	}

	srcBin := filepath.Join(t.TempDir(), "app.bin")
	if err := os.WriteFile(srcBin, []byte("fake-bin-bytes"), 0755); err != nil {
		t.Fatal(err)
	}
	natKey := NativeBuildKey("int main(){}", rtKey, "-std=c99 -O2")
	if err := s.SaveNativeBin(natKey, srcBin); err != nil {
		t.Fatalf("SaveNativeBin err: %v", err)
	}
	dstBin := filepath.Join(t.TempDir(), "out.bin")
	if !s.LoadNativeBin(natKey, dstBin) {
		t.Fatalf("expected LoadNativeBin hit")
	}
	gotBin, err := os.ReadFile(dstBin)
	if err != nil || !bytes.Equal(gotBin, []byte("fake-bin-bytes")) {
		t.Fatalf("LoadNativeBin content mismatch: err=%v got=%q", err, gotBin)
	}
	info, err := os.Stat(dstBin)
	if err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("expected executable mode on restored binary, got %v err=%v", info.Mode(), err)
	}
	// Mutating restored binary must not mutate cached copy (copy, not hardlink).
	if err := os.WriteFile(dstBin, []byte("corrupted"), 0755); err != nil {
		t.Fatal(err)
	}
	dstBin2 := filepath.Join(t.TempDir(), "out2.bin")
	if !s.LoadNativeBin(natKey, dstBin2) {
		t.Fatalf("expected second LoadNativeBin hit")
	}
	gotBin2, err := os.ReadFile(dstBin2)
	if err != nil || !bytes.Equal(gotBin2, []byte("fake-bin-bytes")) {
		t.Fatalf("cached native binary was mutated through dstBin: got=%q", gotBin2)
	}

	st, err := s.Stats()
	if err != nil {
		t.Fatalf("Stats err: %v", err)
	}
	if st.TotalFiles != 5 {
		t.Fatalf("TotalFiles = %d, want 5 (cats=%+v)", st.TotalFiles, st.Categories)
	}
	if err := s.Clear(); err != nil {
		t.Fatalf("Clear err: %v", err)
	}
	stAfter, err := s.Stats()
	if err != nil {
		t.Fatalf("Stats after Clear err: %v", err)
	}
	if stAfter.TotalFiles != 0 || stAfter.TotalBytes != 0 {
		t.Fatalf("expected empty cache after Clear, got %+v", stAfter)
	}
}

func TestInterfaceHashIgnoresPrivateBodyChange(t *testing.T) {
	baseSrc := `
/// doc comment v1
pub fn add(a: Int, b: Int) -> Int:
    helper(a) + b

fn helper(x: Int) -> Int:
    x + 1

pub type Point:
    x: Int
    y: Int

pub let answer: Int = 42

test "ok":
    assert(true)
`
	privateEditedSrc := `
/// doc comment v2 (should be ignored)
pub fn add(a: Int, b: Int) -> Int:
    // completely different body
    let z = helper(a)
    z + b + 0

fn helper(x: Int) -> Int:
    let y = x * 2
    y + 100

fn extra_private(x: Int) -> Int:
    x - 5

pub type Point:
    x: Int
    y: Int

pub let answer: Int = 999

test "different test":
    assert(1 == 1)
`
	pubSigEditedSrc := `
pub fn add(a: Int, b: Float) -> Float:
    helper(a)

fn helper(x: Int) -> Int:
    x + 1

pub type Point:
    x: Int
    y: Int

pub let answer: Int = 42
`
	pubEffEditedSrc := `
pub fn add(a: Int, b: Int) -> Int ! IO:
    helper(a) + b

fn helper(x: Int) -> Int:
    x + 1

pub type Point:
    x: Int
    y: Int

pub let answer: Int = 42
`
	pubTypeEditedSrc := `
pub fn add(a: Int, b: Int) -> Int:
    helper(a) + b

fn helper(x: Int) -> Int:
    x + 1

pub type Point:
    x: Int
    y: Float

pub let answer: Int = 42
`
	mBase := parseModuleForTest(t, "/tmp/lib.vela", "lib", baseSrc, nil)
	mPriv := parseModuleForTest(t, "/tmp/lib.vela", "lib", privateEditedSrc, nil)
	mSig := parseModuleForTest(t, "/tmp/lib.vela", "lib", pubSigEditedSrc, nil)
	mEff := parseModuleForTest(t, "/tmp/lib.vela", "lib", pubEffEditedSrc, nil)
	mType := parseModuleForTest(t, "/tmp/lib.vela", "lib", pubTypeEditedSrc, nil)

	hBase := ModuleInterfaceHash(mBase, nil)
	hPriv := ModuleInterfaceHash(mPriv, nil)
	if hBase != hPriv {
		t.Fatalf("expected private body/comment/test edit to preserve interface hash: %s != %s", hBase, hPriv)
	}
	if hBase == ModuleInterfaceHash(mSig, nil) {
		t.Fatalf("expected pub fn signature edit to change interface hash")
	}
	if hBase == ModuleInterfaceHash(mEff, nil) {
		t.Fatalf("expected pub fn effect row edit to change interface hash")
	}
	if hBase == ModuleInterfaceHash(mType, nil) {
		t.Fatalf("expected pub type field edit to change interface hash")
	}

	// Dependency interface hash propagation.
	mWithDep := parseModuleForTest(t, "/tmp/mid.vela", "mid", baseSrc, map[string]string{"dep": "/tmp/dep.vela"})
	if ModuleInterfaceHash(mWithDep, map[string]string{"/tmp/dep.vela": "aaa"}) ==
		ModuleInterfaceHash(mWithDep, map[string]string{"/tmp/dep.vela": "bbb"}) {
		t.Fatalf("expected dep interface hash change to change module interface hash")
	}

	// Unannotated pub fn body change MUST invalidate interface hash (return type is inferred).
	unann1 := parseModuleForTest(t, "/tmp/u.vela", "u", "pub fn f(x: Int):\n    x + 1\n", nil)
	unann2 := parseModuleForTest(t, "/tmp/u.vela", "u", "pub fn f(x: Int):\n    \"str\"\n", nil)
	if ModuleInterfaceHash(unann1, nil) == ModuleInterfaceHash(unann2, nil) {
		t.Fatalf("expected unannotated pub fn body change to invalidate interface hash")
	}
}

func TestProgramCheckKeyIgnoresDepPrivateBody(t *testing.T) {
	dep1 := parseModuleForTest(t, "/tmp/dep.vela", "dep", "pub fn g(x: Int) -> Int:\n    x + 1\nfn p() -> Int:\n    1\n", nil)
	dep2 := parseModuleForTest(t, "/tmp/dep.vela", "dep", "pub fn g(x: Int) -> Int:\n    x + 2\nfn p() -> Int:\n    999\n", nil)
	entry := parseModuleForTest(t, "/tmp/main.vela", "main", "import ./dep\nfn main():\n    print(g(1))\n", map[string]string{"dep": "/tmp/dep.vela"})

	prog1 := &resolve.Program{Modules: []*resolve.Module{dep1, entry}, Entry: entry}
	prog2 := &resolve.Program{Modules: []*resolve.Module{dep2, entry}, Entry: entry}

	if ProgramSourceHash("cid", prog1) == ProgramSourceHash("cid", prog2) {
		t.Fatalf("expected ProgramSourceHash to change when dep body changed")
	}
	if ProgramCheckKey("cid", prog1) != ProgramCheckKey("cid", prog2) {
		t.Fatalf("expected ProgramCheckKey to remain stable on dep private/annotated body edit")
	}
}

func TestCacheCompilerIDInvalidation(t *testing.T) {
	id1 := ComputeCompilerID("1.2.0", []byte("bin-a"), "h", "c")
	id2 := ComputeCompilerID("1.3.0", []byte("bin-a"), "h", "c")
	id3 := ComputeCompilerID("1.2.0", []byte("bin-b"), "h", "c")
	id4 := ComputeCompilerID("1.2.0", []byte("bin-a"), "h2", "c")
	id5 := ComputeCompilerID("1.2.0", []byte("bin-a"), "h", "c2")
	for name, other := range map[string]string{"version": id2, "exec": id3, "header": id4, "source": id5} {
		if id1 == other {
			t.Fatalf("ComputeCompilerID did not change on %s change", name)
		}
	}

	entry := parseModuleForTest(t, "/tmp/main.vela", "main", "fn main():\n    1\n", nil)
	prog := &resolve.Program{Modules: []*resolve.Module{entry}, Entry: entry}
	if ProgramSourceHash(id1, prog) == ProgramSourceHash(id2, prog) {
		t.Fatalf("expected ProgramSourceHash to invalidate on compilerID change")
	}
	if ProgramCheckKey(id1, prog) == ProgramCheckKey(id2, prog) {
		t.Fatalf("expected ProgramCheckKey to invalidate on compilerID change")
	}
}

func TestCachePruneOldestFirst(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(cat, name string, size int, ageSec int) string {
		p := filepath.Join(s.subdir(cat), name)
		if err := os.WriteFile(p, make([]byte, size), 0644); err != nil {
			t.Fatal(err)
		}
		mt := baseTime.Add(time.Duration(ageSec) * time.Second)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}

	oldest := mk(catCheck, "a.json", 40, 1)
	middle := mk(catTest, "b.json", 40, 2)
	newest := mk(catBC, "c.gob", 40, 3)
	tmpFile := mk(catCheck, ".tmp-keep", 500, 0)

	// maxBytes = 100 -> total is 120 (>100), target = 85.
	// Deleting oldest (40) -> 80 <= 85, so middle and newest stay!
	dry, err := s.Prune(100, true)
	if err != nil {
		t.Fatalf("dry prune err: %v", err)
	}
	if dry.RemovedFiles != 1 || dry.RemovedBytes != 40 || dry.TotalAfter != 80 || dry.TargetBytes != 85 {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}
	if _, err := os.Stat(oldest); err != nil {
		t.Fatalf("dry-run deleted oldest file: %v", err)
	}

	res, err := s.Prune(100, false)
	if err != nil {
		t.Fatalf("prune err: %v", err)
	}
	if res.RemovedFiles != 1 || res.TotalAfter != 80 {
		t.Fatalf("unexpected prune result: %+v", res)
	}
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatalf("expected oldest file removed")
	}
	if _, err := os.Stat(middle); err != nil {
		t.Fatalf("expected middle file kept: %v", err)
	}
	if _, err := os.Stat(newest); err != nil {
		t.Fatalf("expected newest file kept: %v", err)
	}
	if _, err := os.Stat(tmpFile); err != nil {
		t.Fatalf("expected temp file ignored by prune: %v", err)
	}

	// Explicit maxBytes=0 prunes all regular cache files.
	res0, err := s.Prune(0, false)
	if err != nil {
		t.Fatalf("prune(0) err: %v", err)
	}
	if res0.RemovedFiles != 2 || res0.TotalAfter != 0 {
		t.Fatalf("unexpected prune(0) result: %+v", res0)
	}

	// MaxBytesFromEnv edge cases.
	for _, tc := range []struct {
		val     string
		want    int64
		enabled bool
	}{
		{"", DefaultMaxMB * 1024 * 1024, true},
		{"0", 0, false},
		{"off", 0, false},
		{"NONE", 0, false},
		{"64", 64 * 1024 * 1024, true},
		{"-5", DefaultMaxMB * 1024 * 1024, true},
		{"bogus", DefaultMaxMB * 1024 * 1024, true},
	} {
		t.Setenv("VELA_CACHE_MAX_MB", tc.val)
		got, en := MaxBytesFromEnv()
		if got != tc.want || en != tc.enabled {
			t.Fatalf("MaxBytesFromEnv(%q) = (%d, %v), want (%d, %v)", tc.val, got, en, tc.want, tc.enabled)
		}
	}
}

func TestCacheCorruptEntryTreatedAsMiss(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := ContentHash("corrupt")

	if err := os.WriteFile(filepath.Join(s.subdir(catCheck), key+".json"), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LoadCheck(key); ok {
		t.Fatalf("expected corrupt check entry to miss")
	}

	if err := os.WriteFile(filepath.Join(s.subdir(catTest), key+".json"), []byte(`{"passed":false}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LoadTest(key); ok {
		t.Fatalf("expected failed test entry to miss")
	}

	if err := os.WriteFile(filepath.Join(s.subdir(catBC), key+".gob"), []byte("garbage-gob"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LoadBytecode(key); ok {
		t.Fatalf("expected corrupt bytecode entry to miss")
	}

	if err := os.WriteFile(filepath.Join(s.subdir(catRT), key+".o"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LoadRuntimeObj(key); ok {
		t.Fatalf("expected empty rt entry to miss")
	}

	if err := os.WriteFile(filepath.Join(s.subdir(catNative), key+".bin"), nil, 0755); err != nil {
		t.Fatal(err)
	}
	if s.LoadNativeBin(key, filepath.Join(t.TempDir(), "out")) {
		t.Fatalf("expected empty native binary entry to miss")
	}

	// Path traversal keys must be rejected.
	if _, ok := s.LoadCheck("../evil"); ok {
		t.Fatalf("expected traversal key to miss")
	}
	if err := s.SaveCheck("../evil", CheckEntry{OK: true}); err != nil {
		t.Fatalf("expected traversal key save to be ignored cleanly, got %v", err)
	}
}

func TestCacheRejectsRelativeOverride(t *testing.T) {
	t.Setenv("VELA_CACHE_DIR", "relative/cache")
	if _, err := DefaultDir(); err == nil {
		t.Fatalf("expected relative VELA_CACHE_DIR to be rejected")
	}
	if _, err := Open(""); err == nil {
		t.Fatalf("expected Open(\"\") to reject relative VELA_CACHE_DIR")
	}

	t.Setenv("VELA_CACHE_DIR", "/tmp/vela/../escape")
	if _, err := DefaultDir(); err == nil {
		t.Fatalf("expected VELA_CACHE_DIR containing '..' to be rejected")
	}

	if _, err := Open("relative/path"); err == nil {
		t.Fatalf("expected Open to reject relative dir")
	}
	if _, err := Open("/tmp/a/../b"); err == nil {
		t.Fatalf("expected Open to reject dir containing '..'")
	}

	abs := filepath.Join(t.TempDir(), "custom")
	t.Setenv("VELA_CACHE_DIR", abs)
	got, err := DefaultDir()
	if err != nil || got != abs {
		t.Fatalf("DefaultDir() = (%q, %v), want (%q, nil)", got, err, abs)
	}
}

func TestCacheConcurrentSaves(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := ContentHash("shared")
	bc := &bytecode.Program{MainFn: -1, ListMapFn: -1, ListFilterFn: -1, ListFoldFn: -1}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = s.SaveCheck(key, CheckEntry{OK: true, CreatedAt: int64(n*100 + j)})
				_, _ = s.LoadCheck(key)
				_ = s.SaveTest(key, TestCacheEntry{Passed: true, DurationNS: int64(j)})
				_, _ = s.LoadTest(key)
				_ = s.SaveBytecode(key, bc)
				_, _ = s.LoadBytecode(key)
			}
		}(i)
	}
	wg.Wait()
	if _, ok := s.LoadCheck(key); !ok {
		t.Fatalf("expected valid check entry after concurrent writes")
	}
	if _, ok := s.LoadBytecode(key); !ok {
		t.Fatalf("expected valid bytecode entry after concurrent writes")
	}
}

func TestInterfaceHashSoundnessRegressions(t *testing.T) {
	cases := []struct {
		name string
		srcA string
		srcB string
	}{
		{
			name: "private type alias",
			srcA: "type Hidden = Int\npub fn mk(x: Hidden) -> Hidden:\n    x\n",
			srcB: "type Hidden = String\npub fn mk(x: Hidden) -> Hidden:\n    x\n",
		},
		{
			name: "private struct field",
			srcA: "type Secret:\n    x: Int\npub fn mk(n: Int) -> Secret:\n    Secret(x: n)\n",
			srcB: "type Secret:\n    x: String\npub fn mk(n: Int) -> Secret:\n    Secret(x: \"hi\")\n",
		},
		{
			name: "private effect op",
			srcA: "effect PrivEff:\n    fn ping() -> Int\n",
			srcB: "effect PrivEff:\n    fn ping() -> String\n",
		},
		{
			name: "annotated impl method without explicit effects",
			srcA: "pub type Box:\n    v: Int\nimpl Box:\n    fn get_v(self: Box) -> Int:\n        self.v\n",
			srcB: "pub type Box:\n    v: Int\nimpl Box:\n    fn get_v(self: Box) -> Int:\n        print(\"io\")\n        self.v\n",
		},
		{
			name: "unannotated pub fn ensures contract",
			srcA: "pub fn f(x)\n    ensures r => r == 1\n:\n    x\n",
			srcB: "pub fn f(x)\n    ensures r => r == \"hi\"\n:\n    x\n",
		},
	}
	for _, tc := range cases {
		mA := parseModuleForTest(t, "/tmp/lib.vela", "lib", tc.srcA, nil)
		mB := parseModuleForTest(t, "/tmp/lib.vela", "lib", tc.srcB, nil)
		if ModuleInterfaceHash(mA, nil) == ModuleInterfaceHash(mB, nil) {
			t.Fatalf("%s: expected ModuleInterfaceHash to change", tc.name)
		}
	}
}

func TestLoadBytecodeRejectsInvalidProgramIndices(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := ContentHash("invalid-bc")
	var buf bytes.Buffer
	// Empty Program decodes with MainFn=0 and len(Fns)=0, which is invalid.
	if err := gob.NewEncoder(&buf).Encode(&bytecode.Program{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.subdir(catBC), key+".gob"), buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LoadBytecode(key); ok {
		t.Fatalf("expected invalid gob bytecode program (MainFn=0, Fns=nil) to miss")
	}
}

func TestLoadNativeBinDoesNotCreateParentDir(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(src, []byte("bin"), 0755); err != nil {
		t.Fatal(err)
	}
	key := ContentHash("nat-parent")
	if err := s.SaveNativeBin(key, src); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(t.TempDir(), "does-not-exist", "nested")
	dst := filepath.Join(missingDir, "app")
	if s.LoadNativeBin(key, dst) {
		t.Fatalf("expected LoadNativeBin to miss when destination parent directory does not exist")
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("LoadNativeBin must not create missing parent directory %s", missingDir)
	}
}

func TestOpenReadOnlyDoesNotCreateDir(t *testing.T) {
	base := filepath.Join(t.TempDir(), "nonexistent-cache")
	s, err := OpenReadOnly(base)
	if err != nil {
		t.Fatalf("OpenReadOnly failed: %v", err)
	}
	st, err := s.Stats()
	if err != nil {
		t.Fatalf("Stats on nonexistent read-only store failed: %v", err)
	}
	if st.TotalFiles != 0 || st.TotalBytes != 0 {
		t.Fatalf("expected empty stats, got %+v", st)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("OpenReadOnly created cache directory %s", base)
	}
}
