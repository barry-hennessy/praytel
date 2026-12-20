package table_test

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/table"
	"github.com/barry-hennessy/praytel/internal/view"
)

// These property tests state what the reference manual promises of a
// table, and check it on generated runs and queries (see
// internal/proptest).

// anyColumns are one to four of the fields the generated spans have.
func anyColumns(t *rapid.T) []string {
	fields := []string{"span:name", "span:component", "span:status", "span:duration", "k", "n", "flag"}
	return rapid.SliceOfNDistinct(rapid.SampledFrom(fields), 1, 4, rapid.ID[string]).Draw(t, "columns")
}

// theTable is the table of a run: its header, then its rows.
func theTable(t *rapid.T, run proptest.Run, q query.Expr, columns []string) (header string, rows []string) {
	v, err := table.New(query.Format(q), columns, false)
	if err != nil {
		t.Fatalf("table of %s with columns %v: %v", query.Format(q), columns, err)
	}
	lines := v.Render(run.Forest(), view.Viewport{})
	return lines[0], lines[1:]
}

// "Rows are sorted, so a table can be a golden": the same run gives the
// same table, whatever order its events arrived in.
func TestPropATableDoesNotDependOnArrivalOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.CompleteRun(t)
		sameRun := run.InAnotherOrder(t)
		q, columns := proptest.AnyQuery(t), anyColumns(t)

		_, rows := theTable(t, run, q, columns)
		_, sameRows := theTable(t, sameRun, q, columns)

		if !slices.Equal(rows, sameRows) {
			t.Fatalf("table of %s\none order:\n%s\nanother order:\n%s\nevents:\n%s\nin the other order:\n%s",
				query.Format(q), strings.Join(rows, "\n"), strings.Join(sameRows, "\n"), run, sameRun)
		}
		if !slices.IsSorted(rows) {
			t.Fatalf("table of %s is not sorted:\n%s", query.Format(q), strings.Join(rows, "\n"))
		}
	})
}

// A table "writes one row per selected span, with the fields of its
// columns: tab-separated under a header".
func TestPropATableHasOneRowForEachSelectedSpan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		q, columns := proptest.AnyQuery(t), anyColumns(t)

		header, rows := theTable(t, run, q, columns)

		selected := 0
		for _, trace := range query.TracesOf(run.Forest()) {
			selected += len(query.Eval(q, trace).Spans)
		}
		if len(rows) != selected {
			t.Fatalf("%s selects %d spans, but the table has %d rows:\n%s\nevents:\n%s",
				query.Format(q), selected, len(rows), strings.Join(rows, "\n"), run)
		}
		if header != strings.Join(columns, "\t") {
			t.Fatalf("header %q for columns %v", header, columns)
		}
		for _, row := range rows {
			if cells := strings.Split(row, "\t"); len(cells) != len(columns) {
				t.Fatalf("row %q has %d cells for %d columns", row, len(cells), len(columns))
			}
		}
	})
}
