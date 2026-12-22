package check_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/view"
)

func span(trace, id, parent, name string, status domain.SpanStatus) []domain.Event {
	evs := []domain.Event{
		domain.SpanUpserted{TraceID: trace, SpanID: id, Name: name, Status: status},
		domain.SpanClosed{TraceID: trace, SpanID: id},
	}
	if parent != "" {
		evs = append(evs, domain.SpanParentLinked{TraceID: trace, SpanID: id, ParentSpanID: parent})
	}
	return evs
}

// shop: two requests. r1 calls the db twice and fails in it; r2 calls it
// once. A cron job has no request.
func shop() *projection.Forest {
	f := projection.New()
	var evs []domain.Event
	evs = append(evs, span("t1", "r1", "", "request", 0)...)
	evs = append(evs, span("t1", "q1", "r1", "query", domain.SpanStatusError)...)
	evs = append(evs, span("t1", "q2", "r1", "query", 0)...)
	evs = append(evs, span("t2", "r2", "", "request", 0)...)
	evs = append(evs, span("t2", "q3", "r2", "query", 0)...)
	evs = append(evs, span("t3", "c", "", "cron", 0)...)
	for _, ev := range evs {
		f.Apply(ev)
	}
	return f
}

func judge(t *testing.T, c plan.Check, f *projection.Forest) (*check.View, []string) {
	t.Helper()
	if c.Name == "" {
		c.Name = c.Kind
	}
	v, err := check.New(c, check.Text)
	if err != nil {
		t.Fatal(err)
	}
	f.Finalize()
	v.Observe(domain.DrainComplete{}, f)
	return v, v.Finish(f)
}

func TestOutcomes(t *testing.T) {
	q := `span(name = "query")`
	r := `span(name = "request")`
	cases := map[string]struct {
		c    plan.Check
		want check.Outcome
		note string
	}{
		"never passes": {plan.Check{Kind: plan.CheckNever, Select: `span(name = "DROP")`}, check.Pass, ""},
		"never fails with the span": {plan.Check{Kind: plan.CheckNever, Select: `span(status = "error")`},
			check.Fail, "trace t1 revision"},
		"never with structure": {plan.Check{Kind: plan.CheckNever, Select: r + ` >> span(status = "error")`},
			check.Fail, "query (q1)"},
		"never with an anchor that never matched": {plan.Check{Kind: plan.CheckNever, Select: `span(name = "checkout") >> span()`},
			check.Fail, "check never exercised"},
		"never with a lower end that never matched": {plan.Check{Kind: plan.CheckNever, Select: `between(` + r + `, span(name = "checkout")) & span(status = "error")`},
			check.Fail, `check never exercised: span(name = "checkout")`},
		"never above, with an anchor that never matched": {plan.Check{Kind: plan.CheckNever, Select: `span(name = "checkout") << span()`},
			check.Fail, "check never exercised"},
		"never of a count, with an anchor that never matched": {plan.Check{Kind: plan.CheckNever, Select: `count(span(name = "checkout") >> span(), at_least = 2)`},
			check.Fail, "check never exercised"},
		"every passes": {plan.Check{Kind: plan.CheckEvery, Anchor: r, Select: q}, check.Pass, ""},
		"every fails for the anchor without one": {plan.Check{Kind: plan.CheckEvery, Anchor: `span()`, Select: q},
			check.Fail, "query (q1)"},
		"every with at_most": {plan.Check{Kind: plan.CheckEvery, Anchor: r, Select: q, Count: &plan.Count{Op: "at_most", N: 1}},
			check.Fail, "request (r1) has 2"},
		"every with at_least": {plan.Check{Kind: plan.CheckEvery, Anchor: r, Select: q, Count: &plan.Count{Op: "at_least", N: 1}},
			check.Pass, ""},
		"every whose anchor never matched": {plan.Check{Kind: plan.CheckEvery, Anchor: `span(name = "checkout")`, Select: q},
			check.Fail, "check never exercised"},
		"some passes":  {plan.Check{Kind: plan.CheckSome, Select: `span(name = "cron")`}, check.Pass, ""},
		"some fails":   {plan.Check{Kind: plan.CheckSome, Select: `span(name = "backup")`}, check.Fail, "nothing matched"},
		"count passes": {plan.Check{Kind: plan.CheckCount, Select: q, Count: &plan.Count{Op: "exactly", N: 3}}, check.Pass, ""},
		"count fails":  {plan.Check{Kind: plan.CheckCount, Select: q, Count: &plan.Count{Op: "at_most", N: 2}}, check.Fail, "3 matched, want at most 2"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v, lines := judge(t, c.c, shop())
			if v.Outcome() != c.want {
				t.Fatalf("outcome %s, want %s\n%s", v.Outcome(), c.want, strings.Join(lines, "\n"))
			}
			if !strings.Contains(strings.Join(lines, "\n"), c.note) {
				t.Fatalf("report lacks %q:\n%s", c.note, strings.Join(lines, "\n"))
			}
			want := map[check.Outcome]int{check.Pass: 0, check.Fail: check.FailExit, check.Incomplete: check.IncompleteExit}[c.want]
			if v.ExitCode() != want {
				t.Fatalf("exit %d, want %d", v.ExitCode(), want)
			}
		})
	}
}

func TestIncompleteNeverPasses(t *testing.T) {
	f := shop()
	// A span in t2 names a parent that never arrived.
	f.Apply(domain.SpanUpserted{TraceID: "t2", SpanID: "lost", Name: "query"})
	f.Apply(domain.SpanParentLinked{TraceID: "t2", SpanID: "lost", ParentSpanID: "gone"})
	f.Apply(domain.SpanClosed{TraceID: "t2", SpanID: "lost"})
	v, lines := judge(t, plan.Check{Kind: plan.CheckNever, Select: `span(name = "DROP")`}, f)
	if v.Outcome() != check.Incomplete || v.ExitCode() != check.IncompleteExit {
		t.Fatalf("outcome %s\n%s", v.Outcome(), strings.Join(lines, "\n"))
	}
	if !strings.Contains(strings.Join(lines, "\n"), "incomplete: unknown_parent") {
		t.Fatalf("no reason:\n%s", strings.Join(lines, "\n"))
	}
}

// A late span that arrives after a trace was judged gives it a new revision
// and a new judgement.
func TestLateSpanReopensTheJudgement(t *testing.T) {
	f := projection.New()
	for _, ev := range span("t", "r", "", "request", 0) {
		f.Apply(ev)
	}
	v, err := check.New(plan.Check{Kind: plan.CheckEvery, Name: "every",
		Anchor: `span(name = "request")`, Select: `span(name = "auth")`}, check.Text)
	if err != nil {
		t.Fatal(err)
	}
	v.Render(projection.OneTrace(f, "t"), view.Viewport{}) // settled: no auth yet

	for _, ev := range span("t", "a", "r", "auth", 0) {
		f.Apply(ev)
	}
	f.Finalize()
	v.Observe(domain.DrainComplete{}, f)
	lines := v.Finish(f)
	if v.Outcome() != check.Pass {
		t.Fatalf("outcome %s\n%s", v.Outcome(), strings.Join(lines, "\n"))
	}
}

// A judgement made before the trace was evicted stays.
func TestEvictedTraceKeepsItsJudgement(t *testing.T) {
	f := shop()
	v, err := check.New(plan.Check{Kind: plan.CheckNever, Name: "never", Select: `span(status = "error")`}, check.Text)
	if err != nil {
		t.Fatal(err)
	}
	v.Render(projection.OneTrace(f, "t1"), view.Viewport{})
	f.Apply(domain.ForestEvicted{TraceID: "t1"})
	f.Finalize()
	v.Observe(domain.DrainComplete{}, f)
	v.Finish(f)
	if v.Outcome() != check.Fail {
		t.Fatalf("outcome %s", v.Outcome())
	}
}

// TestLostDataNeverPasses checks that a check does not pass on data it
// did not see: a trace evicted before it was judged, or judged and then
// changed; shed telemetry; a drain that never completed; a run cut short.
func TestLostDataNeverPasses(t *testing.T) {
	noErrors := plan.Check{Kind: plan.CheckNever, Name: "never", Select: `span(name = "DROP")`}
	cases := map[string]struct {
		run    func(v *check.View, f *projection.Forest)
		want   check.Outcome
		reason string
	}{
		"evicted before it was judged": {
			run: func(v *check.View, f *projection.Forest) {
				f.Apply(domain.ForestEvicted{TraceID: "t1"})
				v.Observe(domain.ForestEvicted{TraceID: "t1"}, f)
				v.Observe(domain.DrainComplete{}, f)
			},
			want: check.Incomplete, reason: "trace t1 revision 0: incomplete: evicted",
		},
		"evicted after it was judged whole": {
			run: func(v *check.View, f *projection.Forest) {
				v.Render(projection.OneTrace(f, "t1"), view.Viewport{})
				f.Apply(domain.ForestEvicted{TraceID: "t1"})
				v.Observe(domain.ForestEvicted{TraceID: "t1"}, f)
				v.Observe(domain.DrainComplete{}, f)
			},
			want: check.Pass,
		},
		"changed after it was judged, then evicted": {
			run: func(v *check.View, f *projection.Forest) {
				v.Render(projection.OneTrace(f, "t1"), view.Viewport{})
				late := domain.SpanUpserted{TraceID: "t1", SpanID: "late", Name: "DROP"}
				f.Apply(late)
				v.Observe(late, f)
				f.Apply(domain.ForestEvicted{TraceID: "t1"})
				v.Observe(domain.ForestEvicted{TraceID: "t1"}, f)
				v.Observe(domain.DrainComplete{}, f)
			},
			want: check.Incomplete, reason: "incomplete: evicted",
		},
		"telemetry shed after a trace was judged": {
			run: func(v *check.View, f *projection.Forest) {
				v.Render(projection.OneTrace(f, "t1"), view.Viewport{})
				f.Apply(domain.ForestEvicted{TraceID: "t1"})
				v.Observe(domain.ForestEvicted{TraceID: "t1"}, f)
				f.Apply(domain.ForestShed{})
				v.Observe(domain.ForestShed{}, f)
				v.Observe(domain.DrainComplete{}, f)
			},
			want: check.Incomplete, reason: "trace t1 revision 8: incomplete: shed",
		},
		"the drain never completed": {
			run:  func(*check.View, *projection.Forest) {},
			want: check.Incomplete, reason: "incomplete run: drain_incomplete",
		},
		"the run was cut short": {
			run: func(v *check.View, f *projection.Forest) {
				v.Interrupt()
				v.Observe(domain.DrainComplete{}, f)
			},
			want: check.Incomplete, reason: "incomplete run: interrupted",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := shop()
			v, err := check.New(noErrors, check.Text)
			if err != nil {
				t.Fatal(err)
			}
			c.run(v, f)
			f.Finalize()
			out := strings.Join(v.Finish(f), "\n")
			if v.Outcome() != c.want || !strings.Contains(out, c.reason) {
				t.Fatalf("outcome %s, want %s with %q\n%s", v.Outcome(), c.want, c.reason, out)
			}
		})
	}

	t.Run("a failure stays a failure", func(t *testing.T) {
		f := shop()
		v, err := check.New(plan.Check{Kind: plan.CheckNever, Name: "never", Select: `span(status = "error")`}, check.Text)
		if err != nil {
			t.Fatal(err)
		}
		f.Apply(domain.ForestShed{})
		v.Observe(domain.ForestShed{}, f)
		f.Finalize()
		v.Finish(f)
		if v.Outcome() != check.Fail {
			t.Fatalf("outcome %s", v.Outcome())
		}
	})
}

func TestNDJSON(t *testing.T) {
	v, err := check.New(plan.Check{Kind: plan.CheckNever, Name: "no errors", Select: `span(status = "error")`}, check.NDJSON)
	if err != nil {
		t.Fatal(err)
	}
	f := shop()
	f.Finalize()
	v.Observe(domain.DrainComplete{}, f)
	lines := v.Finish(f)
	if len(lines) != 4 { // three traces and the run
		t.Fatalf("%d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	var first, last map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[3]), &last); err != nil {
		t.Fatal(err)
	}
	if first["check"] != "no errors" || first["trace_id"] != "t1" || first["outcome"] != "fail" ||
		first["evidence"].([]any)[0] != "t1/q1" || first["revision"] == nil {
		t.Fatalf("first record %v", first)
	}
	if last["outcome"] != "fail" || last["trace_id"] != nil {
		t.Fatalf("run record %v", last)
	}
}

// Cases the property tests found (prop_test.go), kept as plain tests.

// What arrives for a trace after it was evicted is not the trace: it does
// not earn a pass, and it does not undo a failure seen before.
func TestLateEventsAfterEviction(t *testing.T) {
	run := func(c plan.Check, judgeFirst bool) check.Outcome {
		v, err := check.New(c, check.Text)
		if err != nil {
			t.Fatal(err)
		}
		f := projection.New()
		apply := func(ev domain.Event) { f.Apply(ev); v.Observe(ev, f) }
		apply(domain.SpanUpserted{TraceID: "t", SpanID: "s", Name: "DROP", Status: domain.SpanStatusError})
		if judgeFirst {
			apply(domain.SpanClosed{TraceID: "t", SpanID: "s"})
			v.Render(projection.OneTrace(f, "t"), view.Viewport{})
		}
		apply(domain.ForestEvicted{TraceID: "t"})
		apply(domain.SpanClosed{TraceID: "t", SpanID: "s"}) // late: makes the span again, empty
		apply(domain.DrainComplete{})
		f.Finalize()
		v.Finish(f)
		return v.Outcome()
	}
	never := plan.Check{Kind: plan.CheckNever, Name: "never", Select: `span(status = "error")`}
	if got := run(never, false); got != check.Incomplete {
		t.Fatalf("evicted before it was judged, then a late event: %s, want incomplete", got)
	}
	if got := run(never, true); got != check.Fail {
		t.Fatalf("failed, evicted, then a late event: %s, want fail", got)
	}
}

// A selection that holds only a log on no real span is not empty: never
// fails on it, and so does a count of none.
func TestCountsLogsOnNoSpan(t *testing.T) {
	f := projection.New()
	f.Apply(domain.SpanUpserted{TraceID: "run", SpanID: "proc", Name: "process", Synthetic: true})
	f.Apply(domain.LogReceived{ID: "l1", TraceID: "run", SpanID: "proc", Body: "panic"})
	sel := `log() | span(attrs = {"n": exists()})`
	for name, c := range map[string]plan.Check{
		"never":           {Kind: plan.CheckNever, Select: sel},
		"count exactly 0": {Kind: plan.CheckCount, Select: sel, Count: &plan.Count{Op: "exactly", N: 0}},
	} {
		if v, lines := judge(t, c, f); v.Outcome() != check.Fail {
			t.Fatalf("%s: %s\n%s", name, v.Outcome(), strings.Join(lines, "\n"))
		}
	}
	if v, lines := judge(t, plan.Check{Kind: plan.CheckSome, Select: sel}, f); v.Outcome() != check.Pass {
		t.Fatalf("some: %s\n%s", v.Outcome(), strings.Join(lines, "\n"))
	}
}

// A trace's revision starts again after an eviction, so the same number
// does not mean the same trace: what arrives afterwards is judged.
func TestJudgesAgainAfterEviction(t *testing.T) {
	v, err := check.New(plan.Check{Kind: plan.CheckNever, Name: "never", Select: `span(status = "error")`}, check.Text)
	if err != nil {
		t.Fatal(err)
	}
	f := projection.New()
	apply := func(ev domain.Event) { f.Apply(ev); v.Observe(ev, f) }
	apply(domain.SpanUpserted{TraceID: "t", SpanID: "a", Name: "fine"})
	apply(domain.SpanClosed{TraceID: "t", SpanID: "a"})
	v.Render(projection.OneTrace(f, "t"), view.Viewport{}) // passes, at revision 2
	apply(domain.ForestEvicted{TraceID: "t"})
	apply(domain.SpanUpserted{TraceID: "t", SpanID: "b", Name: "DROP", Status: domain.SpanStatusError})
	apply(domain.SpanClosed{TraceID: "t", SpanID: "b"}) // revision 2 again
	apply(domain.DrainComplete{})
	f.Finalize()
	v.Finish(f)
	if v.Outcome() != check.Fail {
		t.Fatalf("outcome %s, want fail", v.Outcome())
	}
}
