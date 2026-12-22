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
			got := query.Eval(query.Path{X: g.a}, tr).Spans

			if want := proptest.ReferencePath(g.forest, trace, selected.Spans); !maps.Equal(got, want) {
				g.broken(t, trace, "the path view of %s is [%s], want [%s]", show(selected), ids(got), ids(want))
			}
		}
	})
}

// oneSpan selects the span with this ID. No builder does; the evaluator
// can.
func oneSpan(id string) query.Expr {
	return query.Select{Kind: query.KindSpan, Pred: &query.Cmp{
		Field: query.Field{Scope: "span", Intrinsic: true, Name: "id"}, Op: query.Eq, Value: query.Value{Kind: query.String, S: id},
	}}
}

// "An item is in a << b if and only if a >> b, with that item as the only a,
// is not empty."
func TestPropAboveIsTheOtherSideOfBelow(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		a, above := g.selects(g.a), g.selects(query.Above{X: g.a, Below: g.b})
		for trace, tr := range g.traces {
			for id := range a[trace].Spans {
				below := query.Eval(query.Desc{Anc: oneSpan(id), Kid: g.b}, tr)
				if above[trace].Spans[id] == below.Empty() {
					g.broken(t, trace, "%s in A << B is %t, and %s >> B is %s", id, above[trace].Spans[id], id, show(below))
				}
			}
			if !within(above[trace], a[trace]) {
				g.broken(t, trace, "A << B has more than A: %s", show(above[trace]))
			}
		}
	})
}

// "a.before(b) is the mirror of b.after(a): one is not empty if and only if
// the other is not empty, for each parent."
func TestPropBeforeIsTheMirrorOfAfter(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		before, after := g.selects(query.Before{X: g.a, Later: g.b}), g.selects(query.After{Prev: g.a, Next: g.b})
		for trace, tr := range g.traces {
			parents := func(r query.Result) map[string]bool {
				out := map[string]bool{}
				for id := range r.Spans {
					out[tr.Span(id).ParentID] = true
				}
				return out
			}
			if b, a := parents(before[trace]), parents(after[trace]); !maps.Equal(b, a) {
				g.broken(t, trace, "A.before(B) has siblings below [%s], B.after(A) below [%s]", ids(b), ids(a))
			}
		}
	})
}

// "within(a) is a | a >> span(), path(a) is a | a >> span() | span() << a,
// and between(a, b) is
// (a | a >> span()) & (b | span() << b)."
func TestPropTheShorthandsAreTheirLongForms(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		all := query.Select{Kind: query.KindSpan}
		within := query.Either{L: g.a, R: query.Desc{Anc: g.a, Kid: all}}
		reaches := query.Either{L: g.b, R: query.Above{X: all, Below: g.b}}
		for name, forms := range map[string][2]query.Expr{
			"within(A)":     {query.Within{X: g.a}, within},
			"path(A)":       {query.Path{X: g.a}, query.Either{L: within, R: query.Above{X: all, Below: g.a}}},
			"between(A, B)": {query.Between{From: g.a, To: g.b}, query.Inter{L: within, R: reaches}},
		} {
			short, long := g.selects(forms[0]), g.selects(forms[1])
			for trace := range g.traces {
				if !same(short[trace], long[trace]) {
					g.broken(t, trace, "%s is %s\nits long form is %s", name, show(short[trace]), show(long[trace]))
				}
			}
		}
	})
}
