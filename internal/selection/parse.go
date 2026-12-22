package selection

import (
	"errors"
	"fmt"
	"maps"

	"go.starlark.net/resolve"
	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/query"
)

// parseSteps bounds the work of one selection's text.
const parseSteps = 100_000

// Parse evaluates one Starlark expression that makes a selection. It sees
// the builders and matchers only: no load, no outputs, no checks and no
// statements. An error starts with the line and column in the text.
func Parse(text string) (query.Expr, error) { return NewEnv().Parse(text, nil) }

// Parse is the function Parse with more names, such as those of the program
// that this environment ran. As in the program, a name of theirs hides a
// builder.
func (v *Env) Parse(text string, names sl.StringDict) (query.Expr, error) {
	globals := v.Builtins()
	maps.Copy(globals, names)
	th := &sl.Thread{Name: "selection", Print: func(*sl.Thread, string) {}}
	th.SetMaxExecutionSteps(parseSteps)
	v.uses = nil
	var got sl.Value
	err := v.Run(th, func() (err error) {
		got, err = sl.EvalOptions(&syntax.FileOptions{}, th, "", text, globals)
		return err
	})
	if len(v.uses) > 0 {
		// Whatever else went wrong came of this.
		u := v.uses[0]
		return nil, fmt.Errorf("%d:%d: %s", u.pos.Line, u.pos.Col, u.msg)
	}
	if err != nil {
		return nil, atPosition(err)
	}
	s, ok := got.(Selection)
	if !ok {
		return nil, fmt.Errorf("1:1: %s is not a selection such as span(name = \"GET\")", describe(got))
	}
	return s.Expr, nil
}

func describe(v sl.Value) string {
	switch v.(type) {
	case Matcher:
		return "a matcher"
	case sl.NoneType:
		return "None"
	}
	return "a " + v.Type()
}

// atPosition is err as "line:column: message", without the backtrace that
// a file needs.
func atPosition(err error) error {
	at := func(pos syntax.Position, msg string) error {
		return fmt.Errorf("%d:%d: %s", pos.Line, pos.Col, msg)
	}
	var (
		syn  syntax.Error
		res  resolve.ErrorList
		eval *sl.EvalError
	)
	switch {
	case errors.As(err, &syn):
		return at(syn.Pos, syn.Msg)
	case errors.As(err, &res):
		return at(res[0].Pos, res[0].Msg)
	case errors.As(err, &eval):
		// The innermost call that is in the text, not in a builtin.
		for i := range eval.CallStack {
			if pos := eval.CallStack.At(i).Pos; pos.Line > 0 {
				return at(pos, eval.Msg)
			}
		}
		return errors.New(eval.Msg)
	}
	return err
}
