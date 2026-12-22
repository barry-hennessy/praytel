package query_test

import (
	"maps"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// These properties fix what a query tree means: the evaluator against a
// second one written from the rules (proptest.Reference), and the laws of
// the operators that the tests in prop_test.go do not state.

// aRunAndAQueryWithVariables is a run and a query that can use variables;
// each of them is bound.
func aRunAndAQueryWithVariables(t *rapid.T) aRunAndQueries {
	q := proptest.Query(t, proptest.Queries{Vars: rapid.Bool().Draw(t, "variables")})
	if query.CheckVars(q) != nil {
		t.Skip("validation rejects the query")
	}
	return aRunAndQueries{world: drawWorld(t), a: q}
}

func TestPropTheEvaluatorAgreesWithTheReference(t *testing.T) {
	proptest.Check(t, aRunAndAQueryWithVariables, func(t *rapid.T, g aRunAndQueries) {
		got := g.selects(g.a)

		for trace := range g.traces {
			if want := proptest.Reference(g.a, g.forest, trace); !same(got[trace], want) {
				g.broken(t, trace, "A selects %s\nthe reference says %s", show(got[trace]), show(want))
			}
		}
	})
}

// a | a = a, and De Morgan for ~.
func TestPropSetLaws(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		not := func(e query.Expr) query.Expr { return query.Not{X: e} }
		laws := map[string][2]query.Expr{
			"A | A = A":           {query.Either{L: g.a, R: g.a}, g.a},
			"A | B = B | A":       {query.Either{L: g.a, R: g.b}, query.Either{L: g.b, R: g.a}},
			"~(A & B) = ~A | ~B":  {not(query.Inter{L: g.a, R: g.b}), query.Either{L: not(g.a), R: not(g.b)}},
			"~(A | B) = ~A & ~B":  {not(query.Either{L: g.a, R: g.b}), query.Inter{L: not(g.a), R: not(g.b)}},
			"~~(A & ~B) = A & ~B": {not(not(query.Inter{L: g.a, R: not(g.b)})), query.Inter{L: g.a, R: not(g.b)}},
		}
		for law, sides := range laws {
			l, r := g.selects(sides[0]), g.selects(sides[1])
			for trace := range g.traces {
				if !same(l[trace], r[trace]) {
					g.broken(t, trace, "%s does not hold\nleft: %s\nright: %s", law, show(l[trace]), show(r[trace]))
				}
			}
		}
	})
}

// "The result does not depend on the order in which the events of a
// forest arrive."
func TestPropAQueryDoesNotDependOnArrivalOrder(t *testing.T) {
	type inTwoOrders struct {
		run, sameRun proptest.Run
		query        query.Expr
	}
	given := func(t *rapid.T) inTwoOrders {
		run := proptest.AnyRun(t)
		return inTwoOrders{run: run, sameRun: run.InAnotherOrder(t), query: proptest.AnyQuery(t)}
	}
	proptest.Check(t, given, func(t *rapid.T, g inTwoOrders) {
		one, other := query.TracesOf(g.run.Forest()), query.TracesOf(g.sameRun.Forest())

		for trace := range one {
			a, b := query.Eval(g.query, one[trace]), query.Eval(g.query, other[trace])
			if !same(a, b) {
				t.Fatalf("%s in trace %s\none order: %s\nanother: %s\nevents:\n%s\nother order:\n%s",
					selection.Format(g.query), trace, show(a), show(b), g.run, g.sameRun)
			}
		}
	})
}

// The path view of a selection is the spans selected, their ancestors and
// their descendants, and no other span.
func TestPropThePathViewIsTheMatchItsAncestorsAndItsDescendants(t *testing.T) {
	proptest.Check(t, aRunAndAQuery, func(t *rapid.T, g aRunAndQueries) {
		for trace, tr := range g.traces {
			selected := query.Eval(g.a, tr)
			got := tr.Path(selected)

			if want := proptest.ReferencePath(g.forest, trace, selected.Spans); !maps.Equal(got, want) {
				g.broken(t, trace, "the path view of %s is [%s], want [%s]", show(selected), ids(got), ids(want))
			}
		}
	})
}
