package stage_test

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/render/tui"
	"github.com/barry-hennessy/praytel/internal/stage"
	"github.com/barry-hennessy/praytel/internal/view"
)

// Property tests of the where stage on generated runs and queries; see
// internal/proptest and internal/query/prop_test.go.

func logIDs(r projection.Reader) []string {
	var out []string
	for l := range r.Logs() {
		out = append(out, l.ID)
	}
	slices.Sort(out)
	return out
}

// The where stage keeps the same logs whether it filters the events as
// they come (the stream) or wraps the projection (every other view).
func TestPropWhereFormsAgree(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		evs := proptest.Events(t, proptest.Shape{Awkward: true})
		e := proptest.Query(t, proptest.Queries{Local: true, Kind: query.KindLog})
		if proptest.NegatesLogs(e) {
			// Open question; see TestPropOneRecordDecides in internal/query.
			t.Skip("!log{…}: semantics not decided")
		}

		byEvent := projection.New()
		st := stage.Where(e)
		for _, ev := range evs {
			st.OnEvent(ev, byEvent.Apply)
		}
		lens := stage.Where(e).Lens(proptest.Forest(evs))

		if got, want := logIDs(lens), logIDs(byEvent); !slices.Equal(got, want) {
			t.Fatalf("%s: the lens keeps logs %v, the event filter %v\nevents:\n%s", query.Format(e), got, want, proptest.Describe(evs))
		}
	})
}

// What the where lens holds, a view can show: each log is on a span the
// lens also holds, and the tree drawn from the lens prints it. What the
// lens does not hold is not drawn.
func TestPropSelectedLogsAreShown(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Without parent cycles: the tree draws from the roots down, and
		// spans that are each other's ancestors have no root, so it draws
		// nothing of them, where stage or not.
		evs := proptest.Events(t, proptest.Shape{Awkward: true, NoCycles: true})
		e := proptest.Query(t, proptest.Queries{})
		f := proptest.Forest(evs)
		lens := stage.Where(e).Lens(f)
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("%s: "+format+"\nevents:\n%s", append(append([]any{query.Format(e)}, args...), proptest.Describe(evs))...)
		}

		listed := map[string]bool{}
		for sp := range lens.Spans() {
			if lens.Span(sp.TraceID, sp.ID) == nil {
				fail("Spans() has %s/%s, Span() does not", sp.TraceID, sp.ID)
			}
			for _, id := range sp.Logs {
				if lens.Log(id) != nil {
					listed[id] = true
				}
			}
		}
		held := map[string]bool{}
		for l := range lens.Logs() {
			held[l.ID] = true
			if lens.Log(l.ID) == nil {
				fail("Logs() has %s, Log() does not", l.ID)
			}
			if !listed[l.ID] {
				fail("the lens holds log %s, but no span it holds lists it", l.ID)
			}
		}

		v := tui.NewSnapshotView(tui.SnapshotOptions{Tree: true, Logs: true})
		text := strings.Join(v.Render(lens, view.Viewport{}), "\n")
		for l := range f.Logs() {
			if shown := strings.Contains(text, "<"+l.ID+">"); shown != held[l.ID] {
				fail("log %s: held by the lens %t, drawn in the tree %t\n%s", l.ID, held[l.ID], shown, text)
			}
		}
	})
}
