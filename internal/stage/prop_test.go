package stage_test

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/render/tui"
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/stage"
	"github.com/barry-hennessy/praytel/internal/view"
)

// These property tests state the rules for stages in design/PIPELINE.md
// ("Rules" and "Stages") and the reference manual ("Queries"), and check
// them on generated runs, stages and queries. Each is written as
// proptest.Check(t, setup, test): the setup function above a test draws
// its case, and the test runs the code and then checks the result.

// aStageAndARun is a stage, as the plan gives it and built, and a run to
// send through it.
type aStageAndARun struct {
	spec  plan.Stage
	stage stage.Stage
	run   proptest.Run
}

func build(t *rapid.T, spec plan.Stage) stage.Stage {
	st, err := stage.Build(spec)
	if err != nil {
		t.Fatalf("stage %+v: %v", spec, err)
	}
	return st
}

func anyStageAndARun(t *rapid.T) aStageAndARun {
	spec := proptest.AnyStage(t)
	return aStageAndARun{spec: spec, stage: build(t, spec), run: proptest.AnyRun(t)}
}

func anyStageAndARunWithControlEvents(t *rapid.T) aStageAndARun {
	g := anyStageAndARun(t)
	g.run = g.run.WithControlEvents(t)
	return g
}

func anAttrsStageAndARun(t *rapid.T) aStageAndARun {
	spec := proptest.AnyAttrsStage(t)
	return aStageAndARun{spec: spec, stage: build(t, spec), run: proptest.AnyRun(t)}
}

// aWhereStageAndARun is a where stage of a query, and a run.
type aWhereStageAndARun struct {
	query query.Expr
	stage stage.Stage
	run   proptest.Run
}

func aWhereStageTheStreamTakesAndARun(t *rapid.T) aWhereStageAndARun {
	q := proptest.QueryOneLogDecides(t)
	if proptest.NegatesLogs(q) {
		// Open question; see TestPropAQueryOneLogDecidesSelectsTheSameLogsEitherWay in internal/query.
		t.Skip("~log(...): semantics not decided")
	}
	return aWhereStageAndARun{query: q, stage: stage.Where(q), run: proptest.AnyRun(t)}
}

// Without parent cycles: the tree draws from the roots down, and spans
// that are each other's ancestors have no root, so it draws nothing of
// them, where stage or not.
func anyWhereStageAndARunWithoutCycles(t *rapid.T) aWhereStageAndARun {
	q := proptest.AnyQuery(t)
	return aWhereStageAndARun{query: q, stage: stage.Where(q), run: proptest.AnyRunWithoutCycles(t)}
}

// throughEvents is the projection of the run's events after the stage
// has seen each one: what a view with the trigger "each" works from.
func throughEvents(st stage.Stage, run proptest.Run) *projection.Forest {
	f := projection.New()
	for _, ev := range run.Events {
		st.OnEvent(ev, f.Apply)
	}
	return f
}

// throughLens is the projection of the whole run read through the stage:
// what every other view works from.
func throughLens(st stage.Stage, run proptest.Run) projection.Reader {
	return st.Lens(run.Forest())
}

// controlEvents are the control events among evs, in order.
func controlEvents(evs []domain.Event) []domain.Event {
	var out []domain.Event
	for _, ev := range evs {
		if proptest.IsControl(ev) {
			out = append(out, ev)
		}
	}
	return out
}

func logIDs(r projection.Reader) []string {
	var out []string
	for l := range r.Logs() {
		out = append(out, l.ID)
	}
	slices.Sort(out)
	return out
}

// Rule 2: "A stage must not remove a control event."
func TestPropNoStageRemovesAControlEvent(t *testing.T) {
	proptest.Check(t, anyStageAndARunWithControlEvents, func(t *rapid.T, g aStageAndARun) {
		var passed []domain.Event
		for _, ev := range g.run.Events {
			g.stage.OnEvent(ev, func(out domain.Event) { passed = append(passed, out) })
		}

		if sent := controlEvents(g.run.Events); !slices.Equal(controlEvents(passed), sent) {
			t.Fatalf("stage %+v passed control events %v, want %v", g.spec, controlEvents(passed), sent)
		}
	})
}

// "Each stage gives the two forms": on the events as they come, and as a
// lens on the projection. For the attribute stages a view sees the same
// either way.
func TestPropAttrsStageFormsAgree(t *testing.T) {
	proptest.Check(t, anAttrsStageAndARun, func(t *rapid.T, g aStageAndARun) {
		onTheEvents := proptest.Contents(throughEvents(g.stage, g.run))
		asALens := proptest.Contents(throughLens(g.stage, g.run))

		if onTheEvents != asALens {
			t.Fatalf("stage %+v\non the events:\n%s\nas a lens:\n%s", g.spec, onTheEvents, asALens)
		}
	})
}

// The where stage on the stream "takes only a query that one log
// decides". For such a query it keeps the same logs in both forms.
func TestPropWhereStageFormsKeepTheSameLogs(t *testing.T) {
	proptest.Check(t, aWhereStageTheStreamTakesAndARun, func(t *rapid.T, g aWhereStageAndARun) {
		onTheEvents := logIDs(throughEvents(g.stage, g.run))
		asALens := logIDs(throughLens(g.stage, g.run))

		if !slices.Equal(onTheEvents, asALens) {
			t.Fatalf("%s: on the events it keeps logs %v, as a lens %v\nevents:\n%s", selection.Format(g.query), onTheEvents, asALens, g.run)
		}
	})
}

// "The projection keeps the raw data. No stage changes it": reading
// through a stage leaves the projection as it was, so each output can use
// different stages on the same data.
func TestPropReadingThroughAStageLeavesTheProjectionAlone(t *testing.T) {
	proptest.Check(t, anyStageAndARun, func(t *rapid.T, g aStageAndARun) {
		forest := g.run.Forest()
		before := proptest.Contents(forest)
		_ = proptest.Contents(g.stage.Lens(forest)) // read everything through the stage
		after := proptest.Contents(forest)

		if after != before {
			t.Fatalf("stage %+v changed the projection\nbefore:\n%s\nafter:\n%s", g.spec, before, after)
		}
	})
}

// "where shows each selected span in place: with its ancestors and
// descendants and their logs." So what the where stage holds, a view can
// show: each log it holds is on a span it holds, and the tree drawn from
// it prints that log and no other.
func TestPropWhatWhereSelectsTheTreeShows(t *testing.T) {
	proptest.Check(t, anyWhereStageAndARunWithoutCycles, func(t *rapid.T, g aWhereStageAndARun) {
		selected := throughLens(g.stage, g.run)
		tree := drawTree(selected)

		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("%s: "+format+"\nevents:\n%s", append(append([]any{selection.Format(g.query)}, args...), g.run)...)
		}
		onASelectedSpan := map[string]bool{}
		for sp := range selected.Spans() {
			if selected.Span(sp.TraceID, sp.ID) == nil {
				fail("Spans() has %s/%s, Span() does not", sp.TraceID, sp.ID)
			}
			for _, id := range sp.Logs {
				onASelectedSpan[id] = true
			}
		}
		held := map[string]bool{}
		for l := range selected.Logs() {
			held[l.ID] = true
			if selected.Log(l.ID) == nil {
				fail("Logs() has %s, Log() does not", l.ID)
			}
			if !onASelectedSpan[l.ID] {
				fail("log %s is selected, but no selected span lists it", l.ID)
			}
		}
		for l := range g.run.Forest().Logs() {
			if drawn := strings.Contains(tree, l.Body); drawn != held[l.ID] {
				fail("log %s: selected %t, drawn in the tree %t\n%s", l.ID, held[l.ID], drawn, tree)
			}
		}
	})
}

// drawTree is the tree a snapshot prints of r, logs included.
func drawTree(r projection.Reader) string {
	v := tui.NewSnapshotView(tui.SnapshotOptions{Tree: true, Logs: true})
	return strings.Join(v.Render(r, view.Viewport{}), "\n")
}
