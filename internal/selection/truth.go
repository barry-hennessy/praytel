package selection

import (
	"errors"
	"fmt"
	"slices"

	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Starlark does not let a type change and, or and not: a and b is b if a is
// true, with no error. So a value of praytel's records each time that
// Starlark asks whether it is true, and the run ends with an error that says
// what to write. See design/STARLARK-QUERIES.md, "and, or and not".

// maxUses bounds how many uses an error lists.
const maxUses = 5

// boolUse is one use of a value as a boolean.
type boolUse struct {
	pos syntax.Position
	msg string
}

// Run calls f, which runs Starlark on th. A value that f uses as a boolean
// is then reported at its place in th's code. Runs nest: a script that loads
// a module runs that module on a thread of its own.
func (v *Env) Run(th *sl.Thread, f func() error) error {
	outer := v.thread
	v.thread = th
	defer func() { v.thread = outer }()
	return f()
}

// UsedAsBool records that Starlark asked whether a value is true. Each type
// of praytel's calls it in Truth, with what it is, such as "selection", and
// its text.
func (v *Env) UsedAsBool(what, text string) {
	if len(v.uses) >= maxUses {
		return
	}
	const most = 80
	if r := []rune(text); len(r) > most {
		text = string(r[:most]) + "…"
	}
	use := boolUse{
		pos: v.position(),
		msg: fmt.Sprintf("the %s %s is used as a boolean: and, or, not and if do not work on it; use &, | and ~", what, text),
	}
	if !slices.Contains(v.uses, use) {
		v.uses = append(v.uses, use)
	}
}

// position is where the running code is: the innermost call that is not a
// builtin such as bool().
func (v *Env) position() syntax.Position {
	if v.thread == nil {
		return syntax.Position{}
	}
	for i := range v.thread.CallStackDepth() {
		if pos := v.thread.CallFrame(i).Pos; pos.Line > 0 {
			return pos
		}
	}
	return syntax.Position{}
}

// BoolUses is an error that names each value the runs used as a boolean, or
// nil. Ask when the program has ended.
func (v *Env) BoolUses() error {
	var errs []error
	for _, u := range v.uses {
		errs = append(errs, fmt.Errorf("%s: %s", u.pos, u.msg))
	}
	return errors.Join(errs...)
}
