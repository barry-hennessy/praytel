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

// These property tests state the rules under "Checks" in
// design/PIPELINE.md and check them on generated runs and queries (see
// internal/proptest).

// anyCheck is a never, some or every check of any query.
func anyCheck(t *rapid.T) plan.Check {
	c := plan.Check{
		Kind:   rapid.SampledFrom([]string{plan.CheckNever, plan.CheckSome, plan.CheckEvery}).Draw(t, "check"),
		Name:   "c",
		Select: query.Format(proptest.AnyQuery(t)),
	}
	if c.Kind == plan.CheckEvery {
		c.Anchor = query.Format(proptest.Selection(t, query.KindSpan))
	}
	return c
}

func never(q query.Expr) plan.Check {
	return plan.Check{Kind: plan.CheckNever, Name: "c", Select: query.Format(q)}
}

func some(q query.Expr) plan.Check {
	return plan.Check{Kind: plan.CheckSome, Name: "c", Select: query.Format(q)}
}

func count(op string, n int, q query.Expr) plan.Check {
	return plan.Check{Kind: plan.CheckCount, Name: "c", Select: query.Format(q), Count: &plan.Count{Op: op, N: n}}
}

// describe writes a check as a script would.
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

// verdict is what a check says of a run.
type verdict struct {
	outcome check.Outcome
	report  string
}

// judgeRun runs a check over the events as the driver does: the check sees
// each event after the projection, and whenever settle says so it judges
// the traces that have settled by then. At the end it judges the rest.
func judgeRun(t *rapid.T, c plan.Check, evs []domain.Event, settle func() bool) verdict {
	v, err := check.New(c, check.Text)
	if err != nil {
		t.Fatalf("%s: %v", describe(c), err)
	}
	f := projection.New()
	f.SetNow(proptest.T0)
	for _, ev := range evs {
		f.Apply(ev)
		v.Observe(ev, f)
		if settle() {
			for _, id := range f.Settle(0) {
				v.Render(projection.OneTrace(f, id), view.Viewport{})
			}
		}
	}
	f.Finalize()
	report := v.Finish(f)
	return verdict{v.Outcome(), strings.Join(report, "\n")}
}

// When a check judges, for judgeRun: only at the end of the run, or also as
// traces settle, after about one event in three.
func onlyAtTheEnd() bool { return false }

func asTracesSettle(t *rapid.T) func() bool {
	return func() bool { return rapid.IntRange(0, 2).Draw(t, "settle now") == 0 }
}

// "every, some and the counts make a decision only when the trace is
// settled or final." A trace can settle, be judged, and change again, so
// the report must not depend on when traces were judged, nor on the order
// their events arrived in.
func TestPropAReportDoesNotDependOnWhenTracesWereJudged(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		sameRun := run.InAnotherOrder(t)
		c := anyCheck(t)

		atTheEnd := judgeRun(t, c, run.Events, onlyAtTheEnd)
		asSettled := judgeRun(t, c, run.Events, asTracesSettle(t))
		otherOrder := judgeRun(t, c, sameRun.Events, onlyAtTheEnd)

		if atTheEnd.report != asSettled.report {
			t.Fatalf("%s\njudged at the end:\n%s\njudged as traces settled:\n%s\nevents:\n%s",
				describe(c), atTheEnd.report, asSettled.report, run)
		}
		if atTheEnd.report != otherOrder.report {
			t.Fatalf("%s\none order:\n%s\nanother order:\n%s\nevents:\n%s\nin the other order:\n%s",
				describe(c), atTheEnd.report, otherOrder.report, run, sameRun)
		}
	})
}

// spansOfLogsUndecided skips a query whose logs and spans the open
// question covers: !log{…} selects spans and no logs, and log{A} & log{B}
// selects each span that has a log of A and a log of B even when no log
// is both. never then sees items where the counts see none. See
// TestPropAQueryOneLogDecidesSelectsTheSameLogsEitherWay in
// internal/query; drop this when that is decided.
func spansOfLogsUndecided(t *rapid.T, q query.Expr) {
	if proptest.NegatesLogs(q) || proptest.IntersectsLogs(q) {
		t.Skip("the spans of a log query: semantics not decided")
	}
}

// "never(s): No item matches s." and "some(s): At least one item in the
// run matches s." On a run with nothing missing, exactly one of the two
// passes. (A query with an anchor can fail both; see the anchor rule.)
func TestPropOnACompleteRunExactlyOneOfNeverAndSomePasses(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.CompleteRun(t)
		q := proptest.AnyQuery(t)
		spansOfLogsUndecided(t, q)

		neverQ := judgeRun(t, never(q), run.Events, onlyAtTheEnd).outcome
		someQ := judgeRun(t, some(q), run.Events, onlyAtTheEnd).outcome

		switch {
		case neverQ == check.Incomplete || someQ == check.Incomplete:
			t.Fatalf("%s: never is %s and some is %s on a run with nothing missing\nevents:\n%s", query.Format(q), neverQ, someQ, run)
		case neverQ == check.Pass && someQ == check.Pass:
			t.Fatalf("%s: never and some both pass\nevents:\n%s", query.Format(q), run)
		case neverQ == check.Fail && someQ == check.Fail && len(check.Anchors(q)) == 0:
			t.Fatalf("%s: never and some both fail\nevents:\n%s", query.Format(q), run)
		}
	})
}

// "at_least(n, s), at_most(n, s), exactly(n, s): A count." A count counts
// the items never and some look at: exactly(0, s) is never(s), and
// at_least(1, s) is some(s).
func TestPropACountAgreesWithNeverAndSome(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.CompleteRun(t)
		q := proptest.AnyQuery(t)
		spansOfLogsUndecided(t, q)

		neverQ := judgeRun(t, never(q), run.Events, onlyAtTheEnd).outcome
		exactlyNone := judgeRun(t, count("exactly", 0, q), run.Events, onlyAtTheEnd).outcome
		someQ := judgeRun(t, some(q), run.Events, onlyAtTheEnd).outcome
		atLeastOne := judgeRun(t, count("at_least", 1, q), run.Events, onlyAtTheEnd).outcome

		if neverQ != exactlyNone {
			t.Fatalf("%s: never is %s, exactly 0 is %s\nevents:\n%s", query.Format(q), neverQ, exactlyNone, run)
		}
		if someQ != atLeastOne {
			t.Fatalf("%s: some is %s, at least 1 is %s\nevents:\n%s", query.Format(q), someQ, atLeastOne, run)
		}
	})
}

// "The anchor rule: Each anchor of a check must match at least one time
// in the run. If an anchor never matches, the check fails with the
// message 'check never exercised'." And only then: the message never
// appears when every anchor matched.
func TestPropACheckWhoseAnchorNeverMatchesFails(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.CompleteRun(t)
		c := anyCheck(t)

		got := judgeRun(t, c, run.Events, asTracesSettle(t))

		anchorNeverMatched := false
		for _, anchor := range anchorsOf(t, c) {
			matches := 0
			for _, trace := range query.TracesOf(run.Forest()) {
				matches += len(query.Eval(anchor, trace).Spans)
			}
			anchorNeverMatched = anchorNeverMatched || matches == 0
		}
		saysSo := strings.Contains(got.report, "check never exercised")
		if anchorNeverMatched != saysSo || (anchorNeverMatched && got.outcome != check.Fail) {
			t.Fatalf("%s is %s; an anchor never matched: %t\n%s\nevents:\n%s", describe(c), got.outcome, anchorNeverMatched, got.report, run)
		}
	})
}

// anchorsOf are the selections that set the scope of a check: the first
// argument of every, and the left side of each > and >> in its queries.
func anchorsOf(t *rapid.T, c plan.Check) []query.Expr {
	parse := func(text string) query.Expr {
		q, err := query.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	anchors := check.Anchors(parse(c.Select))
	if c.Kind == plan.CheckEvery {
		anchors = append(anchors, parse(c.Anchor))
		anchors = append(anchors, check.Anchors(parse(c.Anchor))...)
	}
	return anchors
}

// withLosses is the run with data lost on the way: often a whole trace
// evicted as soon as its last event is in, which is the loss that hides
// the most; otherwise evictions and shed telemetry anywhere.
func withLosses(t *rapid.T, run proptest.Run) []domain.Event {
	last := map[string]int{} // trace → index of its last event
	for i, ev := range run.Events {
		if id := proptest.TraceOf(ev); id != "" {
			last[id] = i
		}
	}
	traces := slices.Sorted(maps.Keys(last))
	if len(traces) == 0 {
		t.Skip("an empty run")
	}
	if rapid.Bool().Draw(t, "evict a whole trace") {
		id := rapid.SampledFrom(traces).Draw(t, "evict")
		return slices.Insert(slices.Clone(run.Events), last[id]+1, domain.Event(domain.ForestEvicted{TraceID: id}))
	}
	var lossy []domain.Event
	for _, ev := range run.Events {
		lossy = append(lossy, ev)
		switch rapid.IntRange(0, 9).Draw(t, "loss") {
		case 0:
			lossy = append(lossy, domain.ForestEvicted{TraceID: rapid.SampledFrom(traces).Draw(t, "evict")})
		case 1:
			lossy = append(lossy, domain.ForestShed{})
		}
	}
	if len(lossy) == len(run.Events) {
		t.Skip("nothing lost")
	}
	return lossy
}

// "An incomplete trace never gives a pass. A trace that was evicted
// before its last revision was judged is incomplete. The whole run is
// incomplete if telemetry was shed." So losing data can never turn a
// check that does not pass into one that does.
func TestPropLosingDataNeverMakesACheckPass(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.CompleteRun(t)
		c := anyCheck(t)
		lossy := withLosses(t, run)

		whole := judgeRun(t, c, run.Events, onlyAtTheEnd)
		withLoss := judgeRun(t, c, lossy, asTracesSettle(t))

		if withLoss.outcome == check.Pass && whole.outcome != check.Pass {
			t.Fatalf("%s passes with data lost, but is %s on the whole run\n%s\nevents:\n%s",
				describe(c), whole.outcome, withLoss.report, proptest.Describe(lossy))
		}
	})
}

// "The whole run is incomplete if ... the drain did not complete." A run
// that stops at any point before its end never passes a check.
func TestPropARunWithoutItsEndNeverPasses(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		run := proptest.AnyRun(t)
		c := anyCheck(t)
		stop := rapid.IntRange(0, len(run.Events)-1).Draw(t, "stop before event")

		got := judgeRun(t, c, run.Events[:stop], asTracesSettle(t))

		if got.outcome == check.Pass {
			t.Fatalf("%s passes a run that stopped after %d of %d events\n%s\nevents:\n%s",
				describe(c), stop, len(run.Events), got.report, proptest.Describe(run.Events[:stop]))
		}
	})
}
