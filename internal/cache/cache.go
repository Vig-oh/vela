// Package cache implements content-hashed incremental caching for Vela.
//
// Entries are stored outside project directories under:
//
//	<cache-root>/v1/f1/{check,test,bc,rt,native}/
//
// where <cache-root> resolves in order: VELA_CACHE_DIR (must be absolute and
// contain no ".." segments), $XDG_CACHE_HOME/vela, os.UserCacheDir()/vela, or
// ~/.cache/vela.
package cache

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"vela/internal/ast"
	"vela/internal/bytecode"
	"vela/internal/resolve"
	crt "vela/runtime/c"
)

const (
	// FormatVersion is bumped whenever on-disk cache layout or key semantics change.
	FormatVersion = "1"
	// StoreSubdir is the versioned directory under the cache root.
	StoreSubdir = "v1/f1"
	// DefaultMaxMB is the default auto-prune size ceiling in megabytes.
	DefaultMaxMB = 1024

	catCheck  = "check"
	catTest   = "test"
	catBC     = "bc"
	catRT     = "rt"
	catNative = "native"
)

var categories = []string{catCheck, catTest, catBC, catRT, catNative}

// CheckEntry stores a cached passing result for `vela check`.
type CheckEntry struct {
	OK            bool     `json:"ok"`
	Warnings      []string `json:"warnings,omitempty"`
	WarningsColor []string `json:"warnings_color,omitempty"`
	CreatedAt     int64    `json:"created_at"`
}

// TestCacheEntry stores a cached passing result for a single inline Vela test.
type TestCacheEntry struct {
	Passed     bool   `json:"passed"`
	Output     string `json:"output,omitempty"`
	DurationNS int64  `json:"duration_ns"`
	CreatedAt  int64  `json:"created_at"`
}

// CategoryStats reports file count and byte usage for a single cache bucket.
type CategoryStats struct {
	Files int
	Bytes int64
}

// CacheStats summarizes usage across the entire versioned cache store.
type CacheStats struct {
	Root       string
	TotalFiles int
	TotalBytes int64
	Categories map[string]CategoryStats
}

// PruneResult describes the outcome of a Prune operation.
type PruneResult struct {
	RemovedFiles int
	RemovedBytes int64
	TotalBefore  int64
	TotalAfter   int64
	TargetBytes  int64
	DryRun       bool
}

// Store provides concurrency-safe, atomic access to the Vela cache directory.
type Store struct {
	root string
}

var (
	compilerIDMu    sync.Mutex
	compilerIDCache = map[string]string{}
)

// DefaultDir resolves the Vela cache root directory according to environment
// overrides and platform defaults. An invalid VELA_CACHE_DIR returns an error.
func DefaultDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("VELA_CACHE_DIR")); v != "" {
		clean, err := validateCacheDir(v)
		if err != nil {
			return "", fmt.Errorf("invalid VELA_CACHE_DIR %q: %w", v, err)
		}
		return clean, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		if clean, err := validateCacheDir(xdg); err == nil {
			return filepath.Join(clean, "vela"), nil
		}
	}
	if ucd, err := os.UserCacheDir(); err == nil && ucd != "" {
		if clean, err := validateCacheDir(ucd); err == nil {
			return filepath.Join(clean, "vela"), nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if clean, err := validateCacheDir(home); err == nil {
			return filepath.Join(clean, ".cache", "vela"), nil
		}
	}
	return "", errors.New("cannot determine cache directory")
}

func validateCacheDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("cache directory must not be empty")
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("cache directory must be an absolute path")
	}
	// Reject raw ".." segments before filepath.Clean can fold them away.
	normalized := strings.ReplaceAll(dir, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", errors.New("cache directory must not contain '..' segments")
		}
	}
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) {
		return "", errors.New("cache directory must be an absolute path")
	}
	return clean, nil
}

// MaxBytesFromEnv parses VELA_CACHE_MAX_MB. Returns (0, false) when auto-pruning
// is disabled ("0", "off", or "none").
func MaxBytesFromEnv() (int64, bool) {
	raw := strings.TrimSpace(os.Getenv("VELA_CACHE_MAX_MB"))
	if raw == "" {
		return DefaultMaxMB * 1024 * 1024, true
	}
	switch strings.ToLower(raw) {
	case "0", "off", "none":
		return 0, false
	}
	mb, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || mb < 0 {
		return DefaultMaxMB * 1024 * 1024, true
	}
	if mb == 0 {
		return 0, false
	}
	if mb > math.MaxInt64/(1024*1024) {
		return math.MaxInt64, true
	}
	return mb * 1024 * 1024, true
}

// Open opens (and initializes subdirectories for) the versioned cache store.
// If dir is empty, DefaultDir is used.
func Open(dir string) (*Store, error) {
	s, err := openStore(dir, true)
	return s, err
}

// OpenReadOnly validates and returns a handle to the versioned cache store
// without creating directories on disk.
func OpenReadOnly(dir string) (*Store, error) {
	return openStore(dir, false)
}

func openStore(dir string, create bool) (*Store, error) {
	var base string
	var err error
	if strings.TrimSpace(dir) == "" {
		base, err = DefaultDir()
		if err != nil {
			return nil, err
		}
	} else {
		base, err = validateCacheDir(dir)
		if err != nil {
			return nil, err
		}
	}
	root := filepath.Join(base, filepath.FromSlash(StoreSubdir))
	s := &Store{root: root}
	if create {
		if err := s.ensureDirs(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Root returns the path to the active versioned cache directory (<base>/v1/f1).
func (s *Store) Root() string {
	if s == nil {
		return ""
	}
	return s.root
}

func (s *Store) subdir(cat string) string {
	return filepath.Join(s.root, cat)
}

func (s *Store) ensureDirs() error {
	for _, cat := range categories {
		if err := os.MkdirAll(s.subdir(cat), 0755); err != nil {
			return err
		}
	}
	return nil
}

// CompilerID returns a memoized SHA-256 fingerprint identifying the current
// Vela CLI version, executable contents (when readable), embedded C runtime,
// and cache format version.
func CompilerID(version string) string {
	compilerIDMu.Lock()
	if id, ok := compilerIDCache[version]; ok {
		compilerIDMu.Unlock()
		return id
	}
	compilerIDMu.Unlock()

	var execBytes []byte
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		if data, err := os.ReadFile(exe); err == nil {
			execBytes = data
		}
	}
	id := ComputeCompilerID(version, execBytes, crt.Header, crt.Source)

	compilerIDMu.Lock()
	compilerIDCache[version] = id
	compilerIDMu.Unlock()
	return id
}

// ComputeCompilerID builds a compiler fingerprint from explicit inputs.
func ComputeCompilerID(version string, execBytes []byte, rtHeader, rtSource string) string {
	h := sha256.New()
	writeField(h, "compiler-id")
	writeField(h, FormatVersion)
	writeField(h, version)
	writeBytesField(h, execBytes)
	writeField(h, rtHeader)
	writeField(h, rtSource)
	return hex.EncodeToString(h.Sum(nil))
}

// ContentHash returns the lowercase hex SHA-256 digest of s.
func ContentHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ProgramSourceHash hashes compilerID plus every module's ID, full contents,
// std flag, and sorted import map in topological order.
func ProgramSourceHash(compilerID string, prog *resolve.Program) string {
	h := sha256.New()
	writeField(h, "prog-src")
	writeField(h, FormatVersion)
	writeField(h, compilerID)
	if prog == nil {
		writeField(h, "nil-prog")
		return hex.EncodeToString(h.Sum(nil))
	}
	if prog.Entry != nil {
		writeField(h, prog.Entry.ID)
	} else {
		writeField(h, "")
	}
	writeInt(h, int64(len(prog.Modules)))
	for _, mod := range prog.Modules {
		if mod == nil {
			writeField(h, "nil-mod")
			continue
		}
		writeField(h, mod.ID)
		writeBool(h, mod.IsStd)
		content := ""
		if mod.File != nil {
			content = mod.File.Content
		}
		writeField(h, ContentHash(content))
		writeSortedStringMap(h, mod.Imports)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ProgramCheckKey hashes compilerID, the entry module's full content, and the
// transitive ModuleInterfaceHash of every non-entry dependency module.
func ProgramCheckKey(compilerID string, prog *resolve.Program) string {
	h := sha256.New()
	writeField(h, "prog-check")
	writeField(h, FormatVersion)
	writeField(h, compilerID)
	if prog == nil || prog.Entry == nil {
		writeField(h, "nil-prog")
		return hex.EncodeToString(h.Sum(nil))
	}
	ifaces := make(map[string]string, len(prog.Modules))
	for _, mod := range prog.Modules {
		if mod == nil || mod.ID == prog.Entry.ID {
			continue
		}
		ifaces[mod.ID] = ModuleInterfaceHash(mod, ifaces)
	}
	entry := prog.Entry
	writeField(h, entry.ID)
	writeBool(h, entry.IsStd)
	content := ""
	if entry.File != nil {
		content = entry.File.Content
	}
	writeField(h, ContentHash(content))
	writeSortedStringMap(h, entry.Imports)
	writeSortedStringMap(h, ifaces)
	return hex.EncodeToString(h.Sum(nil))
}

// ModuleInterfaceHash hashes only a module's public declaration signatures
// (pub type, pub effect, pub trait, pub fn signature + effects, pub let
// name/type, impl headers + method signatures) and sorted imported dependency
// interface hashes, ignoring comments, spans, tests, and private bodies.
//
// If a pub fn / impl method omits param or return type annotations (or a pub
// let omits its type annotation), its body/value AST is hashed structurally so
// inferred signature changes still invalidate dependents.
func ModuleInterfaceHash(mod *resolve.Module, depIfaces map[string]string) string {
	h := sha256.New()
	writeField(h, "mod-iface")
	writeField(h, FormatVersion)
	if mod == nil {
		writeField(h, "nil-mod")
		return hex.EncodeToString(h.Sum(nil))
	}
	writeField(h, mod.ID)
	writeBool(h, mod.IsStd)

	aliases := sortedKeys(mod.Imports)
	writeInt(h, int64(len(aliases)))
	for _, alias := range aliases {
		targetID := mod.Imports[alias]
		writeField(h, alias)
		writeField(h, targetID)
		writeField(h, depIfaces[targetID])
	}

	if mod.AST == nil {
		writeField(h, "nil-ast")
		return hex.EncodeToString(h.Sum(nil))
	}

	writeInt(h, int64(len(mod.AST.Imports)))
	for _, imp := range mod.AST.Imports {
		writeField(h, imp.Path)
		writeField(h, imp.Alias)
		items := append([]string(nil), imp.Items...)
		sort.Strings(items)
		writeStringSlice(h, items)
	}

	for _, decl := range mod.AST.Decls {
		switch d := decl.(type) {
		case *ast.TypeDecl:
			// typecheck resolves type aliases and falls back to global c.res.Types / c.res.Ctors
			// across modules even for non-pub type declarations, so include all TypeDecls.
			writeField(h, "type")
			writeBool(h, d.Pub)
			writeField(h, d.Name)
			writeStringSlice(h, d.TypeParams)
			writeInt(h, int64(d.Kind))
			writeAttrs(h, d.Attrs)
			writeTypeExpr(h, d.Target)
			writeFields(h, d.Fields)
			writeInt(h, int64(len(d.Variants)))
			for _, v := range d.Variants {
				writeField(h, v.Name)
				writeFields(h, v.Fields)
			}
		case *ast.EffectDecl:
			// typecheck.lookupEffect falls back to global c.res.Effects across modules even
			// for non-pub effect declarations, so include all EffectDecls.
			writeField(h, "effect")
			writeBool(h, d.Pub)
			writeField(h, d.Name)
			writeStringSlice(h, d.TypeParams)
			writeAttrs(h, d.Attrs)
			writeInt(h, int64(len(d.Ops)))
			for _, op := range d.Ops {
				writeFnSig(h, op, false)
			}
		case *ast.TraitDecl:
			if !d.Pub {
				continue
			}
			writeField(h, "pub-trait")
			writeField(h, d.Name)
			writeStringSlice(h, d.TypeParams)
			writeAttrs(h, d.Attrs)
			writeInt(h, int64(len(d.SuperTraits)))
			for _, st := range d.SuperTraits {
				writeTypeExpr(h, st)
			}
			writeInt(h, int64(len(d.Methods)))
			for _, m := range d.Methods {
				writeFnSig(h, m, false)
			}
		case *ast.FnDecl:
			if !d.Pub {
				continue
			}
			writeField(h, "pub-fn")
			writeFnSig(h, d, false)
		case *ast.LetDecl:
			if !d.Pub {
				continue
			}
			writeField(h, "pub-let")
			writeField(h, d.Name)
			writeAttrs(h, d.Attrs)
			writeTypeExpr(h, d.Type)
			if d.Type == nil {
				writeExpr(h, d.Value)
			}
		case *ast.ImplDecl:
			writeField(h, "impl")
			writeStringSlice(h, d.TypeParams)
			writeAttrs(h, d.Attrs)
			writeTypeExpr(h, d.Trait)
			writeTypeExpr(h, d.Target)
			writeInt(h, int64(len(d.Methods)))
			for _, m := range d.Methods {
				writeFnSig(h, m, true)
			}
		case *ast.TestDecl:
			// Tests are never part of a module's public interface.
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TestKey computes the cache key for a single inline test execution.
func TestKey(progHash, absFile, testName string) string {
	h := sha256.New()
	writeField(h, "test")
	writeField(h, FormatVersion)
	writeField(h, progHash)
	writeField(h, filepath.Clean(absFile))
	writeField(h, testName)
	return hex.EncodeToString(h.Sum(nil))
}

// RuntimeKey computes the cache key for a precompiled vela_rt.o object file.
func RuntimeKey(gccVer, flags string) string {
	h := sha256.New()
	writeField(h, "rt")
	writeField(h, FormatVersion)
	writeField(h, gccVer)
	writeField(h, flags)
	writeField(h, crt.Header)
	writeField(h, crt.Source)
	return hex.EncodeToString(h.Sum(nil))
}

// NativeBuildKey computes the cache key for a fully linked native executable.
func NativeBuildKey(cSrc, rtKey, flags string) string {
	h := sha256.New()
	writeField(h, "native")
	writeField(h, FormatVersion)
	writeField(h, rtKey)
	writeField(h, flags)
	writeField(h, cSrc)
	return hex.EncodeToString(h.Sum(nil))
}

// LoadCheck loads a cached passing check result. Corrupt or non-OK entries miss.
func (s *Store) LoadCheck(key string) (CheckEntry, bool) {
	if s == nil || !isValidKey(key) {
		return CheckEntry{}, false
	}
	data, err := os.ReadFile(filepath.Join(s.subdir(catCheck), key+".json"))
	if err != nil {
		return CheckEntry{}, false
	}
	var entry CheckEntry
	if err := json.Unmarshal(data, &entry); err != nil || !entry.OK {
		return CheckEntry{}, false
	}
	return entry, true
}

// SaveCheck atomically persists a passing check entry. Non-OK entries are ignored.
func (s *Store) SaveCheck(key string, entry CheckEntry) error {
	if s == nil || !isValidKey(key) || !entry.OK {
		return nil
	}
	if entry.CreatedAt == 0 {
		entry.CreatedAt = time.Now().Unix()
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	dir := s.subdir(catCheck)
	return atomicWriteFile(dir, filepath.Join(dir, key+".json"), 0644, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}

// LoadTest loads a cached passing test result. Corrupt or failed entries miss.
func (s *Store) LoadTest(key string) (TestCacheEntry, bool) {
	if s == nil || !isValidKey(key) {
		return TestCacheEntry{}, false
	}
	data, err := os.ReadFile(filepath.Join(s.subdir(catTest), key+".json"))
	if err != nil {
		return TestCacheEntry{}, false
	}
	var entry TestCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil || !entry.Passed {
		return TestCacheEntry{}, false
	}
	return entry, true
}

// SaveTest atomically persists a passing test entry. Failed entries are ignored.
func (s *Store) SaveTest(key string, entry TestCacheEntry) error {
	if s == nil || !isValidKey(key) || !entry.Passed {
		return nil
	}
	if entry.CreatedAt == 0 {
		entry.CreatedAt = time.Now().Unix()
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	dir := s.subdir(catTest)
	return atomicWriteFile(dir, filepath.Join(dir, key+".json"), 0644, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}

// LoadBytecode decodes a cached compiled bytecode program. Corrupt entries miss.
func (s *Store) LoadBytecode(key string) (*bytecode.Program, bool) {
	if s == nil || !isValidKey(key) {
		return nil, false
	}
	f, err := os.Open(filepath.Join(s.subdir(catBC), key+".gob"))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	var prog bytecode.Program
	if err := gob.NewDecoder(f).Decode(&prog); err != nil {
		return nil, false
	}
	if !isValidBytecodeProgram(&prog) {
		return nil, false
	}
	return &prog, true
}

func isValidBytecodeProgram(p *bytecode.Program) bool {
	if p == nil {
		return false
	}
	n := len(p.Fns)
	for _, fn := range p.Fns {
		if fn == nil {
			return false
		}
	}
	checkOptIdx := func(idx int) bool {
		return idx >= -1 && idx < n
	}
	if !checkOptIdx(p.MainFn) || !checkOptIdx(p.ListMapFn) || !checkOptIdx(p.ListFilterFn) || !checkOptIdx(p.ListFoldFn) {
		return false
	}
	for _, idx := range p.InitFns {
		if idx < 0 || idx >= n {
			return false
		}
	}
	for _, tc := range p.Tests {
		if tc.FnIdx < 0 || tc.FnIdx >= n {
			return false
		}
	}
	return true
}

// SaveBytecode atomically encodes and stores a compiled bytecode program.
func (s *Store) SaveBytecode(key string, prog *bytecode.Program) error {
	if s == nil || !isValidKey(key) || prog == nil {
		return nil
	}
	dir := s.subdir(catBC)
	return atomicWriteFile(dir, filepath.Join(dir, key+".gob"), 0644, func(f *os.File) error {
		return gob.NewEncoder(f).Encode(prog)
	})
}

// LoadRuntimeObj returns the cached vela_rt.o path if present and non-empty.
func (s *Store) LoadRuntimeObj(key string) (string, bool) {
	if s == nil || !isValidKey(key) {
		return "", false
	}
	p := filepath.Join(s.subdir(catRT), key+".o")
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", false
	}
	return p, true
}

// SaveRuntimeObj atomically copies srcPath into rt/<key>.o and returns its path.
func (s *Store) SaveRuntimeObj(key, srcPath string) (string, error) {
	if s == nil || !isValidKey(key) {
		return "", errors.New("invalid runtime cache key")
	}
	dir := s.subdir(catRT)
	dst := filepath.Join(dir, key+".o")
	if err := atomicCopyFile(dir, srcPath, dst, 0644, true); err != nil {
		return "", err
	}
	return dst, nil
}

// LoadNativeBin atomically copies native/<key>.bin to dstPath with mode 0755.
// Copying avoids exposing the cached file to accidental in-place mutation.
// Does not create missing parent directories for dstPath so warm builds match
// cold gcc link failure semantics.
func (s *Store) LoadNativeBin(key, dstPath string) bool {
	if s == nil || !isValidKey(key) || dstPath == "" {
		return false
	}
	src := filepath.Join(s.subdir(catNative), key+".bin")
	info, err := os.Stat(src)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	if err := atomicCopyFile(filepath.Dir(dstPath), src, dstPath, 0755, false); err != nil {
		return false
	}
	return true
}

// SaveNativeBin atomically copies srcPath into native/<key>.bin with mode 0755.
func (s *Store) SaveNativeBin(key, srcPath string) error {
	if s == nil || !isValidKey(key) {
		return errors.New("invalid native cache key")
	}
	dir := s.subdir(catNative)
	dst := filepath.Join(dir, key+".bin")
	return atomicCopyFile(dir, srcPath, dst, 0755, true)
}

// Stats returns file counts and byte totals per category in the cache store.
func (s *Store) Stats() (CacheStats, error) {
	res := CacheStats{
		Root:       s.Root(),
		Categories: make(map[string]CategoryStats, len(categories)),
	}
	for _, cat := range categories {
		res.Categories[cat] = CategoryStats{}
	}
	if s == nil {
		return res, errors.New("cache store is nil")
	}
	for _, cat := range categories {
		dir := s.subdir(cat)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, err
		}
		var cs CategoryStats
		for _, ent := range entries {
			if ent.IsDir() || strings.HasPrefix(ent.Name(), ".tmp-") {
				continue
			}
			info, err := ent.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			cs.Files++
			cs.Bytes += info.Size()
		}
		res.Categories[cat] = cs
		res.TotalFiles += cs.Files
		res.TotalBytes += cs.Bytes
	}
	return res, nil
}

// Clear removes all cached entries under v1/f1 and recreates empty buckets.
func (s *Store) Clear() error {
	if s == nil {
		return errors.New("cache store is nil")
	}
	if err := os.RemoveAll(s.root); err != nil {
		return err
	}
	return s.ensureDirs()
}

// Prune deletes oldest entries (by modification time) until total cache size
// is at or below 85% of maxBytes, whenever current usage exceeds maxBytes.
func (s *Store) Prune(maxBytes int64, dryRun bool) (PruneResult, error) {
	var res PruneResult
	res.DryRun = dryRun
	if s == nil {
		return res, errors.New("cache store is nil")
	}
	if maxBytes < 0 {
		return res, errors.New("maxBytes must be non-negative")
	}
	type cacheFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []cacheFile
	var total int64
	for _, cat := range categories {
		dir := s.subdir(cat)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, err
		}
		for _, ent := range entries {
			if ent.IsDir() || strings.HasPrefix(ent.Name(), ".tmp-") {
				continue
			}
			info, err := ent.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			files = append(files, cacheFile{
				path:    filepath.Join(dir, ent.Name()),
				size:    info.Size(),
				modTime: info.ModTime(),
			})
			total += info.Size()
		}
	}
	res.TotalBefore = total
	res.TotalAfter = total
	target := int64(float64(maxBytes) * 0.85)
	if maxBytes == 0 {
		target = 0
	}
	res.TargetBytes = target
	if total <= maxBytes {
		return res, nil
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.Before(files[j].modTime)
		}
		return files[i].path < files[j].path
	})
	remaining := total
	for _, f := range files {
		if remaining <= target {
			break
		}
		if !dryRun {
			if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return res, err
			}
		}
		res.RemovedFiles++
		res.RemovedBytes += f.size
		remaining -= f.size
	}
	res.TotalAfter = remaining
	return res, nil
}

// MaybePrune runs Prune if VELA_CACHE_MAX_MB is enabled and cache usage exceeds it.
func (s *Store) MaybePrune() {
	if s == nil {
		return
	}
	maxBytes, enabled := MaxBytesFromEnv()
	if !enabled {
		return
	}
	_, _ = s.Prune(maxBytes, false)
}

func isValidKey(key string) bool {
	if key == "" || len(key) > 128 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func atomicWriteFile(dir, finalPath string, perm os.FileMode, writeFn func(f *os.File) error) error {
	return atomicWriteFileOpt(dir, finalPath, perm, true, writeFn)
}

func atomicWriteFileOpt(dir, finalPath string, perm os.FileMode, mkdirDir bool, writeFn func(f *os.File) error) error {
	if mkdirDir {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := writeFn(tmp); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

func atomicCopyFile(dir, srcPath, dstPath string, perm os.FileMode, mkdirDir bool) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	return atomicWriteFileOpt(dir, dstPath, perm, mkdirDir, func(out *os.File) error {
		_, err := io.Copy(out, in)
		return err
	})
}

// --- Framing & structural AST hashing helpers ---

func writeField(h hash.Hash, s string) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(len(s)))
	_, _ = h.Write(buf[:])
	_, _ = io.WriteString(h, s)
}

func writeBytesField(h hash.Hash, b []byte) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(len(b)))
	_, _ = h.Write(buf[:])
	_, _ = h.Write(b)
}

func writeInt(h hash.Hash, v int64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(v))
	_, _ = h.Write(buf[:])
}

func writeBool(h hash.Hash, v bool) {
	if v {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}
}

func writeStringSlice(h hash.Hash, xs []string) {
	writeInt(h, int64(len(xs)))
	for _, x := range xs {
		writeField(h, x)
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeSortedStringMap(h hash.Hash, m map[string]string) {
	keys := sortedKeys(m)
	writeInt(h, int64(len(keys)))
	for _, k := range keys {
		writeField(h, k)
		writeField(h, m[k])
	}
}

func writeAttrs(h hash.Hash, attrs []*ast.Attr) {
	writeInt(h, int64(len(attrs)))
	for _, a := range attrs {
		writeField(h, a.Name)
		writeInt(h, int64(len(a.Args)))
		for _, arg := range a.Args {
			writeExpr(h, arg)
		}
	}
}

func writeFields(h hash.Hash, fields []ast.FieldDef) {
	writeInt(h, int64(len(fields)))
	for _, f := range fields {
		writeField(h, f.Name)
		writeTypeExpr(h, f.Type)
		writeExpr(h, f.Default)
	}
}

func writeEffectRow(h hash.Hash, er *ast.EffectRow) {
	if er == nil {
		writeBool(h, false)
		return
	}
	writeBool(h, true)
	writeField(h, er.Rest)
	writeInt(h, int64(len(er.Effects)))
	for _, ref := range er.Effects {
		writeField(h, ref.Name)
		writeInt(h, int64(len(ref.Args)))
		for _, arg := range ref.Args {
			writeTypeExpr(h, arg)
		}
	}
}

func writeFnSig(h hash.Hash, fn *ast.FnDecl, isImplMethod bool) {
	if fn == nil {
		writeBool(h, false)
		return
	}
	writeBool(h, true)
	writeBool(h, fn.Pub)
	writeField(h, fn.Name)
	writeStringSlice(h, fn.TypeParams)
	writeAttrs(h, fn.Attrs)
	writeInt(h, int64(len(fn.Params)))
	unannotated := fn.ReturnType == nil
	for _, p := range fn.Params {
		writeField(h, p.Name)
		writeTypeExpr(h, p.Type)
		if p.Type == nil {
			unannotated = true
		}
	}
	writeTypeExpr(h, fn.ReturnType)
	writeEffectRow(h, fn.Effects)
	// Non-pub impl methods without explicit `!` effects receive an open row variable in
	// typecheck.buildFnScheme, so their inferred effects depend on Contracts and Body.
	needBody := unannotated || (isImplMethod && !fn.Pub && fn.Effects == nil && fn.Name != "main")
	if needBody {
		writeInt(h, int64(len(fn.Contracts)))
		for _, c := range fn.Contracts {
			writeBool(h, c.IsEnsures)
			writeExpr(h, c.Expr)
		}
	}
	writeBool(h, fn.Body == nil)
	if fn.Body != nil && needBody {
		writeExpr(h, fn.Body)
	}
}

func writeTypeExpr(h hash.Hash, te ast.TypeExpr) {
	if te == nil {
		writeField(h, "T:nil")
		return
	}
	switch t := te.(type) {
	case *ast.NamedType:
		writeField(h, "T:named")
		writeField(h, t.Name)
		writeInt(h, int64(len(t.Args)))
		for _, a := range t.Args {
			writeTypeExpr(h, a)
		}
	case *ast.TupleType:
		writeField(h, "T:tuple")
		writeInt(h, int64(len(t.Elems)))
		for _, el := range t.Elems {
			writeTypeExpr(h, el)
		}
	case *ast.FnType:
		writeField(h, "T:fn")
		writeInt(h, int64(len(t.Params)))
		for _, p := range t.Params {
			writeTypeExpr(h, p)
		}
		writeTypeExpr(h, t.Ret)
		writeEffectRow(h, t.Effects)
	case *ast.OptType:
		writeField(h, "T:opt")
		writeTypeExpr(h, t.Inner)
	default:
		writeField(h, fmt.Sprintf("T:%T", te))
	}
}

func writeStmt(h hash.Hash, st ast.Stmt) {
	if st == nil {
		writeField(h, "S:nil")
		return
	}
	switch s := st.(type) {
	case *ast.LetStmt:
		writeField(h, "S:let")
		writeBool(h, s.Mut)
		writePattern(h, s.Pat)
		writeTypeExpr(h, s.Type)
		writeExpr(h, s.Value)
	case *ast.AssignStmt:
		writeField(h, "S:assign")
		writeField(h, s.Target)
		writeField(h, s.Op)
		writeExpr(h, s.Value)
	case *ast.ForStmt:
		writeField(h, "S:for")
		writePattern(h, s.Pat)
		writeExpr(h, s.Iter)
		writeExpr(h, s.Body)
	case *ast.WhileStmt:
		writeField(h, "S:while")
		writeExpr(h, s.Cond)
		writeExpr(h, s.Body)
	case *ast.ExprStmt:
		writeField(h, "S:expr")
		writeExpr(h, s.Expr)
	default:
		writeField(h, fmt.Sprintf("S:%T", st))
	}
}

func writePattern(h hash.Hash, pat ast.Pattern) {
	if pat == nil {
		writeField(h, "P:nil")
		return
	}
	switch p := pat.(type) {
	case *ast.WildPat:
		writeField(h, "P:wild")
	case *ast.VarPat:
		writeField(h, "P:var")
		writeField(h, p.Name)
	case *ast.LitPat:
		writeField(h, "P:lit")
		writeExpr(h, p.Value)
	case *ast.TuplePat:
		writeField(h, "P:tuple")
		writeInt(h, int64(len(p.Elems)))
		for _, el := range p.Elems {
			writePattern(h, el)
		}
	case *ast.ListPat:
		writeField(h, "P:list")
		writeInt(h, int64(len(p.Elems)))
		for _, el := range p.Elems {
			writePattern(h, el)
		}
		writeBool(h, p.HasRest)
		writeField(h, p.Rest)
	case *ast.CtorPat:
		writeField(h, "P:ctor")
		writeField(h, p.Qual)
		writeField(h, p.Name)
		writeInt(h, int64(len(p.Fields)))
		for _, f := range p.Fields {
			writeField(h, f.Name)
			writePattern(h, f.Pat)
		}
	case *ast.OrPat:
		writeField(h, "P:or")
		writePattern(h, p.Left)
		writePattern(h, p.Right)
	case *ast.AsPat:
		writeField(h, "P:as")
		writeField(h, p.Name)
		writePattern(h, p.Pat)
	default:
		writeField(h, fmt.Sprintf("P:%T", pat))
	}
}

func writeExpr(h hash.Hash, ex ast.Expr) {
	if ex == nil {
		writeField(h, "E:nil")
		return
	}
	switch e := ex.(type) {
	case *ast.BlockExpr:
		writeField(h, "E:block")
		writeInt(h, int64(len(e.Stmts)))
		for _, st := range e.Stmts {
			writeStmt(h, st)
		}
	case *ast.IntLit:
		writeField(h, "E:int")
		writeInt(h, e.Value)
	case *ast.FloatLit:
		writeField(h, "E:float")
		writeInt(h, int64(math.Float64bits(e.Value)))
	case *ast.BoolLit:
		writeField(h, "E:bool")
		writeBool(h, e.Value)
	case *ast.CharLit:
		writeField(h, "E:char")
		writeInt(h, int64(e.Value))
	case *ast.StringLit:
		writeField(h, "E:str")
		writeField(h, e.Value)
	case *ast.InterpStringExpr:
		writeField(h, "E:interp")
		writeInt(h, int64(len(e.Parts)))
		for _, p := range e.Parts {
			writeBool(h, p.IsExpr)
			if p.IsExpr {
				writeExpr(h, p.Expr)
			} else {
				writeField(h, p.Text)
			}
		}
	case *ast.UnitLit:
		writeField(h, "E:unit")
	case *ast.IdentExpr:
		writeField(h, "E:ident")
		writeField(h, e.Name)
	case *ast.ListExpr:
		writeField(h, "E:list")
		writeInt(h, int64(len(e.Elems)))
		for _, el := range e.Elems {
			writeExpr(h, el)
		}
	case *ast.MapExpr:
		writeField(h, "E:map")
		writeInt(h, int64(len(e.Entries)))
		for _, ent := range e.Entries {
			writeExpr(h, ent.Key)
			writeExpr(h, ent.Value)
		}
	case *ast.TupleExpr:
		writeField(h, "E:tuple")
		writeInt(h, int64(len(e.Elems)))
		for _, el := range e.Elems {
			writeExpr(h, el)
		}
	case *ast.UnaryExpr:
		writeField(h, "E:unary")
		writeField(h, e.Op)
		writeExpr(h, e.Expr)
	case *ast.BinaryExpr:
		writeField(h, "E:binary")
		writeField(h, e.Op)
		writeExpr(h, e.Left)
		writeExpr(h, e.Right)
	case *ast.CallExpr:
		writeField(h, "E:call")
		writeExpr(h, e.Callee)
		writeInt(h, int64(len(e.Args)))
		for _, a := range e.Args {
			writeField(h, a.Name)
			writeBool(h, a.Spread)
			writeExpr(h, a.Value)
		}
	case *ast.FieldExpr:
		writeField(h, "E:field")
		writeExpr(h, e.Obj)
		writeField(h, e.Field)
	case *ast.IndexExpr:
		writeField(h, "E:index")
		writeExpr(h, e.Obj)
		writeExpr(h, e.Index)
	case *ast.TryExpr:
		writeField(h, "E:try")
		writeExpr(h, e.Expr)
	case *ast.ReturnExpr:
		writeField(h, "E:return")
		writeExpr(h, e.Value)
	case *ast.BreakExpr:
		writeField(h, "E:break")
		writeExpr(h, e.Value)
	case *ast.ContinueExpr:
		writeField(h, "E:continue")
	case *ast.LambdaExpr:
		writeField(h, "E:lambda")
		writeInt(h, int64(len(e.Params)))
		for _, p := range e.Params {
			writeField(h, p.Name)
			writeTypeExpr(h, p.Type)
		}
		writeExpr(h, e.Body)
	case *ast.IfExpr:
		writeField(h, "E:if")
		writeExpr(h, e.Cond)
		writeExpr(h, e.Then)
		writeExpr(h, e.Else)
	case *ast.MatchExpr:
		writeField(h, "E:match")
		writeExpr(h, e.Scrutinee)
		writeInt(h, int64(len(e.Arms)))
		for _, arm := range e.Arms {
			writePattern(h, arm.Pat)
			writeExpr(h, arm.Guard)
			writeExpr(h, arm.Body)
		}
	case *ast.HandleExpr:
		writeField(h, "E:handle")
		writeExpr(h, e.Expr)
		writeInt(h, int64(len(e.Arms)))
		for _, arm := range e.Arms {
			writeBool(h, arm.IsReturn)
			writeField(h, arm.Effect)
			writeField(h, arm.Op)
			writeInt(h, int64(len(arm.Params)))
			for _, p := range arm.Params {
				writePattern(h, p)
			}
			writeExpr(h, arm.Body)
		}
	case *ast.ScopeExpr:
		writeField(h, "E:scope")
		writeField(h, e.Name)
		writeExpr(h, e.Body)
	default:
		writeField(h, fmt.Sprintf("E:%T", ex))
	}
}
