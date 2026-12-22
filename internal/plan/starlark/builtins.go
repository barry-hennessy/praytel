package starlark

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// part is an output or a piece of one. The | operator joins parts; an
// output has stages, exactly one view, one trigger and one sink.
type part struct {
	env    *selection.Env
	stages []plan.Stage
	view   *plan.View
	emit   plan.Trigger
	sink   *plan.Sink
	exit   bool
	desc   []string
}

var (
	_ sl.Value     = (*part)(nil)
	_ sl.HasBinary = (*part)(nil)
)

func (p *part) String() string        { return strings.Join(p.desc, " | ") }
func (p *part) Type() string          { return "output" }
func (p *part) Freeze()               {}
func (p *part) Hash() (uint32, error) { return 0, errors.New("unhashable: output") }

// Truth is asked by and, or, not and if, which do not work on an output.
func (p *part) Truth() sl.Bool {
	p.env.UsedAsBool("output", p.String())
	return sl.True
}

// Binary joins two parts with |.
func (p *part) Binary(op syntax.Token, y sl.Value, side sl.Side) (sl.Value, error) {
	if op != syntax.PIPE {
		return nil, nil // not handled
	}
	if _, ok := y.(selection.Selection); ok {
		return nil, errors.New("a selection is not part of an output: use where(selection)")
	}
	q, ok := y.(*part)
	if !ok {
		return nil, nil
	}
	a, b := p, q
	if side == sl.Right {
		a, b = q, p
	}
	return join(a, b)
}

func join(a, b *part) (*part, error) {
	out := &part{
		env:    a.env,
		stages: slices.Concat(a.stages, b.stages),
		exit:   a.exit || b.exit,
		desc:   slices.Concat(a.desc, b.desc),
	}
	var err error
	if out.view, err = one("view", a.view, b.view); err != nil {
		return nil, err
	}
	if out.sink, err = one("sink", a.sink, b.sink); err != nil {
		return nil, err
	}
	switch {
	case a.emit != "" && b.emit != "":
		return nil, errors.New("an output has one trigger")
	case a.emit != "":
		out.emit = a.emit
	default:
		out.emit = b.emit
	}
	return out, nil
}

func one[T any](what string, a, b *T) (*T, error) {
	if a != nil && b != nil {
		return nil, fmt.Errorf("an output has one %s", what)
	}
	if a != nil {
		return a, nil
	}
	return b, nil
}

// output is the plan output that p declares.
func (p *part) output() (plan.Output, error) {
	var missing []string
	if p.view == nil {
		missing = append(missing, "a view")
	}
	if p.emit == "" {
		missing = append(missing, "a trigger")
	}
	if p.sink == nil {
		missing = append(missing, "a sink")
	}
	if len(missing) > 0 {
		return plan.Output{}, fmt.Errorf("output %q needs %s", p.String(), strings.Join(missing, ", "))
	}
	o := plan.Output{
		Name:   p.view.Kind,
		Stages: p.stages,
		View:   *p.view,
		Emit:   p.emit,
		Sink:   *p.sink,
	}
	if o.Sink.Kind == plan.SinkTUI && o.Sink.Pane != "" {
		o.Name = o.Sink.Pane
	}
	o.Sink.Exit = p.exit
	return o, nil
}

// builtins are what a script sees: the builders and matchers of
// internal/selection, and the parts of outputs and the checks.
func (c *compiler) builtins() sl.StringDict {
	out := c.env.Builtins()
	maps.Copy(out, sl.StringDict{
		// Views.
		"stream":   c.builtin("stream", viewFn(plan.ViewStream)),
		"tree":     c.builtin("tree", viewFn(plan.ViewTree)),
		"graph":    c.builtin("graph", viewFn(plan.ViewGraph)),
		"snapshot": c.builtin("snapshot", snapshotFn),
		"table":    c.builtin("table", c.tableFn),

		// Stages.
		"attrs":    c.builtin("attrs", attrsFn),
		"no_attrs": c.builtin("no_attrs", noAttrsFn),
		"where":    c.builtin("where", c.whereFn),

		// Triggers.
		"each":    &part{env: c.env, emit: plan.Each, desc: []string{"each"}},
		"tick":    &part{env: c.env, emit: plan.Tick, desc: []string{"tick"}},
		"settled": &part{env: c.env, emit: plan.Settled, desc: []string{"settled"}},
		"final":   &part{env: c.env, emit: plan.Final, desc: []string{"final"}},

		// Sinks.
		"stdout": &part{env: c.env, sink: &plan.Sink{Kind: plan.SinkStdout}, desc: []string{"stdout"}},
		"stderr": &part{env: c.env, sink: &plan.Sink{Kind: plan.SinkStderr}, desc: []string{"stderr"}},
		"file":   c.builtin("file", fileFn),
		"pane":   c.builtin("pane", paneFn),
		"exit":   &part{env: c.env, exit: true, desc: []string{"exit"}},

		// Statements.
		"output": c.builtin("output", outputFn),

		// Checks.
		"never":    c.builtin("never", c.neverSomeFn(plan.CheckNever)),
		"some":     c.builtin("some", c.neverSomeFn(plan.CheckSome)),
		"every":    c.builtin("every", c.everyFn),
		"at_least": c.builtin("at_least", c.countFn("at_least")),
		"at_most":  c.builtin("at_most", c.countFn("at_most")),
		"exactly":  c.builtin("exactly", c.countFn("exactly")),
		"always":   c.builtin("always", c.alwaysFn),
	})
	return out
}

type builtinFn func(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error)

// builtin is fn, whose parts of outputs belong to this run.
func (c *compiler) builtin(name string, fn builtinFn) *sl.Builtin {
	return sl.NewBuiltin(name, func(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		v, err := fn(th, b, args, kwargs)
		if p, ok := v.(*part); ok {
			p.env = c.env
		}
		return v, err
	})
}

func viewFn(kind string) builtinFn {
	return func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		if err := sl.UnpackArgs(b.Name(), args, kwargs); err != nil {
			return nil, err
		}
		return &part{view: &plan.View{Kind: kind}, desc: []string{kind + "()"}}, nil
	}
}

// snapshot(*sections, logs=False): the sections render in a fixed order,
// tree before graph, whatever order they are given in.
func snapshotFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var logs bool
	if err := sl.UnpackArgs(b.Name(), nil, kwargs, "logs?", &logs); err != nil {
		return nil, err
	}
	given := map[string]bool{}
	for _, a := range args {
		s, ok := sl.AsString(a)
		if !ok {
			return nil, fmt.Errorf("%s: a section is a string, not a %s", b.Name(), a.Type())
		}
		if s != plan.SectionTree && s != plan.SectionGraph {
			return nil, fmt.Errorf("%s: unknown section %q (want %q or %q)", b.Name(), s, plan.SectionTree, plan.SectionGraph)
		}
		given[s] = true
	}
	if len(given) == 0 {
		return nil, fmt.Errorf("%s: needs a section: %q, %q or both", b.Name(), plan.SectionTree, plan.SectionGraph)
	}
	var sections []string
	for _, s := range []string{plan.SectionTree, plan.SectionGraph} {
		if given[s] {
			sections = append(sections, s)
		}
	}
	return &part{
		view: &plan.View{Kind: plan.ViewSnapshot, Sections: sections, Logs: logs},
		desc: []string{fmt.Sprintf("snapshot(%s)", strings.Join(sections, ", "))},
	}, nil
}

func attrsFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var globs string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "globs?", &globs); err != nil {
		return nil, err
	}
	return &part{stages: []plan.Stage{{Kind: plan.StageAttrs, Globs: globs}}, desc: []string{fmt.Sprintf("attrs(%q)", globs)}}, nil
}

func noAttrsFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	if err := sl.UnpackArgs(b.Name(), args, kwargs); err != nil {
		return nil, err
	}
	return &part{stages: []plan.Stage{{Kind: plan.StageNoAttrs}}, desc: []string{"no_attrs()"}}, nil
}

func fileFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var p string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "path", &p); err != nil {
		return nil, err
	}
	return &part{sink: &plan.Sink{Kind: plan.SinkFile, Path: p}, desc: []string{fmt.Sprintf("file(%q)", p)}}, nil
}

func paneFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var name string
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "name", &name); err != nil {
		return nil, err
	}
	return &part{sink: &plan.Sink{Kind: plan.SinkTUI, Pane: name}, desc: []string{fmt.Sprintf("pane(%q)", name)}}, nil
}

// output(*outputs) declares outputs from a script with statements.
func outputFn(th *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	if len(kwargs) > 0 {
		return nil, fmt.Errorf("%s: takes no keyword arguments", b.Name())
	}
	c, ok := th.Local(collectorKey).(*compiler)
	if !ok {
		return nil, fmt.Errorf("%s: a module cannot declare outputs while it loads", b.Name())
	}
	pos := th.CallFrame(1).Pos
	for _, a := range args {
		if err := c.addValue(a, pos); err != nil {
			return nil, err
		}
	}
	return sl.None, nil
}
