// Package types defines Vela's type representations, set-based Rémy effect rows,
// Hindley-Milner unification, generalization, and human-friendly pretty-printing.
package types

import (
	"fmt"
	"sort"
	"strings"
)

// Type is implemented by every semantic type.
type Type interface {
	typeMarker()
	String() string
}

// Var is a mutable unification variable (union-find cell).
type Var struct {
	ID    int
	Level int
	Link  Type // nil if unbound
	Name  string
}

func (v *Var) typeMarker()    {}
func (v *Var) String() string { return Pretty(v) }

// Con is a named type constructor (e.g. Int, String, List, Option, UserId, Order).
type Con struct {
	Name string
	Args []Type
}

func (c *Con) typeMarker()    {}
func (c *Con) String() string { return Pretty(c) }

// Tuple is a fixed-length product type (A, B, ...).
type Tuple struct {
	Elems []Type
}

func (t *Tuple) typeMarker()    {}
func (t *Tuple) String() string { return Pretty(t) }

// Fn is a function type fn(P1, ...) -> Ret ! Effects.
type Fn struct {
	Params  []Type
	Ret     Type
	Effects *Row // nil means pure
}

func (f *Fn) typeMarker()    {}
func (f *Fn) String() string { return Pretty(f) }

// Effect is a single effect label in an effect row (e.g. IO, Log, Store[UserId, Int]).
type Effect struct {
	Name string
	Args []Type
}

// Key returns a canonical structural key for set deduplication and ordering.
func (e Effect) Key() string {
	if len(e.Args) == 0 {
		return e.Name
	}
	parts := make([]string, len(e.Args))
	for i, a := range e.Args {
		parts[i] = Pretty(a)
	}
	return e.Name + "[" + strings.Join(parts, ", ") + "]"
}

// RowVar is a unification variable representing the tail of an open effect row.
type RowVar struct {
	ID    int
	Level int
	Link  *Row
	Name  string
}

// Row is a set-based Rémy-style effect row: {E1, E2, ... | Tail}.
type Row struct {
	Effects []Effect
	Tail    *RowVar // nil means closed row
}

// Built-in primitive constructors.
var (
	Int    = &Con{Name: "Int"}
	Float  = &Con{Name: "Float"}
	Bool   = &Con{Name: "Bool"}
	Char   = &Con{Name: "Char"}
	String = &Con{Name: "String"}
	Bytes  = &Con{Name: "Bytes"}
	Unit   = &Con{Name: "Unit"}
)

func ListOf(t Type) Type      { return &Con{Name: "List", Args: []Type{t}} }
func MapOf(k, v Type) Type    { return &Con{Name: "Map", Args: []Type{k, v}} }
func SetOf(t Type) Type       { return &Con{Name: "Set", Args: []Type{t}} }
func OptionOf(t Type) Type    { return &Con{Name: "Option", Args: []Type{t}} }
func ResultOf(t, e Type) Type { return &Con{Name: "Result", Args: []Type{t, e}} }
func TaskOf(t Type) Type      { return &Con{Name: "Task", Args: []Type{t}} }
func ChanOf(t Type) Type      { return &Con{Name: "Chan", Args: []Type{t}} }
func ScopeType() Type         { return &Con{Name: "Scope"} }
func RangeOf(t Type) Type     { return &Con{Name: "Range", Args: []Type{t}} }

// PureRow returns a fresh closed empty effect row.
func PureRow() *Row { return &Row{} }

// ClosedRow returns a deduplicated, sorted closed effect row.
func ClosedRow(effs ...Effect) *Row {
	return &Row{Effects: dedupEffects(effs)}
}

// Prune follows type variable links and returns the representative type.
func Prune(t Type) Type {
	if t == nil {
		return nil
	}
	if v, ok := t.(*Var); ok && v.Link != nil {
		v.Link = Prune(v.Link)
		return v.Link
	}
	return t
}

// PruneRow flattens linked row tails and deduplicates effects.
func PruneRow(r *Row) *Row {
	if r == nil {
		return PureRow()
	}
	var effs []Effect
	effs = append(effs, r.Effects...)
	tail := r.Tail
	for tail != nil && tail.Link != nil {
		effs = append(effs, tail.Link.Effects...)
		tail = tail.Link.Tail
	}
	return &Row{Effects: dedupEffects(effs), Tail: tail}
}

func effectCanonicalKey(e Effect) string {
	var sb strings.Builder
	sb.WriteString(e.Name)
	if len(e.Args) > 0 {
		sb.WriteByte('[')
		for i, a := range e.Args {
			if i > 0 {
				sb.WriteString(",")
			}
			writeTypeKey(&sb, a)
		}
		sb.WriteByte(']')
	}
	return sb.String()
}

func writeTypeKey(sb *strings.Builder, t Type) {
	t = Prune(t)
	if t == nil {
		sb.WriteString("Unit")
		return
	}
	switch x := t.(type) {
	case *Var:
		fmt.Fprintf(sb, "$v%d", x.ID)
	case *Con:
		sb.WriteString(x.Name)
		if len(x.Args) > 0 {
			sb.WriteByte('[')
			for i, a := range x.Args {
				if i > 0 {
					sb.WriteByte(',')
				}
				writeTypeKey(sb, a)
			}
			sb.WriteByte(']')
		}
	case *Tuple:
		sb.WriteByte('(')
		for i, a := range x.Elems {
			if i > 0 {
				sb.WriteByte(',')
			}
			writeTypeKey(sb, a)
		}
		sb.WriteByte(')')
	case *Fn:
		sb.WriteString("fn(")
		for i, p := range x.Params {
			if i > 0 {
				sb.WriteByte(',')
			}
			writeTypeKey(sb, p)
		}
		sb.WriteString(")->")
		writeTypeKey(sb, x.Ret)
		if x.Effects != nil {
			r := PruneRow(x.Effects)
			sb.WriteByte('!')
			for i, ef := range r.Effects {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString(effectCanonicalKey(ef))
			}
			if r.Tail != nil {
				fmt.Fprintf(sb, "|$r%d", r.Tail.ID)
			}
		}
	}
}

func dedupEffects(in []Effect) []Effect {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]Effect, len(in))
	for _, e := range in {
		seen[effectCanonicalKey(e)] = e
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]Effect, 0, len(keys))
	for _, k := range keys {
		out = append(out, seen[k])
	}
	return out
}

// Env generates fresh type and row variables with tracking levels.
type Env struct {
	nextID int
}

// FreshVar returns a new unbound type variable at the given level.
func (e *Env) FreshVar(level int) *Var {
	e.nextID++
	return &Var{ID: e.nextID, Level: level}
}

// FreshRowVar returns a new unbound effect row variable at the given level.
func (e *Env) FreshRowVar(level int) *RowVar {
	e.nextID++
	return &RowVar{ID: e.nextID, Level: level}
}

// FreshOpenRow returns an empty open effect row with a fresh tail variable.
func (e *Env) FreshOpenRow(level int) *Row {
	return &Row{Tail: e.FreshRowVar(level)}
}

// Occurs reports whether v appears free inside t (updating levels for soundness).
func Occurs(v *Var, t Type) bool {
	t = Prune(t)
	switch x := t.(type) {
	case *Var:
		if x == v {
			return true
		}
		if x.Level > v.Level {
			x.Level = v.Level
		}
		return false
	case *Con:
		for _, a := range x.Args {
			if Occurs(v, a) {
				return true
			}
		}
	case *Tuple:
		for _, a := range x.Elems {
			if Occurs(v, a) {
				return true
			}
		}
	case *Fn:
		for _, p := range x.Params {
			if Occurs(v, p) {
				return true
			}
		}
		if Occurs(v, x.Ret) {
			return true
		}
		if x.Effects != nil {
			r := PruneRow(x.Effects)
			for _, eff := range r.Effects {
				for _, a := range eff.Args {
					if Occurs(v, a) {
						return true
					}
				}
			}
			if r.Tail != nil && r.Tail.Level > v.Level {
				r.Tail.Level = v.Level
			}
		}
	}
	return false
}

// RowOccurs reports whether rv appears free inside r (preventing cyclic row tails).
func RowOccurs(rv *RowVar, r *Row) bool {
	if r == nil {
		return false
	}
	pr := PruneRow(r)
	if pr.Tail == rv {
		return true
	}
	for _, eff := range pr.Effects {
		for _, a := range eff.Args {
			if typeContainsRowVar(rv, a) {
				return true
			}
		}
	}
	return false
}

func typeContainsRowVar(rv *RowVar, t Type) bool {
	t = Prune(t)
	switch x := t.(type) {
	case *Con:
		for _, a := range x.Args {
			if typeContainsRowVar(rv, a) {
				return true
			}
		}
	case *Tuple:
		for _, a := range x.Elems {
			if typeContainsRowVar(rv, a) {
				return true
			}
		}
	case *Fn:
		for _, p := range x.Params {
			if typeContainsRowVar(rv, p) {
				return true
			}
		}
		if typeContainsRowVar(rv, x.Ret) {
			return true
		}
		return RowOccurs(rv, x.Effects)
	}
	return false
}

// Unify unifies two types destructively, returning a descriptive error on mismatch.
func (e *Env) Unify(a, b Type) error {
	a = Prune(a)
	b = Prune(b)
	if a == nil || b == nil {
		return nil
	}
	if av, ok := a.(*Var); ok {
		if bv, ok := b.(*Var); ok && av == bv {
			return nil
		}
		if Occurs(av, b) {
			return fmt.Errorf("infinite recursive type: %s occurs in %s", Pretty(av), Pretty(b))
		}
		av.Link = b
		return nil
	}
	if bv, ok := b.(*Var); ok {
		if Occurs(bv, a) {
			return fmt.Errorf("infinite recursive type: %s occurs in %s", Pretty(bv), Pretty(a))
		}
		bv.Link = a
		return nil
	}

	switch ax := a.(type) {
	case *Con:
		bx, ok := b.(*Con)
		if !ok || ax.Name != bx.Name || len(ax.Args) != len(bx.Args) {
			return fmt.Errorf("expected %s, found %s", Pretty(a), Pretty(b))
		}
		for i := range ax.Args {
			if err := e.Unify(ax.Args[i], bx.Args[i]); err != nil {
				return fmt.Errorf("in type argument %d of %s: %w", i+1, ax.Name, err)
			}
		}
		return nil
	case *Tuple:
		bx, ok := b.(*Tuple)
		if !ok || len(ax.Elems) != len(bx.Elems) {
			return fmt.Errorf("expected %s, found %s", Pretty(a), Pretty(b))
		}
		for i := range ax.Elems {
			if err := e.Unify(ax.Elems[i], bx.Elems[i]); err != nil {
				return fmt.Errorf("in tuple element %d: %w", i+1, err)
			}
		}
		return nil
	case *Fn:
		bx, ok := b.(*Fn)
		if !ok || len(ax.Params) != len(bx.Params) {
			return fmt.Errorf("expected %s, found %s", Pretty(a), Pretty(b))
		}
		for i := range ax.Params {
			if err := e.Unify(ax.Params[i], bx.Params[i]); err != nil {
				return fmt.Errorf("in parameter %d: %w", i+1, err)
			}
		}
		if err := e.Unify(ax.Ret, bx.Ret); err != nil {
			return fmt.Errorf("in return type: %w", err)
		}
		if err := e.UnifyRow(ax.Effects, bx.Effects); err != nil {
			return fmt.Errorf("in effects: %w", err)
		}
		return nil
	}
	return fmt.Errorf("expected %s, found %s", Pretty(a), Pretty(b))
}

type varLinkBackup struct {
	v     *Var
	link  Type
	level int
}

type rowLinkBackup struct {
	rv    *RowVar
	link  *Row
	level int
}

type trail struct {
	vars []varLinkBackup
	rows []rowLinkBackup
}

func (tr *trail) snapshot(t Type) {
	t = Prune(t)
	switch x := t.(type) {
	case *Var:
		tr.vars = append(tr.vars, varLinkBackup{v: x, link: x.Link, level: x.Level})
	case *Con:
		for _, a := range x.Args {
			tr.snapshot(a)
		}
	case *Tuple:
		for _, a := range x.Elems {
			tr.snapshot(a)
		}
	case *Fn:
		for _, p := range x.Params {
			tr.snapshot(p)
		}
		tr.snapshot(x.Ret)
		if x.Effects != nil {
			r := PruneRow(x.Effects)
			for _, ef := range r.Effects {
				for _, a := range ef.Args {
					tr.snapshot(a)
				}
			}
			if r.Tail != nil {
				tr.rows = append(tr.rows, rowLinkBackup{rv: r.Tail, link: r.Tail.Link, level: r.Tail.Level})
			}
		}
	}
}

func (tr *trail) rollback() {
	for i := len(tr.vars) - 1; i >= 0; i-- {
		tr.vars[i].v.Link = tr.vars[i].link
		tr.vars[i].v.Level = tr.vars[i].level
	}
	for i := len(tr.rows) - 1; i >= 0; i-- {
		tr.rows[i].rv.Link = tr.rows[i].link
		tr.rows[i].rv.Level = tr.rows[i].level
	}
}

// UnifyRow performs set-based Rémy-style row unification.
func (e *Env) UnifyRow(a, b *Row) error {
	ra := PruneRow(a)
	rb := PruneRow(b)
	if ra.Tail != nil && rb.Tail != nil && ra.Tail == rb.Tail && len(ra.Effects) == 0 && len(rb.Effects) == 0 {
		return nil
	}

	// Partition effects into shared, onlyA, onlyB by name (rolling back failed speculative unifications).
	bUsed := make([]bool, len(rb.Effects))
	var onlyA []Effect
	for _, ea := range ra.Effects {
		matched := false
		for j, eb := range rb.Effects {
			if bUsed[j] || ea.Name != eb.Name || len(ea.Args) != len(eb.Args) {
				continue
			}
			var tr trail
			for k := range ea.Args {
				tr.snapshot(ea.Args[k])
				tr.snapshot(eb.Args[k])
			}
			ok := true
			for k := range ea.Args {
				if err := e.Unify(ea.Args[k], eb.Args[k]); err != nil {
					ok = false
					break
				}
			}
			if ok {
				bUsed[j] = true
				matched = true
				break
			}
			tr.rollback()
		}
		if !matched {
			onlyA = append(onlyA, ea)
		}
	}
	var onlyB []Effect
	for j, eb := range rb.Effects {
		if !bUsed[j] {
			onlyB = append(onlyB, eb)
		}
	}

	if len(onlyA) == 0 && len(onlyB) == 0 {
		if ra.Tail == rb.Tail {
			return nil
		}
		if ra.Tail != nil && rb.Tail != nil {
			ra.Tail.Link = &Row{Tail: rb.Tail}
			return nil
		}
		if ra.Tail != nil {
			ra.Tail.Link = PureRow()
			return nil
		}
		if rb.Tail != nil {
			rb.Tail.Link = PureRow()
			return nil
		}
		return nil
	}

	if ra.Tail == nil && len(onlyB) > 0 {
		return fmt.Errorf("effect row %s does not allow effect(s) %s", FormatRow(ra), formatEffectList(onlyB))
	}
	if rb.Tail == nil && len(onlyA) > 0 {
		return fmt.Errorf("effect row %s does not allow effect(s) %s", FormatRow(rb), formatEffectList(onlyA))
	}

	if ra.Tail != nil && rb.Tail != nil {
		if ra.Tail == rb.Tail {
			return fmt.Errorf("recursive or mismatched effect row %s vs %s", FormatRow(ra), FormatRow(rb))
		}
		newA := &Row{Effects: onlyB}
		newB := &Row{Effects: onlyA}
		if RowOccurs(ra.Tail, newA) || RowOccurs(rb.Tail, newB) {
			return fmt.Errorf("infinite recursive effect row: %s vs %s", FormatRow(ra), FormatRow(rb))
		}
		lvl := ra.Tail.Level
		if rb.Tail.Level < lvl {
			lvl = rb.Tail.Level
		}
		rest := e.FreshRowVar(lvl)
		ra.Tail.Link = &Row{Effects: onlyB, Tail: rest}
		rb.Tail.Link = &Row{Effects: onlyA, Tail: rest}
		return nil
	}
	if ra.Tail != nil {
		target := &Row{Effects: onlyB}
		if RowOccurs(ra.Tail, target) {
			return fmt.Errorf("infinite recursive effect row: %s vs %s", FormatRow(ra), FormatRow(rb))
		}
		ra.Tail.Link = target
		return nil
	}
	target := &Row{Effects: onlyA}
	if RowOccurs(rb.Tail, target) {
		return fmt.Errorf("infinite recursive effect row: %s vs %s", FormatRow(ra), FormatRow(rb))
	}
	rb.Tail.Link = target
	return nil
}

// Scheme is a polymorphic type scheme: forall Vars, RowVars. Body.
type Scheme struct {
	Vars    []*Var
	RowVars []*RowVar
	Body    Type
}

// Mono wraps a monomorphic type as a Scheme.
func Mono(t Type) *Scheme { return &Scheme{Body: t} }

// Generalize quantifies all free type and row variables with Level > level.
func Generalize(t Type, level int) *Scheme {
	var tvs []*Var
	seenTV := map[*Var]bool{}
	var rvs []*RowVar
	seenRV := map[*RowVar]bool{}

	var collect func(ty Type)
	collect = func(ty Type) {
		ty = Prune(ty)
		switch x := ty.(type) {
		case *Var:
			if x.Level > level && !seenTV[x] {
				seenTV[x] = true
				tvs = append(tvs, x)
			}
		case *Con:
			for _, a := range x.Args {
				collect(a)
			}
		case *Tuple:
			for _, a := range x.Elems {
				collect(a)
			}
		case *Fn:
			for _, p := range x.Params {
				collect(p)
			}
			collect(x.Ret)
			if x.Effects != nil {
				r := PruneRow(x.Effects)
				for _, eff := range r.Effects {
					for _, a := range eff.Args {
						collect(a)
					}
				}
				if r.Tail != nil && r.Tail.Level > level && !seenRV[r.Tail] {
					seenRV[r.Tail] = true
					rvs = append(rvs, r.Tail)
				}
			}
		}
	}
	collect(t)
	return &Scheme{Vars: tvs, RowVars: rvs, Body: t}
}

// Instantiate replaces quantified variables in s with fresh variables at level.
func (e *Env) Instantiate(s *Scheme, level int) Type {
	if s == nil {
		return e.FreshVar(level)
	}
	if len(s.Vars) == 0 && len(s.RowVars) == 0 {
		return s.Body
	}
	tvMap := make(map[*Var]*Var, len(s.Vars))
	for _, v := range s.Vars {
		tvMap[v] = e.FreshVar(level)
	}
	rvMap := make(map[*RowVar]*RowVar, len(s.RowVars))
	for _, rv := range s.RowVars {
		rvMap[rv] = e.FreshRowVar(level)
	}
	return substType(s.Body, tvMap, rvMap)
}

func substType(t Type, tvMap map[*Var]*Var, rvMap map[*RowVar]*RowVar) Type {
	t = Prune(t)
	switch x := t.(type) {
	case *Var:
		if nv, ok := tvMap[x]; ok {
			return nv
		}
		return x
	case *Con:
		if len(x.Args) == 0 {
			return x
		}
		args := make([]Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = substType(a, tvMap, rvMap)
		}
		return &Con{Name: x.Name, Args: args}
	case *Tuple:
		elems := make([]Type, len(x.Elems))
		for i, a := range x.Elems {
			elems[i] = substType(a, tvMap, rvMap)
		}
		return &Tuple{Elems: elems}
	case *Fn:
		params := make([]Type, len(x.Params))
		for i, p := range x.Params {
			params[i] = substType(p, tvMap, rvMap)
		}
		ret := substType(x.Ret, tvMap, rvMap)
		var effs *Row
		if x.Effects != nil {
			r := PruneRow(x.Effects)
			ne := make([]Effect, len(r.Effects))
			for i, ef := range r.Effects {
				args := make([]Type, len(ef.Args))
				for j, a := range ef.Args {
					args[j] = substType(a, tvMap, rvMap)
				}
				ne[i] = Effect{Name: ef.Name, Args: args}
			}
			nt := r.Tail
			if nt != nil {
				if mapped, ok := rvMap[nt]; ok {
					nt = mapped
				}
			}
			effs = &Row{Effects: ne, Tail: nt}
		}
		return &Fn{Params: params, Ret: ret, Effects: effs}
	}
	return t
}

// Pretty renders a type with friendly variable names (a, b, c, ...).
func Pretty(t Type) string {
	tvNames := map[*Var]string{}
	rvNames := map[*RowVar]string{}
	return prettyRec(t, tvNames, rvNames)
}

func prettyRec(t Type, tvNames map[*Var]string, rvNames map[*RowVar]string) string {
	t = Prune(t)
	if t == nil {
		return "Unit"
	}
	switch x := t.(type) {
	case *Var:
		if x.Name != "" {
			return x.Name
		}
		if n, ok := tvNames[x]; ok {
			return n
		}
		idx := len(tvNames)
		n := string(rune('a' + (idx % 26)))
		if idx >= 26 {
			n = fmt.Sprintf("t%d", idx)
		}
		tvNames[x] = n
		return n
	case *Con:
		if len(x.Args) == 0 {
			return x.Name
		}
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			parts[i] = prettyRec(a, tvNames, rvNames)
		}
		return x.Name + "[" + strings.Join(parts, ", ") + "]"
	case *Tuple:
		parts := make([]string, len(x.Elems))
		for i, a := range x.Elems {
			parts[i] = prettyRec(a, tvNames, rvNames)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *Fn:
		parts := make([]string, len(x.Params))
		for i, p := range x.Params {
			parts[i] = prettyRec(p, tvNames, rvNames)
		}
		ret := prettyRec(x.Ret, tvNames, rvNames)
		base := "fn(" + strings.Join(parts, ", ") + ") -> " + ret
		if x.Effects != nil {
			r := PruneRow(x.Effects)
			if len(r.Effects) > 0 || r.Tail != nil {
				base += " ! " + formatRowRec(r, tvNames, rvNames)
			}
		}
		return base
	}
	return "?"
}

// FormatRow formats an effect row cleanly.
func FormatRow(r *Row) string {
	return formatRowRec(PruneRow(r), map[*Var]string{}, map[*RowVar]string{})
}

// FormatEffectsAnnotation formats concrete effects as a ready-to-paste `! {...}` annotation.
func FormatEffectsAnnotation(effs []Effect) string {
	d := dedupEffects(effs)
	if len(d) == 0 {
		return ""
	}
	if len(d) == 1 {
		return "! " + d[0].Key()
	}
	return "! {" + formatEffectList(d) + "}"
}

func formatEffectList(effs []Effect) string {
	parts := make([]string, len(effs))
	for i, e := range effs {
		parts[i] = e.Key()
	}
	return strings.Join(parts, ", ")
}

func formatRowRec(r *Row, tvNames map[*Var]string, rvNames map[*RowVar]string) string {
	var parts []string
	for _, e := range r.Effects {
		if len(e.Args) == 0 {
			parts = append(parts, e.Name)
		} else {
			ap := make([]string, len(e.Args))
			for i, a := range e.Args {
				ap[i] = prettyRec(a, tvNames, rvNames)
			}
			parts = append(parts, e.Name+"["+strings.Join(ap, ", ")+"]")
		}
	}
	if r.Tail == nil {
		if len(parts) == 0 {
			return "{}"
		}
		if len(parts) == 1 {
			return parts[0]
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	tailName := r.Tail.Name
	if tailName == "" {
		if n, ok := rvNames[r.Tail]; ok {
			tailName = n
		} else {
			tailName = fmt.Sprintf("e%d", len(rvNames))
			rvNames[r.Tail] = tailName
		}
	}
	if len(parts) == 0 {
		return "{" + tailName + "}"
	}
	return "{" + strings.Join(parts, ", ") + " | " + tailName + "}"
}
