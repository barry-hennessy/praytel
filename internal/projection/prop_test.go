package projection_test

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
)

// These property tests state the rules of design/PIPELINE.md, "Trace
// state", and check them on generated runs (see internal/proptest):
//
//	live:    The trace has an open span, or an event arrived recently.
//	settled: All known real spans ended. No event for the trace arrived
//	         for the time in --settle-after.
//	final:   The run drained. No more events arrive.
//
//	If an event arrives for a settled trace, the trace becomes live again.
//	The revision number of the trace increases by one.

const settleAfter = 500 * time.Millisecond

// replay applies a run to a forest one event at a time, on a clock that
// moves between events, and remembers what the rules are stated in: when
// each trace last had an event.
type replay struct {
	forest    *projection.Forest
	now       time.Time
	lastEvent map[string]time.Time
}

func newReplay() *replay {
	return &replay{forest: projection.New(), now: proptest.T0, lastEvent: map[string]time.Time{}}
}

// wait moves the clock on by up to twice the settle time.
func (r *replay) wait(t *rapid.T) {
	r.now = r.now.Add(time.Duration(rapid.IntRange(0, 4).Draw(t, "wait, in quarters of a second")) * 250 * time.Millisecond)
	r.forest.SetNow(r.now)
}

func (r *replay) apply(ev domain.Event) {
	r.forest.SetNow(r.now)
	r.forest.Apply(ev)
	if id := proptest.TraceOf(ev); id != "" {
		r.lastEvent[id] = r.now
	}
}

// everySpanEnded reports whether no real span of the trace is open.
func (r *replay) everySpanEnded(trace string) bool {
	for sp := range r.forest.Spans() {
		if sp.TraceID == trace && !sp.Synthetic && !sp.Declared && !sp.Closed {
			return false
		}
	}
	return true
}

// quiet reports whether no event for the trace arrived for settleAfter.
func (r *replay) quiet(trace string) bool {
	return r.now.Sub(r.lastEvent[trace]) >= settleAfter
}

// A trace settles exactly when it is live, all its real spans have ended
// and it has been quiet for the settle time.
func TestPropATraceSettlesWhenItsSpansEndedAndItIsQuiet(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		r := newReplay()

		for _, ev := range run.Events {
			r.apply(ev)
			r.wait(t)

			var want []string
			for id := range r.lastEvent {
				if r.forest.State(id) == projection.Live && r.everySpanEnded(id) && r.quiet(id) {
					want = append(want, id)
				}
			}
			slices.Sort(want)

			if got := r.forest.Settle(settleAfter); !slices.Equal(got, want) {
				t.Fatalf("settled %v, want %v\nevents:\n%s", got, want, run)
			}
			for _, id := range want {
				if r.forest.State(id) != projection.Settled {
					t.Fatalf("trace %s was returned as settled but is %s", id, r.forest.State(id))
				}
			}
		}
	})
}

// An event for a settled trace makes it live again, with a higher revision.
func TestPropAnEventMakesASettledTraceLiveAgain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		r := newReplay()

		for _, ev := range run.Events {
			id := proptest.TraceOf(ev)
			wasSettled := id != "" && r.forest.State(id) == projection.Settled
			revision := r.forest.Revision(id)

			r.apply(ev)

			if wasSettled {
				if r.forest.State(id) != projection.Live {
					t.Fatalf("trace %s is %s after an event, want live\nevents:\n%s", id, r.forest.State(id), run)
				}
				if r.forest.Revision(id) <= revision {
					t.Fatalf("trace %s kept revision %d after an event\nevents:\n%s", id, revision, run)
				}
			}
			r.wait(t)
			r.forest.Settle(settleAfter)
		}
	})
}

// Once the run has drained, every trace is final.
func TestPropADrainedRunIsFinal(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		r := newReplay()
		for _, ev := range run.Events {
			r.apply(ev)
			r.wait(t)
			r.forest.Settle(settleAfter)
		}

		r.forest.Finalize()

		for _, id := range run.TraceIDs() {
			if r.forest.State(id) != projection.Final {
				t.Fatalf("trace %s is %s after the drain, want final\nevents:\n%s", id, r.forest.State(id), run)
			}
		}
	})
}
