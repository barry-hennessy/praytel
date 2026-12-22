package starlark

import (
	"fmt"
	"strings"

	sl "go.starlark.net/starlark"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// table(selection, columns = [...]) is the table view: one row for each
// selected span, with the fields of its columns ("name", "duration",
// "attrs.test.name", …; see selection.Column).
func (c *compiler) tableFn(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var sv sl.Value
	var cols *sl.List
	if err := sl.UnpackArgs(b.Name(), args, kwargs, "selection", &sv, "columns", &cols); err != nil {
		return nil, err
	}
	e, err := c.env.Of(b.Name(), sv)
	if err != nil {
		return nil, err
	}
	var columns []string
	for col := range cols.Elements() {
		s, ok := sl.AsString(col)
		if !ok {
			return nil, fmt.Errorf("%s: a column is a string, not a %s", b.Name(), col.Type())
		}
		if _, err := selection.Column(s); err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name(), err)
		}
		columns = append(columns, s)
	}
	q := selection.Format(e)
	return &part{
		view: &plan.View{Kind: plan.ViewTable, Select: q, Columns: columns},
		desc: []string{fmt.Sprintf("table(%s, columns = [%s])", q, strings.Join(columns, ", "))},
	}, nil
}
