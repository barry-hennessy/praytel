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

// Each test is written as proptest.Check(t, setup, test): the setup
// function draws the case, and the test runs the code and then checks
// what it saw.

const settleAfter = 500 * time.Millisecond

// timeline is a run with a wait after each event, of up to twice the
// settle time.
type timeline struct {
	run   proptest.Run
	waits []time.Duration
}

func anyTimeline(t *rapid.T) timeline {
	tl := timeline{run: proptest.AnyRun(t)}
	for range tl.run.Events {
		quarters := rapid.IntRange(0, 4).Draw(t, "wait, in quarters of a second")
		tl.waits = append(tl.waits, time.Duration(quarters)*250*time.Millisecond)
	}
	return tl
}

// replay applies a timeline to a projection, one event and one wait at a
// time, and remembers what the rules are stated in: when each trace last
// had an event.
type replay struct {
	forest    *projection.Forest
	now       time.Time
	lastEvent map[string]time.Time
}

func newReplay() *replay {
	return &replay{forest: projection.New(), now: proptest.T0, lastEvent: map[string]time.Time{}}
}

func (r *replay) apply(ev domain.Event) {
	r.forest.SetNow(r.now)
	r.forest.Apply(ev)
	if id := proptest.TraceOf(ev); id != "" {
		r.lastEvent[id] = r.now
	}
}

func (r *replay) wait(d time.Duration) {
	r.now = r.now.Add(d)
	r.forest.SetNow(r.now)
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

// liveEndedAndQuiet are the traces the rule says settle now, sorted.
func (r *replay) liveEndedAndQuiet() []string {
	var ids []string
	for id := range r.lastEvent {
		if r.forest.State(id) == projection.Live && r.everySpanEnded(id) && r.quiet(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (r *replay) states(ids []string) []projection.TraceState {
	var out []projection.TraceState
	for _, id := range ids {
		out = append(out, r.forest.State(id))
	}
	return out
}

// A trace settles exactly when it is live, all its real spans have ended
// and it has been quiet for the settle time.
func TestPropATraceSettlesWhenItsSpansEndedAndItIsQuiet(t *testing.T) {
	type step struct {
		liveEndedAndQuiet []string
		settled           []string
		statesAfter       []projection.TraceState
	}

	proptest.Check(t, anyTimeline, func(t *rapid.T, tl timeline) {
		r := newReplay()
		var steps []step
		for i, ev := range tl.run.Events {
			r.apply(ev)
			r.wait(tl.waits[i])
			due := r.liveEndedAndQuiet()
			settled := r.forest.Settle(settleAfter)
			steps = append(steps, step{due, settled, r.states(settled)})
		}

		for i, s := range steps {
			if !slices.Equal(s.settled, s.liveEndedAndQuiet) {
				t.Fatalf("after event %d: settled %v, but live, ended and quiet are %v\nevents:\n%s", i+1, s.settled, s.liveEndedAndQuiet, tl.run)
			}
			for j, state := range s.statesAfter {
				if state != projection.Settled {
					t.Fatalf("after event %d: trace %s was returned as settled but is %s", i+1, s.settled[j], state)
				}
			}
		}
	})
}

// An event for a settled trace makes it live again, with a higher revision.
func TestPropAnEventMakesASettledTraceLiveAgain(t *testing.T) {
	type step struct {
		trace                         string
		stateBefore, stateAfter       projection.TraceState
		revisionBefore, revisionAfter int
	}

	proptest.Check(t, anyTimeline, func(t *rapid.T, tl timeline) {
		r := newReplay()
		var steps []step
		for i, ev := range tl.run.Events {
			s := step{trace: proptest.TraceOf(ev)}
			s.stateBefore, s.revisionBefore = r.forest.State(s.trace), r.forest.Revision(s.trace)
			r.apply(ev)
			s.stateAfter, s.revisionAfter = r.forest.State(s.trace), r.forest.Revision(s.trace)
			steps = append(steps, s)
			r.wait(tl.waits[i])
			r.forest.Settle(settleAfter)
		}

		for i, s := range steps {
			if s.trace == "" || s.stateBefore != projection.Settled {
				continue
			}
			if s.stateAfter != projection.Live {
				t.Fatalf("event %d: trace %s is %s after an event, want live\nevents:\n%s", i+1, s.trace, s.stateAfter, tl.run)
			}
			if s.revisionAfter <= s.revisionBefore {
				t.Fatalf("event %d: trace %s went from revision %d to %d\nevents:\n%s", i+1, s.trace, s.revisionBefore, s.revisionAfter, tl.run)
			}
		}
	})
}

// Once the run has drained, every trace is final.
func TestPropADrainedRunIsFinal(t *testing.T) {
	proptest.Check(t, anyTimeline, func(t *rapid.T, tl timeline) {
		r := newReplay()
		for i, ev := range tl.run.Events {
			r.apply(ev)
			r.wait(tl.waits[i])
			r.forest.Settle(settleAfter)
		}
		r.forest.Finalize()
		states := r.states(tl.run.TraceIDs())

		for i, id := range tl.run.TraceIDs() {
			if states[i] != projection.Final {
				t.Fatalf("trace %s is %s after the drain, want final\nevents:\n%s", id, states[i], tl.run)
			}
		}
	})
}
