package table_test

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/table"
	"github.com/barry-hennessy/praytel/internal/view"
)

// These property tests state what the reference manual promises of a
// table, and check it on generated runs and queries. Each is written as
// proptest.Check(t, setup, test): the setup function above a test draws
// its case, and the test runs the code and then checks the result.

// aTable is a table view of a query with some columns, and a run for it.
type aTable struct {
	query   query.Expr
	columns []string
	view    *table.View
	run     proptest.Run
}

// aTableOfARunInTwoOrders adds the same run with its events in another
// order.
type aTableOfARunInTwoOrders struct {
	aTable
	sameRun proptest.Run
}

// aTableOf draws a query and one to four of the fields the generated
// spans have as columns.
func aTableOf(t *rapid.T, run proptest.Run) aTable {
	fields := []string{"name", "component", "status", "duration", "id", "trace_duration", "resource.svc", "attrs.k", "attrs.n", "attrs.flag"}
	g := aTable{
		query:   proptest.AnyQuery(t),
		columns: rapid.SliceOfNDistinct(rapid.SampledFrom(fields), 1, 4, rapid.ID[string]).Draw(t, "columns"),
		run:     run,
	}
	var err error
	if g.view, err = table.New(selection.Format(g.query), g.columns, false); err != nil {
		t.Fatalf("table of %s with columns %v: %v", selection.Format(g.query), g.columns, err)
	}
	return g
}

func anyTableOfAnyRun(t *rapid.T) aTable { return aTableOf(t, proptest.AnyRun(t)) }

func anyTableOfACompleteRunInTwoOrders(t *rapid.T) aTableOfARunInTwoOrders {
	run := proptest.CompleteRun(t)
	return aTableOfARunInTwoOrders{aTable: aTableOf(t, run), sameRun: run.InAnotherOrder(t)}
}

// of is the table of a run: its header, then its rows.
func (g aTable) of(run proptest.Run) (header string, rows []string) {
	lines := g.view.Render(run.Forest(), view.Viewport{})
	return lines[0], lines[1:]
}

// spansSelected counts the spans the table's query selects in the run.
func (g aTable) spansSelected() int {
	n := 0
	for _, trace := range query.TracesOf(g.run.Forest()) {
		n += len(query.Eval(g.query, trace).Spans)
	}
	return n
}

// "Rows are sorted, so a table can be a golden": the same run gives the
// same table, whatever order its events arrived in.
func TestPropATableDoesNotDependOnArrivalOrder(t *testing.T) {
	proptest.Check(t, anyTableOfACompleteRunInTwoOrders, func(t *rapid.T, g aTableOfARunInTwoOrders) {
		_, rows := g.of(g.run)
		_, sameRows := g.of(g.sameRun)

		if !slices.Equal(rows, sameRows) {
			t.Fatalf("table of %s\none order:\n%s\nanother order:\n%s\nevents:\n%s\nin the other order:\n%s",
				selection.Format(g.query), strings.Join(rows, "\n"), strings.Join(sameRows, "\n"), g.run, g.sameRun)
		}
		if !slices.IsSorted(rows) {
			t.Fatalf("table of %s is not sorted:\n%s", selection.Format(g.query), strings.Join(rows, "\n"))
		}
	})
}

// A table "writes one row per selected span, with the fields of its
// columns: tab-separated under a header".
func TestPropATableHasOneRowForEachSelectedSpan(t *testing.T) {
	proptest.Check(t, anyTableOfAnyRun, func(t *rapid.T, g aTable) {
		header, rows := g.of(g.run)

		if selected := g.spansSelected(); len(rows) != selected {
			t.Fatalf("%s selects %d spans, but the table has %d rows:\n%s\nevents:\n%s",
				selection.Format(g.query), selected, len(rows), strings.Join(rows, "\n"), g.run)
		}
		if header != strings.Join(g.columns, "\t") {
			t.Fatalf("header %q for columns %v", header, g.columns)
		}
		for _, row := range rows {
			if cells := strings.Split(row, "\t"); len(cells) != len(g.columns) {
				t.Fatalf("row %q has %d cells for %d columns", row, len(cells), len(g.columns))
			}
		}
	})
}
