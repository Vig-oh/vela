// Package resolve loads Vela modules (embedded stdlib and local files),
// builds the import graph, detects cycles, and orders modules topologically.
package resolve

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"vela/internal/ast"
	"vela/internal/diag"
	"vela/internal/parser"
	"vela/internal/span"
	"vela/std"
)

type cachedStdEntry struct {
	mod  *Module
	deps []*Module // topological order including mod itself
}

var (
	stdCacheMu sync.RWMutex
	stdCache   = map[string]*cachedStdEntry{}
)

// Module represents a single parsed Vela source module and its resolved imports.
type Module struct {
	ID      string            // canonical module ID, e.g. "std/prelude", "std/list", "/abs/path.vela"
	Name    string            // short name, e.g. "prelude", "list", "main"
	File    *span.File
	AST     *ast.File
	Imports map[string]string // alias/short-name -> target Module.ID
	IsStd   bool
}

// Program holds all loaded modules in topological dependency order (dependencies first).
type Program struct {
	Modules []*Module
	ByID    map[string]*Module
	Entry   *Module
}

// Loader caches parsed modules and tracks the active load stack for cycle detection.
type Loader struct {
	diags   *diag.Bag
	byID    map[string]*Module
	state   map[string]int // 0=unvisited, 1=visiting, 2=done
	stack   []string
	ordered []*Module
}

// NewLoader creates a module loader reporting errors into diags.
func NewLoader(diags *diag.Bag) *Loader {
	return &Loader{
		diags: diags,
		byID:  map[string]*Module{},
		state: map[string]int{},
	}
}

// LoadFile loads a file from disk plus std/prelude and all transitive imports.
func LoadFile(path string, diags *diag.Bag) *Program {
	abs, err := filepath.Abs(path)
	if err != nil {
		diags.Errorf(span.Span{}, "E0200", "cannot resolve path %q: %v", path, err)
		return nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		diags.Errorf(span.Span{}, "E0200", "cannot read file %q: %v", path, err)
		return nil
	}
	return LoadSource(abs, string(data), diags)
}

// LoadSource loads an in-memory source string (for tests, REPL, LSP, or WASM).
func LoadSource(name, content string, diags *diag.Bag) *Program {
	l := NewLoader(diags)
	prelude := l.loadStd("std/prelude", span.Span{})
	if prelude == nil {
		return nil
	}
	entryID := name
	if strings.HasPrefix(name, "std/") {
		entryID = strings.TrimSuffix(name, ".vela")
	} else if !strings.HasPrefix(name, "<") {
		if abs, err := filepath.Abs(name); err == nil {
			entryID = abs
		}
	}
	entry := l.loadModule(entryID, name, content, strings.HasPrefix(entryID, "std/"), span.Span{})
	if entry == nil {
		return nil
	}
	return &Program{
		Modules: l.ordered,
		ByID:    l.byID,
		Entry:   entry,
	}
}

func (l *Loader) loadStd(modID string, refSpan span.Span) *Module {
	modID = strings.TrimSuffix(modID, ".vela")
	if m, ok := l.byID[modID]; ok && l.state[modID] == 2 {
		return m
	}
	stdCacheMu.RLock()
	cached := stdCache[modID]
	stdCacheMu.RUnlock()
	if cached != nil {
		for _, dep := range cached.deps {
			if l.state[dep.ID] != 2 {
				l.byID[dep.ID] = dep
				l.state[dep.ID] = 2
				l.ordered = append(l.ordered, dep)
			}
		}
		return cached.mod
	}

	rel := strings.TrimPrefix(modID, "std/") + ".vela"
	data, err := std.FS.ReadFile(rel)
	if err != nil {
		l.diags.Errorf(refSpan, "E0201", "standard library module %q not found", modID)
		return nil
	}
	startIdx := len(l.ordered)
	prevErrs := l.diags.ErrorCount()
	mod := l.loadModule(modID, modID+".vela", string(data), true, refSpan)
	if mod != nil && l.diags.ErrorCount() == prevErrs {
		deps := append([]*Module(nil), l.ordered[startIdx:]...)
		allStd := true
		for _, d := range deps {
			if !d.IsStd {
				allStd = false
				break
			}
		}
		if allStd {
			stdCacheMu.Lock()
			stdCache[modID] = &cachedStdEntry{mod: mod, deps: deps}
			stdCacheMu.Unlock()
		}
	}
	return mod
}

func (l *Loader) loadModule(id, displayName, content string, isStd bool, refSpan span.Span) *Module {
	switch l.state[id] {
	case 2:
		return l.byID[id]
	case 1:
		cycle := append(append([]string{}, l.stack...), id)
		l.diags.Errorf(refSpan, "E0202", "circular import detected: %s", strings.Join(cycle, " -> "))
		return nil
	}

	l.state[id] = 1
	l.stack = append(l.stack, id)

	sf := span.NewFile(displayName, content)
	parsed := parser.Parse(sf, l.diags)
	shortName := strings.TrimSuffix(filepath.Base(displayName), ".vela")
	mod := &Module{
		ID:      id,
		Name:    shortName,
		File:    sf,
		AST:     parsed,
		Imports: map[string]string{},
		IsStd:   isStd,
	}
	l.byID[id] = mod

	// Ensure prelude is always known (except inside prelude itself).
	if id != "std/prelude" {
		if _, ok := l.byID["std/prelude"]; !ok {
			l.loadStd("std/prelude", span.Span{})
		}
		mod.Imports["prelude"] = "std/prelude"
	}

	for _, imp := range parsed.Imports {
		targetID := resolveImportPath(id, imp.Path, isStd)
		if targetID == "" {
			l.diags.Errorf(imp.Span, "E0201", "invalid import path %q", imp.Path)
			continue
		}
		var dep *Module
		if strings.HasPrefix(targetID, "std/") {
			dep = l.loadStd(targetID, imp.Span)
		} else {
			raw, err := os.ReadFile(targetID)
			if err != nil {
				l.diags.Errorf(imp.Span, "E0201", "cannot open imported module %q: %v", imp.Path, err)
				continue
			}
			dep = l.loadModule(targetID, targetID, string(raw), false, imp.Span)
		}
		if dep == nil {
			continue
		}
		alias := imp.Alias
		if alias == "" {
			alias = dep.Name
		}
		if prevID, exists := mod.Imports[alias]; exists && prevID != dep.ID {
			l.diags.Errorf(imp.Span, "E0203", "duplicate import alias %q (already bound to %q)", alias, prevID)
			continue
		}
		mod.Imports[alias] = dep.ID
	}

	l.stack = l.stack[:len(l.stack)-1]
	l.state[id] = 2
	l.ordered = append(l.ordered, mod)
	return mod
}

func resolveImportPath(fromID, impPath string, fromStd bool) string {
	if strings.HasPrefix(impPath, "std/") {
		return strings.TrimSuffix(impPath, ".vela")
	}
	if fromStd && !strings.Contains(impPath, "/") {
		return "std/" + strings.TrimSuffix(impPath, ".vela")
	}
	baseDir := filepath.Dir(fromID)
	if strings.HasPrefix(fromID, "<") {
		baseDir, _ = os.Getwd()
	}
	joined := filepath.Join(baseDir, impPath)
	if !strings.HasSuffix(joined, ".vela") {
		joined += ".vela"
	}
	abs, err := filepath.Abs(joined)
	if err != nil {
		return ""
	}
	return abs
}

// Describe returns a short summary of loaded modules (helpful for diagnostics).
func (p *Program) Describe() string {
	parts := make([]string, len(p.Modules))
	for i, m := range p.Modules {
		parts[i] = m.ID
	}
	return fmt.Sprintf("modules(%d): %s", len(parts), strings.Join(parts, ", "))
}
