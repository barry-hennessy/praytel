package selection

import (
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/query"
)

// Matcher is a condition on one field: match(re), ge(500), exists() and
// the rest, joined with ~, & and |. Its predicate names no field yet; a
// selector copies it for the field it is given for.
type Matcher struct {
	pred query.Pred
	env  *Env
	// nodes is the size of pred, bounded as a selection is.
	nodes int
}

var (
	_ sl.HasBinary = Matcher{}
	_ sl.HasUnary  = Matcher{}
)

func (m Matcher) String() string        { return formatMatcher(m.pred, precLowest, false) }
func (m Matcher) Type() string          { return "matcher" }
func (m Matcher) Freeze()               {}
func (m Matcher) Hash() (uint32, error) { return 0, errors.New("unhashable: matcher") }

// Truth is asked by and, or, not and if, which do not work on a matcher.
func (m Matcher) Truth() sl.Bool {
	m.env.UsedAsBool("matcher", m.String())
	return sl.True
}

// Unary: ~m holds on each record where m does not, also one without the
// field. It is the only negation, and ~~m is m.
func (m Matcher) Unary(op syntax.Token) (sl.Value, error) {
	if op != syntax.TILDE {
		return nil, nil
	}
	if not, ok := m.pred.(query.PNot); ok {
		return Matcher{pred: not.P, env: m.env, nodes: m.nodes}, nil
	}
	return Matcher{pred: query.PNot{P: m.pred}, env: m.env, nodes: m.nodes + 1}, nil
}

// Binary: m & n (both hold) and m | n (either holds), on one field.
func (m Matcher) Binary(op syntax.Token, y sl.Value, side sl.Side) (sl.Value, error) {
	n, ok := y.(Matcher)
	if !ok {
		if op == syntax.AMP || op == syntax.PIPE {
			if _, isSel := y.(Selection); isSel {
				return nil, errors.New("a matcher is a condition on one field, such as span(duration = longer_than(\"1s\")); it does not join with a selection")
			}
		}
		return nil, nil
	}
	l, r := m, n
	if side == sl.Right {
		l, r = r, l
	}
	size := l.nodes + r.nodes + 1
	if size > maxNodes {
		return nil, fmt.Errorf("a matcher of more than %d parts", maxNodes)
	}
	switch op {
	case syntax.AMP:
		return Matcher{pred: query.PAnd{L: l.pred, R: r.pred}, env: m.env, nodes: size}, nil
	case syntax.PIPE:
		return Matcher{pred: query.POr{L: l.pred, R: r.pred}, env: m.env, nodes: size}, nil
	}
	return nil, nil
}

func (v *Env) matcher(p query.Pred) sl.Value { return Matcher{pred: p, env: v, nodes: 1} }

func (v *Env) existsFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	if err := sl.UnpackArgs(b.Name(), args, kwargs); err != nil {
		return nil, err
	}
	return v.matcher(query.Exists{}), nil
}

// compareFn is eq, gt, ge, lt or le.
func (v *Env) compareFn(op query.Op) builtinFn {
	return func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var x sl.Value
		if err := sl.UnpackArgs(b.Name(), args, kwargs, "value", &x); err != nil {
			return nil, err
		}
		if t, ok := x.(sl.Bool); ok {
			return v.matcher(&query.Cmp{Op: op, Value: query.Value{Kind: query.Bool, B: bool(t)}}), nil
		}
		val, err := value(x)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name(), err)
		}
		return v.matcher(&query.Cmp{Op: op, Value: val}), nil
	}
}

func (v *Env) matchFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	return v.textMatcher(b, args, kwargs, "pattern", query.Re, func(s string) (string, error) { return s, nil })
}

func (v *Env) globFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	return v.textMatcher(b, args, kwargs, "pattern", query.Re, query.GlobRegexp)
}

func (v *Env) containsFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	return v.textMatcher(b, args, kwargs, "text", query.Contains, func(s string) (string, error) { return s, nil })
}

func (v *Env) textMatcher(b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple, param string, op query.Op, conv func(string) (string, error)) (sl.Value, error) {
	var s string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, param, &s); err != nil {
		return nil, err
	}
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("%s: the text is not UTF-8", b.Name())
	}
	s, err := conv(s)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	return v.matcher(&query.Cmp{Op: op, Value: query.Value{Kind: query.String, S: s}}), nil
}

// durationFn is longer_than("200ms") or shorter_than("1s").
func (v *Env) durationFn(op query.Op) builtinFn {
	return func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var text string
		if err := sl.UnpackArgs(b.Name(), args, kwargs, "duration", &text); err != nil {
			return nil, err
		}
		d, err := time.ParseDuration(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name(), err)
		}
		return v.matcher(&query.Cmp{Op: op, Value: query.Value{Kind: query.Duration, I: int64(d)}}), nil
	}
}

// value reads a literal or a variable. A bool is refused here: eq and the
// orders take it before.
func value(x sl.Value) (query.Value, error) {
	switch x := x.(type) {
	case variable:
		return query.Value{Kind: query.Arith, E: x.e}, nil
	case sl.String:
		if !utf8.ValidString(string(x)) {
			return query.Value{}, errors.New("the text is not UTF-8")
		}
		return query.Value{Kind: query.String, S: string(x)}, nil
	case sl.Int:
		i, ok := x.Int64()
		if !ok {
			return query.Value{}, errors.New("integer out of range")
		}
		return query.Value{Kind: query.Int, I: i}, nil
	case sl.Float:
		return query.Value{Kind: query.Float, F: float64(x)}, nil
	}
	return query.Value{}, fmt.Errorf("a value is a string, a number or a variable, not a %s", x.Type())
}

// pred is the condition that field f holds what x says: a literal, a
// variable or a matcher.
func pred(f query.Field, x sl.Value) (query.Pred, error) {
	switch x := x.(type) {
	case Matcher:
		return onField(x.pred, f)
	case sl.Bool:
		// not match("x") is a bool: almost always what happened here.
		return nil, fmt.Errorf("a bare bool is not a condition: negate a matcher with ~, as in ~match(\"x\"), and compare a bool with eq(%s)", x)
	}
	val, err := value(x)
	if err != nil {
		return nil, fmt.Errorf("a condition is a string, a number, a variable or a matcher, not a %s", x.Type())
	}
	return onField(&query.Cmp{Op: query.Eq, Value: val}, f)
}

// onField is a copy of p with every comparison on f. query.Check fills in
// a comparison, so each field needs its own.
func onField(p query.Pred, f query.Field) (query.Pred, error) {
	switch p := p.(type) {
	case *query.Cmp:
		c := &query.Cmp{Field: f, Op: p.Op, Value: p.Value}
		if query.IsDuration(f) && c.Value.Kind == query.String && c.Op != query.Re && c.Op != query.Contains {
			d, err := time.ParseDuration(c.Value.S)
			if err != nil {
				return nil, fmt.Errorf("a duration is text such as \"200ms\", not %q", c.Value.S)
			}
			c.Value = query.Value{Kind: query.Duration, I: int64(d)}
		}
		return c, nil
	case query.Exists:
		return query.Exists{Field: f}, nil
	case query.PNot:
		x, err := onField(p.P, f)
		return query.PNot{P: x}, err
	case query.PAnd:
		l, lerr := onField(p.L, f)
		r, rerr := onField(p.R, f)
		return query.PAnd{L: l, R: r}, errors.Join(lerr, rerr)
	case query.POr:
		l, lerr := onField(p.L, f)
		r, rerr := onField(p.R, f)
		return query.POr{L: l, R: r}, errors.Join(lerr, rerr)
	}
	return nil, fmt.Errorf("unknown predicate %T", p)
}
