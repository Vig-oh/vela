// Package exhaust implements Maranget's pattern-matching usefulness matrix
// algorithm for exhaustiveness checking, missing-pattern synthesis, and
// unreachable-arm detection.
package exhaust

import (
	"fmt"
	"strings"

	"vela/internal/ast"
	"vela/internal/types"
)

// CtorInfo describes one constructor of a finite algebraic type.
type CtorInfo struct {
	Name       string
	Arity      int
	FieldNames []string
	FieldTypes []types.Type
}

// TypeLookup supplies finite constructor sets for sum types and records.
type TypeLookup func(t types.Type) (ctors []CtorInfo, finite bool)

// Result holds the exhaustiveness report for a match expression.
type Result struct {
	Exhaustive  bool
	Missing     string // concrete example missing pattern, e.g. "AppError.InvalidAmount(_)"
	Unreachable []int  // 0-based indices of redundant match arms
}

// pat is a simplified internal pattern for Maranget's matrix algorithm.
type pat struct {
	wild bool
	ctor string // constructor key: "Some", "true", "()", "tuple#2", literal repr
	args []pat
	or   []pat
}

func wild() pat { return pat{wild: true} }

// Check analyzes a match expression's arms against scrutType.
func Check(scrutType types.Type, arms []ast.MatchArm, lookup TypeLookup) Result {
	var matrix [][]pat
	var unreachable []int

	for i, arm := range arms {
		p := lowerPat(arm.Pat, scrutType, lookup)
		if !useful(matrix, []pat{p}, []types.Type{scrutType}, lookup) {
			unreachable = append(unreachable, i)
		}
		// Guards can evaluate to false at runtime, so guarded arms do not cover the pattern space.
		if arm.Guard == nil {
			matrix = append(matrix, []pat{p})
		}
	}

	witness, missing := findWitness(matrix, []types.Type{scrutType}, lookup)
	if missing {
		return Result{
			Exhaustive:  false,
			Missing:     formatPat(witness[0]),
			Unreachable: unreachable,
		}
	}
	return Result{
		Exhaustive:  true,
		Unreachable: unreachable,
	}
}

func lowerPat(p ast.Pattern, ty types.Type, lookup TypeLookup) pat {
	switch x := p.(type) {
	case *ast.WildPat, *ast.VarPat:
		return wild()
	case *ast.AsPat:
		return lowerPat(x.Pat, ty, lookup)
	case *ast.OrPat:
		return pat{or: []pat{lowerPat(x.Left, ty, lookup), lowerPat(x.Right, ty, lookup)}}
	case *ast.LitPat:
		switch v := x.Value.(type) {
		case *ast.BoolLit:
			if v.Value {
				return pat{ctor: "true"}
			}
			return pat{ctor: "false"}
		case *ast.UnitLit:
			return pat{ctor: "()"}
		case *ast.IntLit:
			return pat{ctor: fmt.Sprintf("%d", v.Value)}
		case *ast.FloatLit:
			return pat{ctor: v.Raw}
		case *ast.CharLit:
			return pat{ctor: fmt.Sprintf("%q", string(v.Value))}
		case *ast.StringLit:
			return pat{ctor: fmt.Sprintf("%q", v.Value)}
		}
		return wild()
	case *ast.TuplePat:
		args := make([]pat, len(x.Elems))
		var elemTypes []types.Type
		if tup, ok := types.Prune(ty).(*types.Tuple); ok {
			elemTypes = tup.Elems
		}
		for i, el := range x.Elems {
			var et types.Type
			if i < len(elemTypes) {
				et = elemTypes[i]
			}
			args[i] = lowerPat(el, et, lookup)
		}
		return pat{ctor: fmt.Sprintf("tuple#%d", len(x.Elems)), args: args}
	case *ast.ListPat:
		var elemTy types.Type
		if con, ok := types.Prune(ty).(*types.Con); ok && con.Name == "List" && len(con.Args) == 1 {
			elemTy = con.Args[0]
		}
		if !x.HasRest {
			args := make([]pat, len(x.Elems))
			for i, el := range x.Elems {
				args[i] = lowerPat(el, elemTy, lookup)
			}
			return pat{ctor: fmt.Sprintf("list#%d", len(x.Elems)), args: args}
		}
		if len(x.Elems) == 0 {
			// `[..rest]` matches every list!
			return wild()
		}
		return pat{ctor: fmt.Sprintf("list>=%d", len(x.Elems))}
	case *ast.CtorPat:
		name := x.Name
		if x.Qual != "" {
			name = x.Qual + "." + x.Name
		}
		arity := len(x.Fields)
		var matched *CtorInfo
		if ctors, finite := lookup(ty); finite {
			for i := range ctors {
				c := &ctors[i]
				if c.Name == name || c.Name == x.Name || strings.HasSuffix(c.Name, "."+x.Name) {
					name = c.Name
					arity = c.Arity
					matched = c
					break
				}
			}
		}
		args := make([]pat, arity)
		for i := range args {
			args[i] = wild()
		}
		for i, f := range x.Fields {
			idx := i
			if f.Name != "" && matched != nil {
				for j, fn := range matched.FieldNames {
					if fn == f.Name {
						idx = j
						break
					}
				}
			}
			if idx < arity {
				var fty types.Type
				if matched != nil && idx < len(matched.FieldTypes) {
					fty = matched.FieldTypes[idx]
				}
				args[idx] = lowerPat(f.Pat, fty, lookup)
			}
		}
		return pat{ctor: name, args: args}
	}
	return wild()
}

func ctorUniverse(ty types.Type, lookup TypeLookup) ([]CtorInfo, bool) {
	ty = types.Prune(ty)
	if ty == nil {
		return nil, false
	}
	if c, ok := ty.(*types.Con); ok {
		switch c.Name {
		case "Bool":
			return []CtorInfo{{Name: "true", Arity: 0}, {Name: "false", Arity: 0}}, true
		case "Unit":
			return []CtorInfo{{Name: "()", Arity: 0}}, true
		case "Int", "Float", "Char", "String", "Bytes", "Map", "Set":
			return nil, false
		}
	}
	if tup, ok := ty.(*types.Tuple); ok {
		return []CtorInfo{{Name: fmt.Sprintf("tuple#%d", len(tup.Elems)), Arity: len(tup.Elems), FieldTypes: tup.Elems}}, true
	}
	return lookup(ty)
}

func listRestCovers(matrix [][]pat) (covered bool, missing string) {
	// Check if matrix has list>=k and all exact lengths 0..k-1 are covered with wildcard elems.
	minRest := -1
	exact := map[int]bool{}
	var collect func(p pat)
	collect = func(p pat) {
		if p.wild {
			minRest = 0
			return
		}
		if len(p.or) > 0 {
			for _, alt := range p.or {
				collect(alt)
			}
			return
		}
		if strings.HasPrefix(p.ctor, "list>=") {
			var k int
			if _, err := fmt.Sscanf(p.ctor, "list>=%d", &k); err == nil {
				if minRest < 0 || k < minRest {
					minRest = k
				}
			}
		} else if strings.HasPrefix(p.ctor, "list#") {
			allWild := true
			for _, a := range p.args {
				if !a.wild {
					allWild = false
					break
				}
			}
			if allWild {
				var k int
				if _, err := fmt.Sscanf(p.ctor, "list#%d", &k); err == nil {
					exact[k] = true
				}
			}
		}
	}
	for _, row := range matrix {
		if len(row) > 0 {
			collect(row[0])
		}
	}
	if minRest < 0 {
		return false, ""
	}
	for i := 0; i < minRest; i++ {
		if !exact[i] {
			if i == 0 {
				return false, "[]"
			}
			return false, "[" + strings.TrimSuffix(strings.Repeat("_, ", i), ", ") + "]"
		}
	}
	return true, ""
}

func isListType(ty types.Type) bool {
	con, ok := types.Prune(ty).(*types.Con)
	return ok && con.Name == "List"
}

func ctorFieldTypes(c CtorInfo) []types.Type {
	if len(c.FieldTypes) == c.Arity {
		return c.FieldTypes
	}
	return repeatNilType(c.Arity)
}

func useful(matrix [][]pat, row []pat, colTypes []types.Type, lookup TypeLookup) bool {
	if len(matrix) == 0 {
		return true
	}
	if len(row) == 0 {
		return false
	}
	first := row[0]
	if len(first.or) > 0 {
		for _, alt := range first.or {
			nr := append([]pat{alt}, row[1:]...)
			if useful(matrix, nr, colTypes, lookup) {
				return true
			}
		}
		return false
	}
	if first.wild {
		if isListType(colTypes[0]) {
			if ok, _ := listRestCovers(matrix); ok {
				return false
			}
		}
		ctors, finite := ctorUniverse(colTypes[0], lookup)
		used := headCtors(matrix)
		if finite && allPresent(ctors, used) {
			for _, c := range ctors {
				specMat := specializeMatrix(matrix, c.Name, c.Arity)
				specRow := append(repeatWild(c.Arity), row[1:]...)
				specTypes := append(append([]types.Type{}, ctorFieldTypes(c)...), colTypes[1:]...)
				if useful(specMat, specRow, specTypes, lookup) {
					return true
				}
			}
			return false
		}
		defMat := defaultMatrix(matrix)
		return useful(defMat, row[1:], colTypes[1:], lookup)
	}
	// Exact list#n is subsumed if list>=k (k <= n) already exists in matrix!
	if strings.HasPrefix(first.ctor, "list#") {
		var n int
		if _, err := fmt.Sscanf(first.ctor, "list#%d", &n); err == nil {
			for _, mr := range matrix {
				if len(mr) == 0 {
					continue
				}
				if strings.HasPrefix(mr[0].ctor, "list>=") {
					var k int
					if _, err := fmt.Sscanf(mr[0].ctor, "list>=%d", &k); err == nil && k <= n {
						if !useful([][]pat{mr[1:]}, row[1:], colTypes[1:], lookup) {
							return false
						}
					}
				}
			}
		}
	}
	var ftypes []types.Type
	if ctors, finite := ctorUniverse(colTypes[0], lookup); finite {
		for _, c := range ctors {
			if c.Name == first.ctor {
				ftypes = ctorFieldTypes(c)
				break
			}
		}
	}
	if len(ftypes) < len(first.args) {
		ftypes = repeatNilType(len(first.args))
	}
	specMat := specializeMatrix(matrix, first.ctor, len(first.args))
	specRow := append(append([]pat{}, first.args...), row[1:]...)
	specTypes := append(append([]types.Type{}, ftypes[:len(first.args)]...), colTypes[1:]...)
	return useful(specMat, specRow, specTypes, lookup)
}

func findWitness(matrix [][]pat, colTypes []types.Type, lookup TypeLookup) ([]pat, bool) {
	if len(colTypes) == 0 {
		if len(matrix) == 0 {
			return nil, true
		}
		return nil, false
	}
	if len(matrix) == 0 {
		return repeatWild(len(colTypes)), true
	}
	if isListType(colTypes[0]) {
		if ok, miss := listRestCovers(matrix); ok {
			return nil, false
		} else if miss != "" {
			return append([]pat{{ctor: miss}}, repeatWild(len(colTypes)-1)...), true
		}
	}
	ctors, finite := ctorUniverse(colTypes[0], lookup)
	used := headCtors(matrix)
	if finite && allPresent(ctors, used) {
		for _, c := range ctors {
			specMat := specializeMatrix(matrix, c.Name, c.Arity)
			specTypes := append(append([]types.Type{}, ctorFieldTypes(c)...), colTypes[1:]...)
			if w, ok := findWitness(specMat, specTypes, lookup); ok {
				return append([]pat{{ctor: c.Name, args: w[:c.Arity]}}, w[c.Arity:]...), true
			}
		}
		return nil, false
	}
	defMat := defaultMatrix(matrix)
	w, ok := findWitness(defMat, colTypes[1:], lookup)
	if !ok {
		return nil, false
	}
	if finite {
		for _, c := range ctors {
			if !used[c.Name] {
				return append([]pat{{ctor: c.Name, args: repeatWild(c.Arity)}}, w...), true
			}
		}
	}
	return append([]pat{wild()}, w...), true
}

func headCtors(matrix [][]pat) map[string]bool {
	used := map[string]bool{}
	var collect func(p pat)
	collect = func(p pat) {
		if p.wild {
			return
		}
		if len(p.or) > 0 {
			for _, alt := range p.or {
				collect(alt)
			}
			return
		}
		used[p.ctor] = true
	}
	for _, row := range matrix {
		if len(row) > 0 {
			collect(row[0])
		}
	}
	return used
}

func allPresent(ctors []CtorInfo, used map[string]bool) bool {
	if len(ctors) == 0 {
		return false
	}
	for _, c := range ctors {
		if !used[c.Name] {
			return false
		}
	}
	return true
}

func specializeMatrix(matrix [][]pat, ctor string, arity int) [][]pat {
	var out [][]pat
	for _, row := range matrix {
		if len(row) == 0 {
			continue
		}
		out = append(out, specializeRow(row, ctor, arity)...)
	}
	return out
}

func specializeRow(row []pat, ctor string, arity int) [][]pat {
	h := row[0]
	rest := row[1:]
	if len(h.or) > 0 {
		var out [][]pat
		for _, alt := range h.or {
			out = append(out, specializeRow(append([]pat{alt}, rest...), ctor, arity)...)
		}
		return out
	}
	if h.wild {
		return [][]pat{append(repeatWild(arity), rest...)}
	}
	if h.ctor == ctor {
		args := h.args
		if len(args) < arity {
			padded := make([]pat, arity)
			copy(padded, args)
			for i := len(args); i < arity; i++ {
				padded[i] = wild()
			}
			args = padded
		}
		return [][]pat{append(append([]pat{}, args[:arity]...), rest...)}
	}
	return nil
}

func defaultMatrix(matrix [][]pat) [][]pat {
	var out [][]pat
	for _, row := range matrix {
		if len(row) == 0 {
			continue
		}
		out = append(out, defaultRow(row)...)
	}
	return out
}

func defaultRow(row []pat) [][]pat {
	h := row[0]
	rest := row[1:]
	if len(h.or) > 0 {
		var out [][]pat
		for _, alt := range h.or {
			out = append(out, defaultRow(append([]pat{alt}, rest...))...)
		}
		return out
	}
	if h.wild {
		return [][]pat{rest}
	}
	return nil
}

func repeatWild(n int) []pat {
	out := make([]pat, n)
	for i := range out {
		out[i] = wild()
	}
	return out
}

func repeatNilType(n int) []types.Type {
	return make([]types.Type, n)
}

func formatPat(p pat) string {
	if p.wild {
		return "_"
	}
	if strings.HasPrefix(p.ctor, "tuple#") {
		parts := make([]string, len(p.args))
		for i, a := range p.args {
			parts[i] = formatPat(a)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	if len(p.args) == 0 {
		return p.ctor
	}
	parts := make([]string, len(p.args))
	for i, a := range p.args {
		parts[i] = formatPat(a)
	}
	return p.ctor + "(" + strings.Join(parts, ", ") + ")"
}
