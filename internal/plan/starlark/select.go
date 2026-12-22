package starlark

import (
	sl "go.starlark.net/starlark"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// where(s) keeps what the selection s selects.
func (c *compiler) whereFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var v sl.Value
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "selection", &v); err != nil {
		return nil, err
	}
	e, err := c.env.Of(b.Name(), v)
	if err != nil {
		return nil, err
	}
	q := selection.Format(e)
	return &part{stages: []plan.Stage{{Kind: plan.StageWhere, Query: q}}, desc: []string{"where(" + q + ")"}}, nil
}
