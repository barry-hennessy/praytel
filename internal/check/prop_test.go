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
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/view"
)

// These property tests state the rules under "Checks" in
// design/PIPELINE.md and check them on generated runs and queries. Each
// is written as proptest.Check(t, setup, test): the setup function above a
// test draws its case, and the test runs the code and then checks the
// result.

// anyCheck is a never, some, every or always check of any query.
func anyCheck(t *rapid.T) plan.Check {
	c := plan.Check{
		Kind:   rapid.SampledFrom([]string{plan.CheckNever, plan.CheckSome, plan.CheckEvery, plan.CheckAlways}).Draw(t, "check"),
		Name:   "c",
		Select: selection.Format(proptest.AnyQuery(t)),
	}
	if c.Kind == plan.CheckEvery || c.Kind == plan.CheckAlways {
		c.Anchor = selection.Format(proptest.Selection(t, query.KindSpan))
	}
	return c
}

func never(q query.Expr) plan.Check {
	return plan.Check{Kind: plan.CheckNever, Name: "c", Select: selection.Format(q)}
}

func some(q query.Expr) plan.Check {
	return plan.Check{Kind: plan.CheckSome, Name: "c", Select: selection.Format(q)}
}

func count(op string, n int, q query.Expr) plan.Check {
	return plan.Check{Kind: plan.CheckCount, Name: "c", Select: selection.Format(q), Count: &plan.Count{Op: op, N: n}}
}

// describe writes a check as a script would.
func describe(c plan.Check) string {
	s := c.Kind + "(" + c.Select + ")"
	if c.Kind == plan.CheckEvery {
		s = "every(" + c.Anchor + ", has = " + c.Select + ")"
	}
	if c.Kind == plan.CheckAlways {
		s = "always(" + c.Anchor + ", " + c.Select + ")"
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
// each event after the projection, and after each event that judgeAfter
// marks it judges the traces that have settled by then. At the end it
// judges the rest.
func judgeRun(t *rapid.T, c plan.Check, evs []domain.Event, judgeAfter []bool) verdict {
	v, err := check.New(c, check.Text)
	if err != nil {
		t.Fatalf("%s: %v", describe(c), err)
	}
	f := projection.New()
	f.SetNow(proptest.T0)
	for i, ev := range evs {
		f.Apply(ev)
		v.Observe(ev, f)
		if judgeAfter[i] {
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
func onlyAtTheEnd(evs []domain.Event) []bool { return make([]bool, len(evs)) }

func asTracesSettle(t *rapid.T, evs []domain.Event) []bool {
	after := make([]bool, len(evs))
	for i := range after {
		after[i] = rapid.IntRange(0, 2).Draw(t, "judge the settled traces now") == 0
	}
	return after
}

// aCheckOfARun is the setup of most tests here: a check, the events of a
// run, and when the check judges the traces that have settled.
type aCheckOfARun struct {
	check      plan.Check
	events     []domain.Event
	judgeAfter []bool
}

// aCheckOfARunInTwoOrders adds the same run with its events in another
// order.
type aCheckOfARunInTwoOrders struct {
	aCheckOfARun
	run, sameRun proptest.Run
}

func anyCheckOfAnyRunInTwoOrders(t *rapid.T) aCheckOfARunInTwoOrders {
	run := proptest.AnyRun(t)
	return aCheckOfARunInTwoOrders{
		aCheckOfARun: aCheckOfARun{check: anyCheck(t), events: run.Events, judgeAfter: asTracesSettle(t, run.Events)},
		run:          run,
		sameRun:      run.InAnotherOrder(t),
	}
}

// "every, some and the counts make a decision only when the trace is
// settled or final." A trace can settle, be judged, and change again, so
// the report must not depend on when traces were judged, nor on the order
// their events arrived in.
func TestPropAReportDoesNotDependOnWhenTracesWereJudged(t *testing.T) {
	proptest.Check(t, anyCheckOfAnyRunInTwoOrders, func(t *rapid.T, g aCheckOfARunInTwoOrders) {
		atTheEnd := judgeRun(t, g.check, g.run.Events, onlyAtTheEnd(g.run.Events))
		asSettled := judgeRun(t, g.check, g.run.Events, g.judgeAfter)
		otherOrder := judgeRun(t, g.check, g.sameRun.Events, onlyAtTheEnd(g.sameRun.Events))

		if atTheEnd.report != asSettled.report {
			t.Fatalf("%s\njudged at the end:\n%s\njudged as traces settled:\n%s\nevents:\n%s",
				describe(g.check), atTheEnd.report, asSettled.report, g.run)
		}
		if atTheEnd.report != otherOrder.report {
			t.Fatalf("%s\none order:\n%s\nanother order:\n%s\nevents:\n%s\nin the other order:\n%s",
				describe(g.check), atTheEnd.report, otherOrder.report, g.run, g.sameRun)
		}
	})
}

// aQueryOfACompleteRun is a query and a run with nothing missing.
type aQueryOfACompleteRun struct {
	query query.Expr
	run   proptest.Run
}

func anyQueryOfACompleteRun(t *rapid.T) aQueryOfACompleteRun {
	q := proptest.AnyQuery(t)
	if proptest.NegatesLogs(q) || proptest.IntersectsLogs(q) {
		// Open question: which spans a query of logs selects. ~log(...)
		// selects spans and no logs, and log(A) & log(B) selects each
		// span that has a log of A and a log of B even when no log is
		// both. never then sees items where the counts see none. See
		// TestPropAQueryOneLogDecidesSelectsTheSameLogsEitherWay in
		// internal/query; drop this when that is decided.
		t.Skip("the spans of a log query: semantics not decided")
	}
	return aQueryOfACompleteRun{query: q, run: proptest.CompleteRun(t)}
}

// outcomeOf is the outcome of a check of the run, judged at the end.
func (g aQueryOfACompleteRun) outcomeOf(t *rapid.T, c plan.Check) check.Outcome {
	return judgeRun(t, c, g.run.Events, onlyAtTheEnd(g.run.Events)).outcome
}

// "never(s): No item matches s." and "some(s): At least one item in the
// run matches s." On a run with nothing missing, exactly one of the two
// passes. (A query with an anchor can fail both; see the anchor rule.)
func TestPropOnACompleteRunExactlyOneOfNeverAndSomePasses(t *testing.T) {
	proptest.Check(t, anyQueryOfACompleteRun, func(t *rapid.T, g aQueryOfACompleteRun) {
		neverQ := g.outcomeOf(t, never(g.query))
		someQ := g.outcomeOf(t, some(g.query))

		switch {
		case neverQ == check.Incomplete || someQ == check.Incomplete:
			t.Fatalf("%s: never is %s and some is %s on a run with nothing missing\nevents:\n%s", selection.Format(g.query), neverQ, someQ, g.run)
		case neverQ == check.Pass && someQ == check.Pass:
			t.Fatalf("%s: never and some both pass\nevents:\n%s", selection.Format(g.query), g.run)
		case neverQ == check.Fail && someQ == check.Fail && len(check.Anchors(g.query)) == 0:
			t.Fatalf("%s: never and some both fail\nevents:\n%s", selection.Format(g.query), g.run)
		}
	})
}

// "at_least(n, s), at_most(n, s), exactly(n, s): A count." A count counts
// the items never and some look at: exactly(0, s) is never(s), and
// at_least(1, s) is some(s).
func TestPropACountAgreesWithNeverAndSome(t *testing.T) {
	proptest.Check(t, anyQueryOfACompleteRun, func(t *rapid.T, g aQueryOfACompleteRun) {
		neverQ := g.outcomeOf(t, never(g.query))
		exactlyNone := g.outcomeOf(t, count("exactly", 0, g.query))
		someQ := g.outcomeOf(t, some(g.query))
		atLeastOne := g.outcomeOf(t, count("at_least", 1, g.query))

		if neverQ != exactlyNone {
			t.Fatalf("%s: never is %s, exactly 0 is %s\nevents:\n%s", selection.Format(g.query), neverQ, exactlyNone, g.run)
		}
		if someQ != atLeastOne {
			t.Fatalf("%s: some is %s, at least 1 is %s\nevents:\n%s", selection.Format(g.query), someQ, atLeastOne, g.run)
		}
	})
}

// aCheckWithAnchors is a check of a complete run, and its anchors: the
// selections that set its scope. Those are the first argument of every,
// and the left side of each > and >> in its queries.
type aCheckWithAnchors struct {
	aCheckOfARun
	run     proptest.Run
	anchors []query.Expr
}

func anyCheckOfACompleteRunAndItsAnchors(t *rapid.T) aCheckWithAnchors {
	parse := func(text string) query.Expr {
		q, err := selection.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	run, c := proptest.CompleteRun(t), anyCheck(t)
	anchors := check.Anchors(parse(c.Select))
	if c.Kind == plan.CheckEvery || c.Kind == plan.CheckAlways {
		anchors = append(anchors, parse(c.Anchor))
		anchors = append(anchors, check.Anchors(parse(c.Anchor))...)
	}
	return aCheckWithAnchors{
		aCheckOfARun: aCheckOfARun{check: c, events: run.Events, judgeAfter: asTracesSettle(t, run.Events)},
		run:          run,
		anchors:      anchors,
	}
}

// anAnchorNeverMatches reports whether some anchor selects no span in any
// trace of the run.
func (g aCheckWithAnchors) anAnchorNeverMatches() bool {
	for _, anchor := range g.anchors {
		matches := 0
		for _, trace := range query.TracesOf(g.run.Forest()) {
			matches += len(query.Eval(anchor, trace).Spans)
		}
		if matches == 0 {
			return true
		}
	}
	return false
}

// "The anchor rule: Each anchor of a check must match at least one time
// in the run. If an anchor never matches, the check fails with the
// message 'check never exercised'." And only then: the message never
// appears when every anchor matched.
func TestPropACheckWhoseAnchorNeverMatchesFails(t *testing.T) {
	proptest.Check(t, anyCheckOfACompleteRunAndItsAnchors, func(t *rapid.T, g aCheckWithAnchors) {
		got := judgeRun(t, g.check, g.events, g.judgeAfter)
		saysNeverExercised := strings.Contains(got.report, "check never exercised")

		anAnchorNeverMatches := g.anAnchorNeverMatches()
		if saysNeverExercised != anAnchorNeverMatches {
			t.Fatalf("%s: an anchor never matches is %t, but the report is\n%s\nevents:\n%s", describe(g.check), anAnchorNeverMatches, got.report, g.run)
		}
		if anAnchorNeverMatches && got.outcome != check.Fail {
			t.Fatalf("%s is %s though an anchor never matches\n%s\nevents:\n%s", describe(g.check), got.outcome, got.report, g.run)
		}
	})
}

// aCheckOfARunWithLosses is a check, a complete run, and the same run
// with data lost on the way.
type aCheckOfARunWithLosses struct {
	aCheckOfARun // of the run with losses
	whole        proptest.Run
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

func anyCheckOfACompleteRunWithLosses(t *rapid.T) aCheckOfARunWithLosses {
	whole := proptest.CompleteRun(t)
	lossy := withLosses(t, whole)
	return aCheckOfARunWithLosses{
		aCheckOfARun: aCheckOfARun{check: anyCheck(t), events: lossy, judgeAfter: asTracesSettle(t, lossy)},
		whole:        whole,
	}
}

// "An incomplete trace never gives a pass. A trace that was evicted
// before its last revision was judged is incomplete. The whole run is
// incomplete if telemetry was shed." So losing data can never turn a
// check that does not pass into one that does.
func TestPropLosingDataNeverMakesACheckPass(t *testing.T) {
	proptest.Check(t, anyCheckOfACompleteRunWithLosses, func(t *rapid.T, g aCheckOfARunWithLosses) {
		whole := judgeRun(t, g.check, g.whole.Events, onlyAtTheEnd(g.whole.Events))
		withLoss := judgeRun(t, g.check, g.events, g.judgeAfter)

		if withLoss.outcome == check.Pass && whole.outcome != check.Pass {
			t.Fatalf("%s passes with data lost, but is %s on the whole run\n%s\nevents:\n%s",
				describe(g.check), whole.outcome, withLoss.report, proptest.Describe(g.events))
		}
	})
}

// anyCheckOfARunWithoutItsEnd is a check and a run that stops at any
// point before its end, so the drain never completes.
func anyCheckOfARunWithoutItsEnd(t *rapid.T) aCheckOfARun {
	run := proptest.AnyRun(t)
	stop := rapid.IntRange(0, len(run.Events)-1).Draw(t, "stop before event")
	cut := run.Events[:stop]
	return aCheckOfARun{check: anyCheck(t), events: cut, judgeAfter: asTracesSettle(t, cut)}
}

// "The whole run is incomplete if ... the drain did not complete." A run
// that stops before its end never passes a check.
func TestPropARunWithoutItsEndNeverPasses(t *testing.T) {
	proptest.Check(t, anyCheckOfARunWithoutItsEnd, func(t *rapid.T, g aCheckOfARun) {
		got := judgeRun(t, g.check, g.events, g.judgeAfter)

		if got.outcome == check.Pass {
			t.Fatalf("%s passes a run that stopped before its end\n%s\nevents:\n%s",
				describe(g.check), got.report, proptest.Describe(g.events))
		}
	})
}

// anAlwaysCheckOfARun is always(a, s) and a run. a and s do not both
// select logs, which validation refuses.
type anAlwaysCheckOfARun struct {
	a, s   query.Expr
	run    proptest.Run
	always aCheckOfARun
}

func anyAlwaysCheckOfAnyRun(t *rapid.T) anAlwaysCheckOfARun {
	a, s, run := proptest.AnyQuery(t), proptest.AnyQuery(t), proptest.AnyRun(t)
	c := plan.Check{Kind: plan.CheckAlways, Name: "c", Anchor: selection.Format(a), Select: selection.Format(s)}
	refused := plan.Plan{Outputs: []plan.Output{{View: plan.View{Kind: plan.ViewCheck, Check: &c}, Emit: plan.Settled, Sink: plan.Sink{Kind: plan.SinkStderr}}}}.Validate() != nil
	if logs := query.SelectsLogs(a) && query.SelectsLogs(s); refused != logs {
		t.Fatalf("validation refuses %s: %t", describe(c), refused)
	} else if logs {
		t.Skip("logs always in logs")
	}
	return anAlwaysCheckOfARun{a: a, s: s, run: run, always: aCheckOfARun{check: c, events: run.Events, judgeAfter: asTracesSettle(t, run.Events)}}
}

// "always(a, s): Each item in a is also in s. It is never(a & ~s), with a
// as the anchor." So the verdicts are the same when a matches, and always
// is never exercised when a does not.
func TestPropAlwaysIsNeverOfWhatIsNotInIt(t *testing.T) {
	proptest.Check(t, anyAlwaysCheckOfAnyRun, func(t *rapid.T, g anAlwaysCheckOfARun) {
		always := judgeRun(t, g.always.check, g.always.events, g.always.judgeAfter)
		never := judgeRun(t, never(query.Inter{L: g.a, R: query.Not{X: g.s}}), g.run.Events, onlyAtTheEnd(g.run.Events))

		matches := 0
		for _, trace := range query.TracesOf(g.run.Forest()) {
			matches += len(query.Eval(g.a, trace).Spans)
		}
		switch {
		case matches > 0 && always.outcome != never.outcome:
			t.Fatalf("%s is %s, never(a & ~s) is %s\n%s\n%s\nevents:\n%s", describe(g.always.check), always.outcome, never.outcome, always.report, never.report, g.run)
		case matches == 0 && (always.outcome != check.Fail || !strings.Contains(always.report, "check never exercised")):
			t.Fatalf("%s: nothing matches the anchor, but the report is\n%s\nevents:\n%s", describe(g.always.check), always.report, g.run)
		}
	})
}
