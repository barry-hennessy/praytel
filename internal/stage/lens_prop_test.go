package stage_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/render/tui"
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/stage"
	"github.com/barry-hennessy/praytel/internal/view"
)

// These properties are the rules of the where lens: it shows what the query
// selects and no other span, each below its nearest ancestor on show.

func anyWhereStageAndARun(t *rapid.T) aWhereStageAndARun {
	q := proptest.AnyQuery(t)
	return aWhereStageAndARun{query: q, stage: stage.Where(q), run: proptest.AnyRun(t)}
}

// keysOf are the spans that r shows, without the ones that stand in for a
// span that never arrived or never was.
func keysOf(r projection.Reader) map[domain.SpanKey]bool {
	out := map[domain.SpanKey]bool{}
	for sp := range r.Spans() {
		if !sp.Synthetic && !sp.Declared {
			out[domain.SpanKey{TraceID: sp.TraceID, SpanID: sp.ID}] = true
		}
	}
	return out
}

// "The spans in the output of where(s) are the spans in s and no other
// span", and those of where(path(m)) are the path view of m. The reference
// evaluator says what they are.
func TestPropWhereShowsTheSelectionOnly(t *testing.T) {
	proptest.Check(t, anyWhereStageAndARun, func(t *rapid.T, g aWhereStageAndARun) {
		forest := g.run.Forest()
		selected, path := map[domain.SpanKey]bool{}, map[domain.SpanKey]bool{}
		for id := range forest.TraceIDs() {
			spans := proptest.Reference(g.query, forest, id).Spans
			for s := range spans {
				selected[domain.SpanKey{TraceID: id, SpanID: s}] = true
			}
			for s := range proptest.ReferencePath(forest, id, spans) {
				path[domain.SpanKey{TraceID: id, SpanID: s}] = true
			}
		}

		if got := keysOf(g.stage.Lens(forest)); !maps.Equal(got, selected) {
			t.Fatalf("where(%s) shows %v, want %v\nevents:\n%s", selection.Format(g.query), got, selected, g.run)
		}
		if got := keysOf(stage.Where(query.Path{X: g.query}).Lens(forest)); !maps.Equal(got, path) {
			t.Fatalf("where(path(%s)) shows %v, want %v\nevents:\n%s", selection.Format(g.query), got, path, g.run)
		}
	})
}

// "Each line with … has a removed span between it and its shown parent, and
// each line with no … has none", and the shown parent is the nearest
// ancestor on show.
func TestPropAMarkIsWhereSpansAreHidden(t *testing.T) {
	proptest.Check(t, anyWhereStageAndARunWithoutCycles, func(t *rapid.T, g aWhereStageAndARun) {
		forest := g.run.Forest()
		shown := g.stage.Lens(forest)
		marks := 0
		for sp := range shown.Spans() {
			var hidden, missing int
			at := forest.Span(sp.TraceID, sp.ID)
			for at = forest.Span(at.TraceID, at.ParentID); at != nil && shown.Span(at.TraceID, at.ID) == nil; at = forest.Span(at.TraceID, at.ParentID) {
				hidden++
				if at.Declared {
					break // nobody knows what is above it
				}
			}
			top := forest.Span(sp.TraceID, sp.ID)
			for i := 0; i < hidden; i++ {
				top = forest.Span(top.TraceID, top.ParentID)
			}
			if top.ParentID != "" && forest.Span(top.TraceID, top.ParentID) == nil || top.Declared {
				missing++
			}
			want := ""
			switch {
			case missing > 0:
				want = forest.Span(sp.TraceID, sp.ID).ParentID
			case at != nil:
				want = at.ID
			}
			marked := missing == 0 && at != nil && hidden > 0
			if sp.ParentID != want || sp.Elided != marked {
				t.Fatalf("where(%s): %s/%s shows below %q, marked %t; want %q, %t\nevents:\n%s",
					selection.Format(g.query), sp.TraceID, sp.ID, sp.ParentID, sp.Elided, want, marked, g.run)
			}
			if marked {
				marks++
			}
		}
		if tree := drawTree(shown); strings.Count(tree, "… ") != marks {
			t.Fatalf("where(%s): %d marks, want %d\n%s\nevents:\n%s", selection.Format(g.query), strings.Count(tree, "… "), marks, tree, g.run)
		}
	})
}

// aRunAndAnExtraSpan is a run and the same run with one more span between
// a span and its parent. The query does not select the extra span.
type aRunAndAnExtraSpan struct {
	aWhereStageAndARun
	longer        proptest.Run
	child, parent domain.SpanKey
}

func anyRunAndAnExtraSpan(t *rapid.T) aRunAndAnExtraSpan {
	run := proptest.CompleteRun(t)
	var links []int
	for i, ev := range run.Events {
		if _, ok := ev.(domain.SpanParentLinked); ok {
			links = append(links, i)
		}
	}
	if len(links) == 0 {
		t.Skip("no span has a parent")
	}
	at := rapid.SampledFrom(links).Draw(t, "link")
	link := run.Events[at].(domain.SpanParentLinked)
	extra := domain.SpanUpserted{TraceID: link.TraceID, SpanID: "extra", Name: "extra"}
	q := proptest.QueryOneSpanDecides(t)
	if query.Matches(q, &projection.Span{ID: extra.SpanID, TraceID: extra.TraceID, Name: extra.Name}) {
		t.Skip("the query selects the extra span")
	}
	events := slices.Clone(run.Events[:at])
	events = append(events, extra,
		domain.SpanParentLinked{TraceID: link.TraceID, SpanID: "extra", ParentSpanID: link.ParentSpanID},
		domain.SpanParentLinked{TraceID: link.TraceID, SpanID: link.SpanID, ParentSpanID: "extra"},
		domain.SpanClosed{TraceID: link.TraceID, SpanID: "extra"})
	events = append(events, run.Events[at+1:]...)
	return aRunAndAnExtraSpan{
		aWhereStageAndARun: aWhereStageAndARun{query: q, stage: stage.Where(q), run: run},
		longer:             proptest.Run{Events: events},
		child:              domain.SpanKey{TraceID: link.TraceID, SpanID: link.SpanID},
		parent:             domain.SpanKey{TraceID: link.TraceID, SpanID: link.ParentSpanID},
	}
}

// "Add a span that the selection does not match between two kept spans. The
// output of where(s) does not change", but for one mark: a span that was
// directly below its parent is not now.
func TestPropAnExtraSpanAddsNoLine(t *testing.T) {
	draw := func(r projection.Reader) string {
		v := tui.NewSnapshotView(tui.SnapshotOptions{Tree: true, Graph: true, Logs: true})
		return strings.Join(v.Render(r, view.Viewport{}), "\n")
	}
	proptest.Check(t, anyRunAndAnExtraSpan, func(t *rapid.T, g aRunAndAnExtraSpan) {
		shown := g.stage.Lens(g.run.Forest())
		before, after := draw(shown), draw(g.stage.Lens(g.longer.Forest()))
		if keys := keysOf(shown); keys[g.child] && keys[g.parent] {
			if n, m := strings.Count(before, "… "), strings.Count(after, "… "); m != n+1 {
				t.Fatalf("%d marks, then %d", n, m)
			}
			before, after = strings.ReplaceAll(before, "… ", ""), strings.ReplaceAll(after, "… ", "")
		}
		if before != after {
			t.Fatalf("where(%s)\nbefore:\n%s\nwith a span between %v and %v:\n%s\nevents:\n%s",
				selection.Format(g.query), before, g.parent, g.child, after, g.run)
		}
	})
}

// "The output does not depend on the arrival order of events."
func TestPropWhereDoesNotDependOnArrivalOrder(t *testing.T) {
	type inTwoOrders struct {
		aWhereStageAndARun
		sameRun proptest.Run
	}
	given := func(t *rapid.T) inTwoOrders {
		q, run := proptest.AnyQuery(t), proptest.CompleteRun(t)
		return inTwoOrders{aWhereStageAndARun{query: q, stage: stage.Where(q), run: run}, run.InAnotherOrder(t)}
	}
	proptest.Check(t, given, func(t *rapid.T, g inTwoOrders) {
		one, other := drawTree(g.stage.Lens(g.run.Forest())), drawTree(g.stage.Lens(g.sameRun.Forest()))
		if one != other {
			t.Fatalf("where(%s)\none order:\n%s\nanother:\n%s\nevents:\n%s\nin the other order:\n%s",
				selection.Format(g.query), one, other, g.run, g.sameRun)
		}
	})
}
