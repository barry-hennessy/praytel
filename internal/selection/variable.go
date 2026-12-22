package selection

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/query"
)

// variable is var("x"), and arithmetic on variables: a value that a check
// binds in an anchor and uses below it. See query.Env.
type variable struct {
	e     *query.Expression
	env   *Env
	nodes int
}

var (
	_ sl.HasBinary = variable{}
	_ sl.HasUnary  = variable{}
)

func (v variable) String() string        { return formatArith(v.e, precLowest) }
func (v variable) Type() string          { return "variable" }
func (v variable) Freeze()               {}
func (v variable) Hash() (uint32, error) { return 0, errors.New("unhashable: variable") }

// Truth is asked by and, or, not and if, which do not work on a variable.
func (v variable) Truth() sl.Bool {
	v.env.UsedAsBool("variable", v.String())
	return sl.True
}

var arithOps = map[syntax.Token]byte{syntax.PLUS: '+', syntax.MINUS: '-', syntax.STAR: '*', syntax.SLASH: '/'}

// Binary: a variable with a number, a duration or another variable, either
// side.
func (v variable) Binary(op syntax.Token, y sl.Value, side sl.Side) (sl.Value, error) {
	o, ok := arithOps[op]
	if !ok {
		return nil, nil
	}
	other, err := v.operand(y)
	if err != nil {
		return nil, err
	}
	l, r := v, other
	if side == sl.Right {
		l, r = r, l
	}
	n := l.nodes + r.nodes + 1
	if n > maxNodes {
		return nil, fmt.Errorf("arithmetic of more than %d parts", maxNodes)
	}
	return variable{e: &query.Expression{Op: o, L: l.e, R: r.e}, env: v.env, nodes: n}, nil
}

// Unary: -x is 0 - x.
func (v variable) Unary(op syntax.Token) (sl.Value, error) {
	if op != syntax.MINUS {
		return nil, nil
	}
	return v.Binary(syntax.MINUS, sl.MakeInt(0), sl.Right)
}

func (v variable) operand(y sl.Value) (variable, error) {
	var num query.Value
	switch y := y.(type) {
	case variable:
		return y, nil
	case sl.Int:
		i, ok := y.Int64()
		if !ok {
			return variable{}, errors.New("integer out of range")
		}
		num = query.Value{Kind: query.Int, I: i}
	case sl.Float:
		num = query.Value{Kind: query.Float, F: float64(y)}
	case sl.String:
		d, err := time.ParseDuration(string(y))
		if err != nil {
			return variable{}, fmt.Errorf("arithmetic with a variable needs a number or a variable, or a duration such as \"200ms\", not %s", y)
		}
		num = query.Value{Kind: query.Duration, I: int64(d)}
	default:
		return variable{}, fmt.Errorf("arithmetic with a variable needs a number or a variable, not a %s", y.Type())
	}
	return variable{e: &query.Expression{Num: &num}, env: v.env, nodes: 1}, nil
}

func (v *Env) varFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var name string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "name", &name); err != nil {
		return nil, err
	}
	if name == "" || strings.ContainsFunc(name, func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		return nil, fmt.Errorf("%s: a name is letters, digits and _, not %q", b.Name(), name)
	}
	return variable{e: &query.Expression{Var: name}, env: v, nodes: 1}, nil
}
