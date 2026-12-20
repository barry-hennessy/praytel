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
	"github.com/barry-hennessy/praytel/internal/stage"
	"github.com/barry-hennessy/praytel/internal/view"
)

// These property tests state the rules for stages in design/PIPELINE.md
// ("Rules" and "Stages") and the reference manual ("Queries"), and check
// them on generated runs, stages and queries (see internal/proptest).

func build(t *rapid.T, s plan.Stage) stage.Stage {
	st, err := stage.Build(s)
	if err != nil {
		t.Fatalf("stage %+v: %v", s, err)
	}
	return st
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
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t).WithControlEvents(t)
		spec := proptest.AnyStage(t)
		st := build(t, spec)

		var sent, passed []domain.Event
		for _, ev := range run.Events {
			if proptest.IsControl(ev) {
				sent = append(sent, ev)
			}
			st.OnEvent(ev, func(out domain.Event) {
				if proptest.IsControl(out) {
					passed = append(passed, out)
				}
			})
		}

		if !slices.Equal(passed, sent) {
			t.Fatalf("stage %+v passed control events %v, want %v", spec, passed, sent)
		}
	})
}

// "Each stage gives the two forms": on the events as they come, and as a
// lens on the projection. For the attribute stages a view sees the same
// either way.
func TestPropAttrsStageFormsAgree(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		spec := proptest.AnyAttrsStage(t)

		events := proptest.Contents(throughEvents(build(t, spec), run))
		lens := proptest.Contents(throughLens(build(t, spec), run))

		if events != lens {
			t.Fatalf("stage %+v\non the events:\n%s\nas a lens:\n%s", spec, events, lens)
		}
	})
}

// The where stage on the stream "takes only a query that one log
// decides". For such a query it keeps the same logs in both forms.
func TestPropWhereStageFormsKeepTheSameLogs(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		q := proptest.QueryOneLogDecides(t)
		if proptest.NegatesLogs(q) {
			// Open question; see TestPropAQueryOneLogDecidesSelectsTheSameLogsEitherWay in internal/query.
			t.Skip("!log{…}: semantics not decided")
		}

		events := logIDs(throughEvents(stage.Where(q), run))
		lens := logIDs(throughLens(stage.Where(q), run))

		if !slices.Equal(events, lens) {
			t.Fatalf("%s: on the events it keeps logs %v, as a lens %v\nevents:\n%s", query.Format(q), events, lens, run)
		}
	})
}

// "The projection keeps the raw data. No stage changes it": reading
// through a stage leaves the projection as it was, so each output can use
// different stages on the same data.
func TestPropReadingThroughAStageLeavesTheProjectionAlone(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		spec := proptest.AnyStage(t)
		forest := run.Forest()
		before := proptest.Contents(forest)

		_ = proptest.Contents(build(t, spec).Lens(forest)) // read everything through the stage

		if after := proptest.Contents(forest); after != before {
			t.Fatalf("stage %+v changed the projection\nbefore:\n%s\nafter:\n%s", spec, before, after)
		}
	})
}

// "where shows each selected span in place: with its ancestors and
// descendants and their logs." So what the where stage holds, a view can
// show: each log it holds is on a span it holds, and the tree drawn from
// it prints that log and no other.
func TestPropWhatWhereSelectsTheTreeShows(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Without parent cycles: the tree draws from the roots down, and
		// spans that are each other's ancestors have no root, so it draws
		// nothing of them, where stage or not.
		run := proptest.AnyRunWithoutCycles(t)
		q := proptest.AnyQuery(t)
		selected := throughLens(stage.Where(q), run)
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("%s: "+format+"\nevents:\n%s", append(append([]any{query.Format(q)}, args...), run)...)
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

		tree := drawTree(selected)
		for l := range run.Forest().Logs() {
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
