// Package selection is praytel's query language: Starlark builtins that
// make query trees. span(...) and log(...) select records, matchers such as
// ge(500) and contains("x") say what a field holds, and operators such as
// a >> b relate selections to each other. A script sees only these values;
// Go evaluates the tree they make (see internal/query).
//
// The package knows nothing of plans, so that everything which reads a
// selection (plan validation, stages, views, checks and the TUI) can use
// it. The builtins that make outputs and checks are in
// internal/plan/starlark. See design/STARLARK-QUERIES.md.
package selection

import (
	"errors"
	"fmt"

	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/query"
)

// Env makes the builtins of one run of Starlark, and records what the run
// does with their values that it must not (see UsedAsBool).
type Env struct {
	thread *sl.Thread // the running one
	uses   []boolUse
}

// NewEnv is the environment for one run.
func NewEnv() *Env { return &Env{} }

// Builtins are the builders and matchers. Each name is a new builtin, so a
// caller can add its own to the map.
func (v *Env) Builtins() sl.StringDict {
	out := sl.StringDict{}
	for name, fn := range map[string]builtinFn{
		// Selections.
		"span":    v.selectorFn(query.KindSpan),
		"log":     v.selectorFn(query.KindLog),
		"both":    v.twoFn("a", "b", func(a, b query.Expr) query.Expr { return query.Both{L: a, R: b} }),
		"within":  v.oneFn(func(a query.Expr) query.Expr { return query.Within{X: a} }),
		"path":    v.oneFn(func(a query.Expr) query.Expr { return query.Path{X: a} }),
		"between": v.twoFn("start", "end", func(a, b query.Expr) query.Expr { return query.Between{From: a, To: b} }),
		"count":   v.countFn,

		// Matchers.
		"exists":       v.existsFn,
		"eq":           v.compareFn(query.Eq),
		"gt":           v.compareFn(query.Gt),
		"ge":           v.compareFn(query.Ge),
		"lt":           v.compareFn(query.Lt),
		"le":           v.compareFn(query.Le),
		"match":        v.matchFn,
		"glob":         v.globFn,
		"contains":     v.containsFn,
		"longer_than":  v.durationFn(query.Gt),
		"shorter_than": v.durationFn(query.Lt),

		"var": v.varFn,
	} {
		out[name] = sl.NewBuiltin(name, fn)
	}
	return out
}

type builtinFn = func(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error)

// maxNodes bounds the size of one selection. Doubling a selection in a
// loop makes a tree too large to write or evaluate long before a script
// runs out of steps.
const maxNodes = 10_000

// Selection is a query as a Starlark value.
type Selection struct {
	Expr  query.Expr
	env   *Env
	nodes int
}

var (
	_ sl.HasBinary = Selection{}
	_ sl.HasUnary  = Selection{}
	_ sl.HasAttrs  = Selection{}
)

// String is for error messages and print().
func (s Selection) String() string        { return Format(s.Expr) }
func (s Selection) Type() string          { return "selection" }
func (s Selection) Freeze()               {}
func (s Selection) Hash() (uint32, error) { return 0, errors.New("unhashable: selection") }

// Truth is asked by and, or, not and if, which do not work on a selection.
func (s Selection) Truth() sl.Bool {
	s.env.UsedAsBool("selection", s.String())
	return sl.True
}

// selection is e, made of the selections parts.
func (v *Env) selection(e query.Expr, parts ...Selection) (sl.Value, error) {
	n := 1
	for _, p := range parts {
		n += p.nodes
	}
	if n > maxNodes {
		return nil, fmt.Errorf("a selection of more than %d parts", maxNodes)
	}
	return Selection{Expr: e, env: v, nodes: n}, nil
}

// Binary: a & b (items in both), a | b (items in either), a >> b (items of b
// below an item of a), a << b (items of a with an item of b below them).
func (s Selection) Binary(op syntax.Token, y sl.Value, side sl.Side) (sl.Value, error) {
	other, ok := y.(Selection)
	if !ok {
		return nil, nil
	}
	l, r := s, other
	if side == sl.Right {
		l, r = r, l
	}
	switch op {
	case syntax.AMP:
		return s.env.selection(query.Inter{L: l.Expr, R: r.Expr}, l, r)
	case syntax.PIPE:
		return s.env.selection(query.Either{L: l.Expr, R: r.Expr}, l, r)
	case syntax.GTGT:
		return s.env.selection(query.Desc{Anc: l.Expr, Kid: r.Expr}, l, r)
	case syntax.LTLT:
		return s.env.selection(query.Above{X: l.Expr, Below: r.Expr}, l, r)
	}
	return nil, nil
}

// Unary: ~a, the spans not in a.
func (s Selection) Unary(op syntax.Token) (sl.Value, error) {
	if op == syntax.TILDE {
		return s.env.selection(query.Not{X: s.Expr}, s)
	}
	return nil, nil
}

// AttrNames are the methods of a selection.
func (s Selection) AttrNames() []string { return []string{"after", "before", "child_of"} }

// Attr: b.child_of(a), the items of b whose parent is in a; b.after(a),
// the items of b with an earlier sibling in a; a.before(b), the items of a
// with a later sibling in b.
func (s Selection) Attr(name string) (sl.Value, error) {
	var relate func(other query.Expr) query.Expr
	switch name {
	case "child_of":
		relate = func(a query.Expr) query.Expr { return query.Child{Parent: a, Kid: s.Expr} }
	case "after":
		relate = func(a query.Expr) query.Expr { return query.After{Prev: a, Next: s.Expr} }
	case "before":
		relate = func(b query.Expr) query.Expr { return query.Before{X: s.Expr, Later: b} }
	default:
		return nil, nil
	}
	return sl.NewBuiltin(name, func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var v sl.Value
		if err := sl.UnpackArgs(b.Name(), args, kwargs, "other", &v); err != nil {
			return nil, err
		}
		other, err := s.env.of(b.Name(), v)
		if err != nil {
			return nil, err
		}
		return s.env.selection(relate(other.Expr), s, other)
	}), nil
}

// Of reads v as a selection for the builtin named fn.
func (v *Env) Of(fn string, x sl.Value) (query.Expr, error) {
	s, err := v.of(fn, x)
	return s.Expr, err
}

func (v *Env) of(fn string, x sl.Value) (Selection, error) {
	switch x := x.(type) {
	case Selection:
		return x, nil
	case sl.String:
		return Selection{}, fmt.Errorf("%s: a query is not text: make a selection such as span(name = \"GET\", status = \"error\")", fn)
	}
	return Selection{}, fmt.Errorf("%s: want a selection such as span(name = \"GET\"), not a %s", fn, x.Type())
}

// twoFn is a builder of two selections: both(a, b), the items of a and of b
// in a trace that has some of each, and between(a, b), the spans from an
// item of a down to an item of b.
func (v *Env) twoFn(first, second string, make func(a, b query.Expr) query.Expr) builtinFn {
	return func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var x, y sl.Value
		if err := sl.UnpackArgs(b.Name(), args, kwargs, first, &x, second, &y); err != nil {
			return nil, err
		}
		l, err := v.of(b.Name(), x)
		if err != nil {
			return nil, err
		}
		r, err := v.of(b.Name(), y)
		if err != nil {
			return nil, err
		}
		return v.selection(make(l.Expr, r.Expr), l, r)
	}
}

// oneFn is a builder of one selection: within(a), the items of a and the
// spans below them, and path(a), which has the spans above them too.
func (v *Env) oneFn(make func(a query.Expr) query.Expr) builtinFn {
	return func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var x sl.Value
		if err := sl.UnpackArgs(b.Name(), args, kwargs, "selection", &x); err != nil {
			return nil, err
		}
		s, err := v.of(b.Name(), x)
		if err != nil {
			return nil, err
		}
		return v.selection(make(s.Expr), s)
	}
}

// count(s, at_least = , at_most = , exactly = ): the items of s, in a trace
// that has that many of them. Both bounds make two counts.
func (v *Env) countFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var x sl.Value
	var least, most, exactly *int64
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "selection", &x,
		"at_least?", bound{&least}, "at_most?", bound{&most}, "exactly?", bound{&exactly}); err != nil {
		return nil, err
	}
	s, err := v.of(b.Name(), x)
	if err != nil {
		return nil, err
	}
	switch {
	case exactly != nil && (least != nil || most != nil):
		return nil, fmt.Errorf("%s: exactly is a bound on its own", b.Name())
	case exactly != nil:
		return v.selection(query.Count{X: s.Expr, Op: query.Eq, N: *exactly}, s)
	case least != nil && most != nil:
		if *least > *most {
			return nil, fmt.Errorf("%s: no number is at least %d and at most %d", b.Name(), *least, *most)
		}
		return v.selection(query.Inter{
			L: query.Count{X: s.Expr, Op: query.Ge, N: *least},
			R: query.Count{X: s.Expr, Op: query.Le, N: *most},
		}, s, s)
	case least != nil:
		return v.selection(query.Count{X: s.Expr, Op: query.Ge, N: *least}, s)
	case most != nil:
		return v.selection(query.Count{X: s.Expr, Op: query.Le, N: *most}, s)
	}
	return nil, fmt.Errorf("%s: needs a bound: at_least, at_most or exactly", b.Name())
}

// bound unpacks a number of items: an int from 0.
type bound struct{ n **int64 }

func (u bound) Unpack(x sl.Value) error {
	i, ok := x.(sl.Int)
	if !ok {
		return fmt.Errorf("got %s, want int", x.Type())
	}
	n, ok := i.Int64()
	if !ok || n < 0 {
		return fmt.Errorf("a count is from 0, not %s", i)
	}
	*u.n = &n
	return nil
}
