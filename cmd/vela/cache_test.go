package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "vela")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return bin
}

func runCLI(t *testing.T, bin, cacheDir string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "VELA_CACHE_DIR=") || strings.HasPrefix(kv, "NO_COLOR=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "NO_COLOR=1")
	if cacheDir != "" {
		env = append(env, "VELA_CACHE_DIR="+cacheDir)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".tmp-") {
			n++
		}
	}
	return n
}

func TestCLICheckCacheAndSoundness(t *testing.T) {
	bin := buildTestCLI(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	proj := t.TempDir()

	libPath := filepath.Join(proj, "lib.vela")
	mainPath := filepath.Join(proj, "main.vela")
	if err := os.WriteFile(libPath, []byte(`
pub fn add(x: Int, y: Int) -> Int:
    priv(x) + y

fn priv(x: Int) -> Int:
    x + 1
`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte(`
import ./lib

fn main():
    print(add(1, 2))
`), 0644); err != nil {
		t.Fatal(err)
	}

	// Cold check of directory.
	out, stderr, err := runCLI(t, bin, cacheDir, "check", proj)
	if err != nil {
		t.Fatalf("cold check failed: %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(out, "checked 2 file(s): ok") || strings.Contains(out, "cached") {
		t.Fatalf("unexpected cold check output: %q", out)
	}

	// Warm check hits cache for both files.
	out, stderr, err = runCLI(t, bin, cacheDir, "check", proj)
	if err != nil {
		t.Fatalf("warm check failed: %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(out, "(2 cached)") {
		t.Fatalf("expected (2 cached) on warm check, got %q", out)
	}

	// --no-cache bypasses cache.
	out, stderr, err = runCLI(t, bin, cacheDir, "check", "--no-cache", proj)
	if err != nil {
		t.Fatalf("--no-cache check failed: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(out, "cached") {
		t.Fatalf("expected --no-cache to skip cache, got %q", out)
	}

	// Edit private body of lib.vela (still valid): checking proj re-checks lib.vela, skips main.vela via interface hash.
	if err := os.WriteFile(libPath, []byte(`
pub fn add(x: Int, y: Int) -> Int:
    priv(x) + y

fn priv(x: Int) -> Int:
    x + 99
`), 0644); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = runCLI(t, bin, cacheDir, "check", proj)
	if err != nil {
		t.Fatalf("check after private edit failed: %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(out, "(1 cached)") {
		t.Fatalf("expected (1 cached) after valid dep private body edit, got %q", out)
	}

	// Introduce a type error in lib.vela's private body.
	if err := os.WriteFile(libPath, []byte(`
pub fn add(x: Int, y: Int) -> Int:
    priv(x) + y

fn priv(x: Int) -> Int:
    "not an int"
`), 0644); err != nil {
		t.Fatal(err)
	}
	// Checking proj must fail (lib.vela catches it).
	if _, _, err := runCLI(t, bin, cacheDir, "check", proj); err == nil {
		t.Fatalf("expected check proj to fail on dep private body type error")
	}
	// Checking main.vela ALONE must ALSO fail (sound fallback to full program hash).
	if _, _, err := runCLI(t, bin, cacheDir, "check", mainPath); err == nil {
		t.Fatalf("expected check main.vela alone to fail on dep private body type error")
	}
}

func TestCLIRunBytecodeCache(t *testing.T) {
	bin := buildTestCLI(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	src := filepath.Join(t.TempDir(), "hello.vela")
	if err := os.WriteFile(src, []byte(`
fn main():
    print("hello cache")
`), 0644); err != nil {
		t.Fatal(err)
	}

	// --no-cache leaves bc/ empty.
	freshCache := filepath.Join(t.TempDir(), "fresh")
	out, stderr, err := runCLI(t, bin, freshCache, "run", "--no-cache", src)
	if err != nil || strings.TrimSpace(out) != "hello cache" {
		t.Fatalf("run --no-cache failed: err=%v out=%q stderr=%s", err, out, stderr)
	}
	if n := countFiles(t, filepath.Join(freshCache, "v1", "f1", "bc")); n != 0 {
		t.Fatalf("expected 0 bc cache files with --no-cache, got %d", n)
	}

	// Cold run populates bc/.
	out, stderr, err = runCLI(t, bin, cacheDir, "run", src)
	if err != nil || strings.TrimSpace(out) != "hello cache" {
		t.Fatalf("cold run failed: err=%v out=%q stderr=%s", err, out, stderr)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "bc")); n != 1 {
		t.Fatalf("expected 1 bc cache file after cold run, got %d", n)
	}

	// Warm run uses bc/ and produces identical output; flags after `--` are passed to program.
	out, stderr, err = runCLI(t, bin, cacheDir, "run", src, "--", "--no-cache")
	if err != nil || strings.TrimSpace(out) != "hello cache" {
		t.Fatalf("warm run failed: err=%v out=%q stderr=%s", err, out, stderr)
	}
}

func TestCLITestCacheAndNeverCachesFailure(t *testing.T) {
	bin := buildTestCLI(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	dir := t.TempDir()
	passFile := filepath.Join(dir, "pass.vela")
	if err := os.WriteFile(passFile, []byte(`
test "math":
    assert(2 + 2 == 4)
`), 0644); err != nil {
		t.Fatal(err)
	}

	// Cold test run executes and caches both bc/ and test/.
	out, stderr, err := runCLI(t, bin, cacheDir, "test", passFile)
	if err != nil {
		t.Fatalf("cold test failed: %v\nstderr=%s\nout=%s", err, stderr, out)
	}
	if strings.Contains(out, "(cached)") {
		t.Fatalf("cold test should not report cached: %q", out)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "bc")); n != 1 {
		t.Fatalf("expected 1 bc file from test, got %d", n)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "test")); n != 1 {
		t.Fatalf("expected 1 test cache file, got %d", n)
	}

	// Warm test run skips execution and prints (cached).
	out, stderr, err = runCLI(t, bin, cacheDir, "test", passFile)
	if err != nil {
		t.Fatalf("warm test failed: %v\nstderr=%s\nout=%s", err, stderr, out)
	}
	if !strings.Contains(out, "(cached)") {
		t.Fatalf("expected (cached) on warm test run, got %q", out)
	}

	// --no-cache forces execution.
	out, stderr, err = runCLI(t, bin, cacheDir, "test", "--no-cache", passFile)
	if err != nil {
		t.Fatalf("--no-cache test failed: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(out, "(cached)") {
		t.Fatalf("expected --no-cache test not to report cached, got %q", out)
	}

	// Editing the file invalidates cached test result.
	if err := os.WriteFile(passFile, []byte(`
test "math":
    assert(3 + 3 == 6)
`), 0644); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = runCLI(t, bin, cacheDir, "test", passFile)
	if err != nil {
		t.Fatalf("modified test failed: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(out, "(cached)") {
		t.Fatalf("expected modified test to re-run, got %q", out)
	}

	// Failing test must never be cached as passing.
	failFile := filepath.Join(dir, "fail.vela")
	if err := os.WriteFile(failFile, []byte(`
test "broken":
    assert(1 == 2)
`), 0644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out, _, err := runCLI(t, bin, cacheDir, "test", failFile)
		if err == nil {
			t.Fatalf("run %d: expected failing test to exit non-zero, out=%q", i+1, out)
		}
		if strings.Contains(out, "(cached)") || !strings.Contains(out, "FAIL") {
			t.Fatalf("run %d: expected uncached FAIL, got %q", i+1, out)
		}
	}
}

func TestCLIBuildCacheAndCacheCommands(t *testing.T) {
	bin := buildTestCLI(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	work := t.TempDir()
	src := filepath.Join(work, "prog.vela")
	outBin := filepath.Join(work, "prog")
	emittedC := filepath.Join(work, "prog.c")

	if err := os.WriteFile(src, []byte(`
fn main():
    print("v1")
`), 0644); err != nil {
		t.Fatal(err)
	}

	// Cold build populates rt/ (1) and native/ (1).
	_, stderr, err := runCLI(t, bin, cacheDir, "build", src, "--release", "-o", outBin)
	if err != nil {
		t.Fatalf("cold build failed: %v\nstderr=%s", err, stderr)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "rt")); n != 1 {
		t.Fatalf("expected 1 cached rt object, got %d", n)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "native")); n != 1 {
		t.Fatalf("expected 1 cached native binary, got %d", n)
	}
	runOut, err := exec.Command(outBin).Output()
	if err != nil || strings.TrimSpace(string(runOut)) != "v1" {
		t.Fatalf("cold built binary failed: err=%v out=%q", err, string(runOut))
	}

	// Warm build hits native cache and still writes --emit-c.
	if err := os.Remove(outBin); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = runCLI(t, bin, cacheDir, "build", src, "--release", "-o", outBin, "--emit-c", emittedC)
	if err != nil {
		t.Fatalf("warm build failed: %v\nstderr=%s", err, stderr)
	}
	if _, err := os.Stat(emittedC); err != nil {
		t.Fatalf("expected --emit-c file on cache hit: %v", err)
	}
	runOut, err = exec.Command(outBin).Output()
	if err != nil || strings.TrimSpace(string(runOut)) != "v1" {
		t.Fatalf("warm built binary failed: err=%v out=%q", err, string(runOut))
	}

	// Edit source slightly: reuses rt/ (still 1) and creates a second native/ entry (2).
	if err := os.WriteFile(src, []byte(`
fn main():
    print("v2")
`), 0644); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = runCLI(t, bin, cacheDir, "build", src, "--release", "-o", outBin)
	if err != nil {
		t.Fatalf("incremental build failed: %v\nstderr=%s", err, stderr)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "rt")); n != 1 {
		t.Fatalf("expected rt/ cache reuse (1 file), got %d", n)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "native")); n != 2 {
		t.Fatalf("expected 2 native/ cache files, got %d", n)
	}
	runOut, err = exec.Command(outBin).Output()
	if err != nil || strings.TrimSpace(string(runOut)) != "v2" {
		t.Fatalf("incremental built binary failed: err=%v out=%q", err, string(runOut))
	}

	// --no-cache leaves a fresh cache dir untouched.
	noCacheDir := filepath.Join(t.TempDir(), "nocache")
	_, stderr, err = runCLI(t, bin, noCacheDir, "build", src, "--release", "--no-cache", "-o", outBin)
	if err != nil {
		t.Fatalf("--no-cache build failed: %v\nstderr=%s", err, stderr)
	}
	if _, err := os.Stat(noCacheDir); !os.IsNotExist(err) {
		t.Fatalf("expected --no-cache not to create cache dir")
	}

	// `vela cache stats`
	statsOut, stderr, err := runCLI(t, bin, cacheDir, "cache", "stats")
	if err != nil || !strings.Contains(statsOut, "total:") || !strings.Contains(statsOut, "rt:") {
		t.Fatalf("cache stats failed: err=%v out=%q stderr=%s", err, statsOut, stderr)
	}

	// `vela cache prune --max-mb 0 --dry-run` keeps files.
	dryOut, stderr, err := runCLI(t, bin, cacheDir, "cache", "prune", "--max-mb", "0", "--dry-run")
	if err != nil || !strings.Contains(dryOut, "dry-run:") {
		t.Fatalf("cache prune --dry-run failed: err=%v out=%q stderr=%s", err, dryOut, stderr)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "native")); n != 2 {
		t.Fatalf("expected dry-run not to remove files, got %d", n)
	}

	// `vela cache prune --max-mb 0` deletes files.
	pruneOut, stderr, err := runCLI(t, bin, cacheDir, "cache", "prune", "--max-mb=0")
	if err != nil || !strings.Contains(pruneOut, "pruned ") {
		t.Fatalf("cache prune failed: err=%v out=%q stderr=%s", err, pruneOut, stderr)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "native")); n != 0 {
		t.Fatalf("expected prune --max-mb=0 to clear native/, got %d", n)
	}

	// Put an entry back and test `vela cache clear`.
	_, _, err = runCLI(t, bin, cacheDir, "check", src)
	if err != nil {
		t.Fatalf("check before clear failed: %v", err)
	}
	clearOut, stderr, err := runCLI(t, bin, cacheDir, "cache", "clear")
	if err != nil || !strings.Contains(clearOut, "cleared ") {
		t.Fatalf("cache clear failed: err=%v out=%q stderr=%s", err, clearOut, stderr)
	}
	if n := countFiles(t, filepath.Join(cacheDir, "v1", "f1", "check")); n != 0 {
		t.Fatalf("expected clear to empty check/, got %d", n)
	}

	// Invalid relative VELA_CACHE_DIR: `vela cache stats` errors, `vela check` warns and still succeeds.
	if _, _, err := runCLI(t, bin, "rel/cache", "cache", "stats"); err == nil {
		t.Fatalf("expected vela cache stats to reject relative VELA_CACHE_DIR")
	}
	out, stderr, err := runCLI(t, bin, "rel/cache", "check", src)
	if err != nil || !strings.Contains(stderr, "warning: cache disabled") || !strings.Contains(out, "ok") {
		t.Fatalf("expected vela check with relative VELA_CACHE_DIR to warn and succeed: err=%v out=%q stderr=%q", err, out, stderr)
	}
}

func TestCLICacheSoundnessAndEdgeRegressions(t *testing.T) {
	bin := buildTestCLI(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")

	// 1. Private type alias, private struct, private effect, and open-effect impl method changes
	// must invalidate dependents during `vela check <dir>`.
	checkCases := []struct {
		name     string
		libA     string
		libB     string
		mainSrc  string
		wantCode string
	}{
		{
			name:     "private type alias",
			libA:     "type Hidden = Int\npub fn make_val(x: Hidden) -> Hidden:\n    x\n",
			libB:     "type Hidden = String\npub fn make_val(x: Hidden) -> Hidden:\n    x\n",
			mainSrc:  "import ./lib\npub fn use_it() -> Int:\n    make_val(42)\n",
			wantCode: "E0301",
		},
		{
			name:     "private struct field",
			libA:     "type Secret:\n    x: Int\npub fn mk(n: Int) -> Secret:\n    Secret(x: n)\n",
			libB:     "type Secret:\n    x: String\npub fn mk(n: Int) -> Secret:\n    Secret(x: \"hi\")\n",
			mainSrc:  "import ./lib\npub fn use_it() -> Int:\n    let s = mk(1)\n    s.x\n",
			wantCode: "E0301",
		},
		{
			name:     "private effect op",
			libA:     "effect PrivEff:\n    fn ping() -> Int\n",
			libB:     "effect PrivEff:\n    fn ping() -> String\n",
			mainSrc:  "import ./lib\npub fn use_it() -> Int ! PrivEff:\n    PrivEff.ping()\n",
			wantCode: "E0301",
		},
		{
			name:     "open-effect impl method with explicit self type",
			libA:     "pub type Box:\n    v: Int\nimpl Box:\n    fn get_v(self: Box) -> Int:\n        self.v\n",
			libB:     "pub type Box:\n    v: Int\nimpl Box:\n    fn get_v(self: Box) -> Int:\n        print(\"boom\")\n        self.v\n",
			mainSrc:  "import ./lib\npub fn use_it() -> Int:\n    let b = Box(v: 5)\n    b.get_v()\n",
			wantCode: "E0310",
		},
	}
	for _, tc := range checkCases {
		proj := t.TempDir()
		libPath := filepath.Join(proj, "lib.vela")
		mainPath := filepath.Join(proj, "main.vela")
		if err := os.WriteFile(libPath, []byte(tc.libA), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mainPath, []byte(tc.mainSrc), 0644); err != nil {
			t.Fatal(err)
		}
		if out, stderr, err := runCLI(t, bin, cacheDir, "check", proj); err != nil {
			t.Fatalf("%s cold check failed: %v\nout=%s stderr=%s", tc.name, err, out, stderr)
		}
		if err := os.WriteFile(libPath, []byte(tc.libB), 0644); err != nil {
			t.Fatal(err)
		}
		out, stderr, err := runCLI(t, bin, cacheDir, "check", proj)
		if err == nil {
			t.Fatalf("%s: expected check to fail after dep edit, got ok (out=%q)", tc.name, out)
		}
		if !strings.Contains(stderr, tc.wantCode) {
			t.Fatalf("%s: expected %s in stderr, got %q", tc.name, tc.wantCode, stderr)
		}
	}

	// 2. Duplicate test names in the same file must never let a passing test shadow a failing one.
	dupFile := filepath.Join(t.TempDir(), "dup.vela")
	if err := os.WriteFile(dupFile, []byte("test \"same\":\n    assert(true)\n\ntest \"same\":\n    assert(false)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		out, _, err := runCLI(t, bin, cacheDir, "test", dupFile)
		if err == nil {
			t.Fatalf("duplicate test run %d unexpectedly passed: %q", run, out)
		}
		if !strings.Contains(out, "1 passed, 1 failed") || strings.Contains(out, "(cached)") {
			t.Fatalf("duplicate test run %d unexpected output: %q", run, out)
		}
	}

	// 3. Corrupt (non-empty) rt/<key>.o must self-heal, and warm build must not create missing -o parent dirs.
	buildCache := filepath.Join(t.TempDir(), "bcache")
	work := t.TempDir()
	src := filepath.Join(work, "p.vela")
	if err := os.WriteFile(src, []byte("fn main():\n    print(\"v1\")\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out1 := filepath.Join(work, "out1")
	if _, stderr, err := runCLI(t, bin, buildCache, "build", src, "-o", out1); err != nil {
		t.Fatalf("initial build failed: %v\nstderr=%s", err, stderr)
	}
	rtDir := filepath.Join(buildCache, "v1", "f1", "rt")
	entries, err := os.ReadDir(rtDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 rt object, got entries=%v err=%v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, entries[0].Name()), []byte("garbage-not-an-object"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("fn main():\n    print(\"v2\")\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out2 := filepath.Join(work, "out2")
	if _, stderr, err := runCLI(t, bin, buildCache, "build", src, "-o", out2); err != nil {
		t.Fatalf("build with corrupt rt.o failed instead of self-healing: %v\nstderr=%s", err, stderr)
	}
	runOut, err := exec.Command(out2).Output()
	if err != nil || strings.TrimSpace(string(runOut)) != "v2" {
		t.Fatalf("healed binary output mismatch: err=%v out=%q", err, string(runOut))
	}

	missingParent := filepath.Join(work, "no-such-dir", "nested")
	if _, _, err := runCLI(t, bin, buildCache, "build", src, "-o", filepath.Join(missingParent, "out")); err == nil {
		t.Fatalf("expected warm build to fail when -o parent directory does not exist")
	}
	if _, err := os.Stat(missingParent); !os.IsNotExist(err) {
		t.Fatalf("warm build must not create missing -o parent directory %s", missingParent)
	}

	// 4. `vela cache prune --max-mb` overflow guard and `vela cache stats` no-mkdir.
	if out, stderr, err := runCLI(t, bin, buildCache, "cache", "prune", "--max-mb", "99999999999999"); err != nil {
		t.Fatalf("prune with huge --max-mb failed: %v\nout=%q stderr=%q", err, out, stderr)
	}
	nonExistent := filepath.Join(t.TempDir(), "never-created")
	if _, stderr, err := runCLI(t, bin, nonExistent, "cache", "stats"); err != nil {
		t.Fatalf("cache stats on nonexistent dir failed: %v\nstderr=%s", err, stderr)
	}
	if _, err := os.Stat(nonExistent); !os.IsNotExist(err) {
		t.Fatalf("cache stats must not create %s", nonExistent)
	}

	// 5. `vela build` warns consistently when VELA_CACHE_DIR points to a regular file.
	notADir := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(notADir, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	out3 := filepath.Join(work, "out3")
	if _, stderr, err := runCLI(t, bin, notADir, "build", src, "-o", out3); err != nil || !strings.Contains(stderr, "warning: cache disabled") {
		t.Fatalf("expected build with file VELA_CACHE_DIR to warn and succeed: err=%v stderr=%q", err, stderr)
	}
}
