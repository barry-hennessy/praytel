package check_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/view"
)

// Property tests of checks on generated runs and queries; see
// internal/proptest and internal/query/prop_test.go.

// drawCheck draws a never, some or every check.
func drawCheck(t *rapid.T) plan.Check {
	c := plan.Check{
		Kind:   rapid.SampledFrom([]string{plan.CheckNever, plan.CheckSome, plan.CheckEvery}).Draw(t, "check"),
		Name:   "c",
		Select: query.Format(proptest.Query(t, proptest.Queries{})),
	}
	if c.Kind == plan.CheckEvery {
		c.Anchor = query.Format(proptest.Selection(t, query.KindSpan))
	}
	return c
}

func describe(c plan.Check) string {
	s := c.Kind + "(" + c.Select + ")"
	if c.Kind == plan.CheckEvery {
		s = "every(" + c.Anchor + ", has = " + c.Select + ")"
	}
	if c.Count != nil {
		s += " " + c.Count.Op + " " + string(rune('0'+c.Count.N))
	}
	return s
}

// judgeRun runs a check over the events as the driver does: the view sees
// each event after the forest, and when settle is true after an event, it
// judges the traces that have settled by then (those with every span ended).
// It returns the outcome and the report.
func judgeRun(t *rapid.T, c plan.Check, evs []domain.Event, settle func() bool) (check.Outcome, []string) {
	v, err := check.New(c, check.Text)
	if err != nil {
		t.Fatalf("%s: %v", describe(c), err)
	}
	f := projection.New()
	f.SetNow(proptest.T0)
	for _, ev := range evs {
		f.Apply(ev)
		v.Observe(ev, f)
		if settle != nil && settle() {
			for _, id := range f.Settle(0) {
				v.Render(projection.OneTrace(f, id), view.Viewport{})
			}
		}
	}
	f.Finalize()
	lines := v.Finish(f)
	return v.Outcome(), lines
}

// sometimes settles after about one event in three.
func sometimes(t *rapid.T) func() bool {
	return func() bool { return rapid.IntRange(0, 2).Draw(t, "settle now") == 0 }
}

// A check gives the same report whether it judges traces as they settle
// and again as they change, or all at once at the end; and whatever order
// the traces' events arrive in.
func TestPropJudgingOrderDoesNotMatter(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		traces := proptest.Traces(t, proptest.Shape{Awkward: true})
		c := drawCheck(t)
		evs := append(proptest.Interleave(t, traces), domain.DrainComplete{})
		other := append(proptest.Interleave(t, traces), domain.DrainComplete{})

		_, once := judgeRun(t, c, evs, nil)
		_, settled := judgeRun(t, c, evs, sometimes(t))
		_, reordered := judgeRun(t, c, other, nil)

		if !slices.Equal(once, settled) {
			t.Fatalf("%s\njudged once:\n%s\njudged as traces settled:\n%s\nevents:\n%s",
				describe(c), strings.Join(once, "\n"), strings.Join(settled, "\n"), proptest.Describe(evs))
		}
		if !slices.Equal(once, reordered) {
			t.Fatalf("%s\none order:\n%s\nanother order:\n%s\nevents:\n%s\nother order:\n%s",
				describe(c), strings.Join(once, "\n"), strings.Join(reordered, "\n"), proptest.Describe(evs), proptest.Describe(other))
		}
	})
}

// On a run with nothing missing, never, some and the counts say the same
// thing about a selection.
func TestPropChecksAgree(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		evs := proptest.Events(t, proptest.Shape{})
		e := proptest.Query(t, proptest.Queries{})
		if proptest.NegatesLogs(e) || proptest.IntersectsLogs(e) {
			// Open question: which spans a query of logs selects. !log{…}
			// selects spans and no logs, and log{A} & log{B} selects each
			// span that has a log of A and a log of B even when no log is
			// both. never then sees items where the counts see none. See
			// TestPropOneRecordDecides in internal/query; drop this when
			// that is decided.
			t.Skip("the spans of a log query: semantics not decided")
		}
		sel := query.Format(e)
		outcome := func(kind string, count *plan.Count) check.Outcome {
			o, _ := judgeRun(t, plan.Check{Kind: kind, Name: "c", Select: sel, Count: count}, evs, nil)
			return o
		}
		never, some := outcome(plan.CheckNever, nil), outcome(plan.CheckSome, nil)
		none := outcome(plan.CheckCount, &plan.Count{Op: "exactly", N: 0})
		any := outcome(plan.CheckCount, &plan.Count{Op: "at_least", N: 1})
		fail := func(law string) {
			t.Helper()
			t.Fatalf("%s: %s\nnever %s, some %s, count exactly 0 %s, count at least 1 %s\nevents:\n%s",
				sel, law, never, some, none, any, proptest.Describe(evs))
		}

		for _, o := range []check.Outcome{never, some, none, any} {
			if o == check.Incomplete {
				fail("a run with nothing missing is incomplete")
			}
		}
		if some != any {
			fail("some and count at least 1 differ")
		}
		if never != none {
			fail("never and count exactly 0 differ")
		}
		if never == check.Pass && some == check.Pass {
			fail("never and some both pass")
		}
		if len(check.Anchors(e)) == 0 && never == check.Fail && some == check.Fail {
			// With an anchor, both fail when the anchor matches nothing.
			fail("never and some both fail")
		}
	})
}

// A check does not pass on data it did not see: if it passes a run in
// which traces were evicted or telemetry was shed, it passes the same run
// with nothing lost.
func TestPropLostDataNeverPasses(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		traces := proptest.Traces(t, proptest.Shape{})
		c := drawCheck(t)
		whole := append(proptest.Interleave(t, traces), domain.DrainComplete{})

		// The same run, with losses: often a whole trace evicted as soon
		// as its last event is in, which is the loss that hides the most;
		// otherwise evictions and shed telemetry anywhere.
		traceOf := func(ev domain.Event) string {
			switch ev := ev.(type) {
			case domain.SpanUpserted:
				return ev.TraceID
			case domain.SpanParentLinked:
				return ev.TraceID
			case domain.SpanClosed:
				return ev.TraceID
			case domain.LogReceived:
				return ev.TraceID
			}
			return ""
		}
		last := map[string]int{}
		for i, ev := range whole {
			if id := traceOf(ev); id != "" {
				last[id] = i
			}
		}
		ids := slices.Sorted(maps.Keys(last))
		var lossy []domain.Event
		if rapid.Bool().Draw(t, "evict a whole trace") {
			id := rapid.SampledFrom(ids).Draw(t, "evict")
			lossy = slices.Insert(slices.Clone(whole), last[id]+1, domain.Event(domain.ForestEvicted{TraceID: id}))
		} else {
			for _, ev := range whole {
				lossy = append(lossy, ev)
				switch rapid.IntRange(0, 9).Draw(t, "loss") {
				case 0:
					lossy = append(lossy, domain.ForestEvicted{TraceID: rapid.SampledFrom(ids).Draw(t, "evict")})
				case 1:
					lossy = append(lossy, domain.ForestShed{})
				}
			}
			if len(lossy) == len(whole) {
				t.Skip("nothing lost")
			}
		}

		got, report := judgeRun(t, c, lossy, sometimes(t))
		want, _ := judgeRun(t, c, whole, nil)
		if got == check.Pass && want != check.Pass {
			t.Fatalf("%s passes with data lost, but is %s on the whole run\n%s\nevents:\n%s",
				describe(c), want, strings.Join(report, "\n"), proptest.Describe(lossy))
		}
	})
}
