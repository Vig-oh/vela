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
	Name  string
	Arity int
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
		if !x.HasRest {
			args := make([]pat, len(x.Elems))
			for i, el := range x.Elems {
				args[i] = lowerPat(el, nil, lookup)
			}
			return pat{ctor: fmt.Sprintf("list#%d", len(x.Elems)), args: args}
		}
		return pat{ctor: fmt.Sprintf("list>=%d", len(x.Elems))}
	case *ast.CtorPat:
		name := x.Name
		if x.Qual != "" {
			name = x.Qual + "." + x.Name
		}
		// Normalize unqualified names against known constructors of ty if available.
		arity := len(x.Fields)
		if ctors, finite := lookup(ty); finite {
			for _, c := range ctors {
				if c.Name == name || c.Name == x.Name || strings.HasSuffix(c.Name, "."+x.Name) {
					name = c.Name
					arity = c.Arity
					break
				}
			}
		}
		args := make([]pat, arity)
		for i := range args {
			if i < len(x.Fields) {
				args[i] = lowerPat(x.Fields[i].Pat, nil, lookup)
			} else {
				args[i] = wild()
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
		case "Int", "Float", "Char", "String", "Bytes", "List", "Map", "Set":
			return nil, false
		}
	}
	if tup, ok := ty.(*types.Tuple); ok {
		return []CtorInfo{{Name: fmt.Sprintf("tuple#%d", len(tup.Elems)), Arity: len(tup.Elems)}}, true
	}
	return lookup(ty)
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
		ctors, finite := ctorUniverse(colTypes[0], lookup)
		used := headCtors(matrix)
		if finite && allPresent(ctors, used) {
			for _, c := range ctors {
				specMat := specializeMatrix(matrix, c.Name, c.Arity)
				specRow := append(repeatWild(c.Arity), row[1:]...)
				specTypes := append(repeatNilType(c.Arity), colTypes[1:]...)
				if useful(specMat, specRow, specTypes, lookup) {
					return true
				}
			}
			return false
		}
		defMat := defaultMatrix(matrix)
		return useful(defMat, row[1:], colTypes[1:], lookup)
	}
	specMat := specializeMatrix(matrix, first.ctor, len(first.args))
	specRow := append(append([]pat{}, first.args...), row[1:]...)
	specTypes := append(repeatNilType(len(first.args)), colTypes[1:]...)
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
	ctors, finite := ctorUniverse(colTypes[0], lookup)
	used := headCtors(matrix)
	if finite && allPresent(ctors, used) {
		for _, c := range ctors {
			specMat := specializeMatrix(matrix, c.Name, c.Arity)
			specTypes := append(repeatNilType(c.Arity), colTypes[1:]...)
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
