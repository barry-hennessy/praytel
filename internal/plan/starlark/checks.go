package starlark

import (
	"errors"
	"fmt"

	sl "go.starlark.net/starlark"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// A check is a call at the top level of a script (or in a function it
// calls) that adds the check to the plan, as a rule call does in a Bazel
// BUILD file. Each check is an output: the check view, the trigger settled
// (it judges each trace as it settles, and the run at the end), and an exit
// sink on stderr. See design/PIPELINE.md, "Checks".

func checkOutput(c plan.Check) plan.Output {
	return plan.Output{
		Name: c.Name,
		View: plan.View{Kind: plan.ViewCheck, Check: &c},
		Emit: plan.Settled,
		Sink: plan.Sink{Kind: plan.SinkStderr, Exit: true},
	}
}

// declare adds a check to the plan of the script running on th.
func (c *compiler) declare(th *sl.Thread, name string, spec plan.Check) (sl.Value, error) {
	if th.Local(collectorKey) == nil {
		return nil, fmt.Errorf("%s: a module cannot declare checks while it loads", name)
	}
	l := &located{out: checkOutput(spec), pos: th.CallFrame(1).Pos}
	c.outputs = append(c.outputs, l)
	return &check{env: c.env, spec: spec, decl: l}, nil
}

func statement(kind, args string, given string) string {
	if given != "" {
		return given
	}
	return kind + "(" + args + ")"
}

// never(s, name = "") and some(s, name = "").
func (c *compiler) neverSomeFn(kind string) builtinFn {
	return func(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var v sl.Value
		var name string
		if err := sl.UnpackArgs(b.Name(), args, kwargs, "selection", &v, "name?", &name); err != nil {
			return nil, err
		}
		e, err := c.env.Of(b.Name(), v)
		if err != nil {
			return nil, err
		}
		q := selection.Format(e)
		return c.declare(th, b.Name(), plan.Check{Kind: kind, Select: q, Name: statement(kind, q, name)})
	}
}

// check is a check that the script declared, as a value. A script has no
// use for one, except a count: at_least(n, s), at_most(n, s) and
// exactly(n, s) are checks over the whole run on their own, but given to
// every(has = ...) one bounds the items below each anchor instead, and every
// takes it over.
type check struct {
	env  *selection.Env
	spec plan.Check
	decl *located // nil in a module
}

func (c *check) String() string        { return c.spec.Name }
func (c *check) Type() string          { return "check" }
func (c *check) Freeze()               {}
func (c *check) Hash() (uint32, error) { return 0, errors.New("unhashable: check") }

// Truth is asked by and, or, not and if, which do not work on a check.
func (c *check) Truth() sl.Bool {
	c.env.UsedAsBool("check", c.String())
	return sl.True
}

func (c *compiler) countFn(op string) builtinFn {
	return func(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		var n int
		var v sl.Value
		var name string
		if err := sl.UnpackArgs(b.Name(), args, kwargs, "n", &n, "selection", &v, "name?", &name); err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, fmt.Errorf("%s: a count cannot be negative", b.Name())
		}
		e, err := c.env.Of(b.Name(), v)
		if err != nil {
			return nil, err
		}
		q := selection.Format(e)
		spec := plan.Check{
			Kind:   plan.CheckCount,
			Select: q,
			Count:  &plan.Count{Op: op, N: n},
			Name:   statement(op, fmt.Sprintf("%d, %s", n, q), name),
		}
		if th.Local(collectorKey) == nil {
			// A module can make one for a function to give to every().
			return &check{env: c.env, spec: spec}, nil
		}
		// Declared now, so it holds its place among the checks; every()
		// takes it back if it is given there.
		return c.declare(th, b.Name(), spec)
	}
}

// every(anchor, has = s or count, name = "").
func (comp *compiler) everyFn(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var av, hv sl.Value
	var name string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "anchor", &av, "has", &hv, "name?", &name); err != nil {
		return nil, err
	}
	anchor, err := comp.env.Of(b.Name()+": anchor", av)
	if err != nil {
		return nil, err
	}
	c := plan.Check{Kind: plan.CheckEvery, Anchor: selection.Format(anchor)}
	var has string
	if n, ok := hv.(*check); ok && n.spec.Count != nil && n.spec.Kind == plan.CheckCount {
		if n.decl != nil {
			n.decl.taken = true
		}
		c.Select, c.Count = n.spec.Select, n.spec.Count
		has = fmt.Sprintf("%s(%d, %s)", c.Count.Op, c.Count.N, c.Select)
	} else {
		sel, err := comp.env.Of(b.Name()+": has", hv)
		if err != nil {
			return nil, err
		}
		c.Select = selection.Format(sel)
		has = c.Select
	}
	c.Name = statement("every", c.Anchor+", has = "+has, name)
	return comp.declare(th, b.Name(), c)
}

// always(a, s, name = ""): each item of a is also in s. It is
// never(a & ~s) with a as the anchor.
func (comp *compiler) alwaysFn(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var av, sv sl.Value
	var name string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "anchor", &av, "selection", &sv, "name?", &name); err != nil {
		return nil, err
	}
	anchor, err := comp.env.Of(b.Name()+": anchor", av)
	if err != nil {
		return nil, err
	}
	sel, err := comp.env.Of(b.Name(), sv)
	if err != nil {
		return nil, err
	}
	c := plan.Check{Kind: plan.CheckAlways, Anchor: selection.Format(anchor), Select: selection.Format(sel)}
	c.Name = statement("always", c.Anchor+", "+c.Select, name)
	return comp.declare(th, b.Name(), c)
}
