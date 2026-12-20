package query_test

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
)

// These are property tests: each states a law of the query language and
// checks it on generated runs and queries (see internal/proptest). A
// failure prints the query and the events, shrunk, and rapid stores it in
// testdata/rapid to run again; commit that file with the fix.

func ids(set map[string]bool) string { return strings.Join(slices.Sorted(maps.Keys(set)), " ") }

func subset(a, b map[string]bool) bool {
	for id := range a {
		if !b[id] {
			return false
		}
	}
	return true
}

// world is a generated run and what a failure should print of it.
type world struct {
	events []domain.Event
	forest *projection.Forest
	traces map[string]*query.Trace
}

func drawWorld(t *rapid.T) world {
	evs := proptest.Events(t, proptest.Shape{Awkward: true})
	f := proptest.Forest(evs)
	return world{events: evs, forest: f, traces: query.TracesOf(f)}
}

// spans are the spans of the trace a query can select.
func (w world) spans(trace string) []*projection.Span {
	var out []*projection.Span
	for sp := range w.forest.Spans() {
		if sp.TraceID == trace && !sp.Synthetic && !sp.Declared {
			out = append(out, sp)
		}
	}
	return out
}

func (w world) logs(trace string) []*projection.Log {
	var out []*projection.Log
	for l := range w.forest.Logs() {
		if l.TraceID == trace {
			out = append(out, l)
		}
	}
	return out
}

func (w world) failf(t *rapid.T, format string, args ...any) {
	t.Helper()
	t.Fatalf(format+"\nevents:\n%s", append(args, proptest.Describe(w.events))...)
}

// show is what a failure prints of a result.
func show(r query.Result) string { return "spans [" + ids(r.Spans) + "] logs [" + ids(r.Logs) + "]" }

func same(a, b query.Result) bool { return maps.Equal(a.Spans, b.Spans) && maps.Equal(a.Logs, b.Logs) }

func within(a, b query.Result) bool { return subset(a.Spans, b.Spans) && subset(a.Logs, b.Logs) }

func union(a, b query.Result) query.Result {
	both := query.Result{Spans: maps.Clone(a.Spans), Logs: maps.Clone(a.Logs)}
	maps.Copy(both.Spans, b.Spans)
	maps.Copy(both.Logs, b.Logs)
	return both
}

// Each test below is written as proptest.Check(t, setup, test): the
// setup function draws the case, and the test runs the code and then
// checks the result.

// aRunAndQueries is the setup of a law: a run, and the queries the law is
// about. The laws call them A and B.
type aRunAndQueries struct {
	world
	a, b query.Expr
}

func aRunAndAQuery(t *rapid.T) aRunAndQueries {
	return aRunAndQueries{world: drawWorld(t), a: proptest.AnyQuery(t)}
}

func aRunAndTwoQueries(t *rapid.T) aRunAndQueries {
	return aRunAndQueries{world: drawWorld(t), a: proptest.AnyQuery(t), b: proptest.AnyQuery(t)}
}

func aRunAndAQueryOneLogDecides(t *rapid.T) aRunAndQueries {
	q := proptest.QueryOneLogDecides(t)
	if proptest.NegatesLogs(q) {
		// Open question: !log{…} evaluates to spans, but one log at a
		// time it means the logs that do not match. Until that is
		// decided the two forms are known to differ; then drop this.
		t.Skip("!log{…}: semantics not decided")
	}
	return aRunAndQueries{world: drawWorld(t), a: q}
}

func aRunAndAQueryOneSpanDecides(t *rapid.T) aRunAndQueries {
	return aRunAndQueries{world: drawWorld(t), a: proptest.QueryOneSpanDecides(t)}
}

// selects evaluates a query over each trace of the run: trace → result.
func (g aRunAndQueries) selects(q query.Expr) map[string]query.Result {
	out := map[string]query.Result{}
	for id, tr := range g.traces {
		out[id] = query.Eval(q, tr)
	}
	return out
}

// logsMatching asks MatchesLog of each log on its own: trace → log ids.
func (g aRunAndQueries) logsMatching(q query.Expr) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for id := range g.traces {
		out[id] = map[string]bool{}
		for _, l := range g.logs(id) {
			if query.MatchesLog(q, l) {
				out[id][l.ID] = true
			}
		}
	}
	return out
}

// spansMatching asks Matches of each span on its own: trace → span ids.
func (g aRunAndQueries) spansMatching(q query.Expr) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for id := range g.traces {
		out[id] = map[string]bool{}
		for _, sp := range g.spans(id) {
			if query.Matches(q, sp) {
				out[id][sp.ID] = true
			}
		}
	}
	return out
}

// broken fails the test: the law does not hold in the trace.
func (g aRunAndQueries) broken(t *rapid.T, trace, format string, args ...any) {
	t.Helper()
	queries := "A = " + query.Format(g.a)
	if g.b != nil {
		queries += "\nB = " + query.Format(g.b)
	}
	g.failf(t, "in trace %s: "+format+"\n%s", append(append([]any{trace}, args...), queries)...)
}

// "Format is the canonical text": a query prints as text that parses back
// to the same query.
func TestPropAQueryPrintsAsTextThatParsesBackToIt(t *testing.T) {
	proptest.Check(t, proptest.AnyQuery, func(t *rapid.T, q query.Expr) {
		text := query.Format(q)
		back, err := query.Parse(text)

		if err != nil {
			t.Fatalf("%s does not parse: %v", text, err)
		}
		if !proptest.SameQuery(q, back) {
			t.Fatalf("%s parsed to another query, which prints as %s", text, query.Format(back))
		}
	})
}

// Rule 4 lets the stream take a query "one log record decides". The
// stream then asks MatchesLog of each log as it arrives, and every other
// view evaluates the query over the whole trace. The two must select the
// same logs.
func TestPropAQueryOneLogDecidesSelectsTheSameLogsEitherWay(t *testing.T) {
	proptest.Check(t, aRunAndAQueryOneLogDecides, func(t *rapid.T, g aRunAndQueries) {
		overTheTrace := g.selects(g.a)
		oneLogAtATime := g.logsMatching(g.a)

		for trace := range g.traces {
			if !maps.Equal(overTheTrace[trace].Logs, oneLogAtATime[trace]) {
				g.broken(t, trace, "over the trace A selects logs [%s], one log at a time [%s]",
					ids(overTheTrace[trace].Logs), ids(oneLogAtATime[trace]))
			}
		}
	})
}

// The same for a query one span decides, which Matches answers.
func TestPropAQueryOneSpanDecidesSelectsTheSameSpansEitherWay(t *testing.T) {
	proptest.Check(t, aRunAndAQueryOneSpanDecides, func(t *rapid.T, g aRunAndQueries) {
		overTheTrace := g.selects(g.a)
		oneSpanAtATime := g.spansMatching(g.a)

		for trace := range g.traces {
			if !maps.Equal(overTheTrace[trace].Spans, oneSpanAtATime[trace]) {
				g.broken(t, trace, "over the trace A selects spans [%s], one span at a time [%s]",
					ids(overTheTrace[trace].Spans), ids(oneSpanAtATime[trace]))
			}
		}
	})
}

// The operators, as the table under "Selections" in design/PIPELINE.md
// gives them. A and B are any two queries.

// "a & b: The items that are in a and in b."
func TestPropAndSelectsNoMoreThanEitherSide(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		a, b := g.selects(g.a), g.selects(g.b)
		aAndB := g.selects(query.Inter{L: g.a, R: g.b})
		bAndA := g.selects(query.Inter{L: g.b, R: g.a})
		aAndA := g.selects(query.Inter{L: g.a, R: g.a})

		for trace := range g.traces {
			if !same(aAndB[trace], bAndA[trace]) {
				g.broken(t, trace, "A & B is not B & A\nA & B: %s\nB & A: %s", show(aAndB[trace]), show(bAndA[trace]))
			}
			if !within(aAndB[trace], a[trace]) || !within(aAndB[trace], b[trace]) {
				g.broken(t, trace, "A & B has an item that A or B lacks\nA & B: %s\nA: %s\nB: %s", show(aAndB[trace]), show(a[trace]), show(b[trace]))
			}
			if !same(aAndA[trace], a[trace]) {
				g.broken(t, trace, "A & A is not A\nA & A: %s\nA: %s", show(aAndA[trace]), show(a[trace]))
			}
		}
	})
}

// "a | b: The items that are in a or in b."
func TestPropOrSelectsExactlyWhatEitherSideSelects(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		a, b := g.selects(g.a), g.selects(g.b)
		aOrB := g.selects(query.Either{L: g.a, R: g.b})

		for trace := range g.traces {
			if together := union(a[trace], b[trace]); !same(aOrB[trace], together) {
				g.broken(t, trace, "A || B: %s\nA and B together: %s", show(aOrB[trace]), show(together))
			}
		}
	})
}

// "~a: The items that are not in a." For spans: each span of the trace is
// in A or in !A and never in both, so !!A has the spans of A. (What !
// means for the logs of a log selection is the open question above.)
func TestPropNotSelectsEachSpanThatTheQueryDoesNot(t *testing.T) {
	proptest.Check(t, aRunAndAQuery, func(t *rapid.T, g aRunAndQueries) {
		a := g.selects(g.a)
		notA := g.selects(query.Not{X: g.a})
		notNotA := g.selects(query.Not{X: query.Not{X: g.a}})

		for trace := range g.traces {
			for _, sp := range g.spans(trace) {
				if a[trace].Spans[sp.ID] == notA[trace].Spans[sp.ID] {
					g.broken(t, trace, "span %s is in both A and !A, or in neither\nA: %s\n!A: %s", sp.ID, show(a[trace]), show(notA[trace]))
				}
			}
			if !maps.Equal(notNotA[trace].Spans, a[trace].Spans) {
				g.broken(t, trace, "!!A has other spans than A\nA: %s\n!!A: %s", show(a[trace]), show(notNotA[trace]))
			}
		}
	})
}

// "a >> b: The items in b that are below an item in a." and
// "b.child_of(a): The items in b whose parent is in a." A parent is one
// way of being above, so a child is also below.
func TestPropBelowSelectsFromTheRightSideAndIncludesChildren(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		b := g.selects(g.b)
		belowA := g.selects(query.Desc{Anc: g.a, Kid: g.b})
		childrenOfA := g.selects(query.Child{Parent: g.a, Kid: g.b})

		for trace := range g.traces {
			if !within(belowA[trace], b[trace]) {
				g.broken(t, trace, "A >> B has an item B lacks\nA >> B: %s\nB: %s", show(belowA[trace]), show(b[trace]))
			}
			if !within(childrenOfA[trace], belowA[trace]) {
				g.broken(t, trace, "A > B has an item A >> B lacks\nA > B: %s\nA >> B: %s", show(childrenOfA[trace]), show(belowA[trace]))
			}
		}
	})
}

// aSelectionAndANarrowerOne is a run, a selection A, and B: the same
// selection with one more condition inside the braces.
func aSelectionAndANarrowerOne(t *rapid.T) aRunAndQueries {
	kind := rapid.SampledFrom([]query.Kind{query.KindSpan, query.KindLog}).Draw(t, "kind")
	wide := proptest.Selection(t, kind)
	further := proptest.Pred(t, kind, 1)
	narrow := query.Select{Kind: kind, Pred: further}
	if wide.Pred != nil {
		narrow.Pred = query.PAnd{L: wide.Pred, R: further}
	}
	return aRunAndQueries{world: drawWorld(t), a: wide, b: narrow}
}

// Inside the braces, && adds a condition, and a further condition never
// selects more.
func TestPropAFurtherConditionNeverSelectsMore(t *testing.T) {
	proptest.Check(t, aSelectionAndANarrowerOne, func(t *rapid.T, g aRunAndQueries) {
		wide := g.selects(g.a)
		narrow := g.selects(g.b)

		for trace := range g.traces {
			if !within(narrow[trace], wide[trace]) {
				g.broken(t, trace, "B, which is A with a further condition, selects more\nA: %s\nB: %s", show(wide[trace]), show(narrow[trace]))
			}
		}
	})
}

// A property that holds because nothing was selected shows nothing. This
// checks the generators: a healthy share of queries select something, and
// each operator and each awkward shape turns up.
func TestPropGeneratorsAreNotVacuous(t *testing.T) {
	type sample struct {
		selected, logs, anyLogs, standIn, declared, unknownParent bool
		ops                                                       map[string]bool
	}
	gen := rapid.Custom(func(t *rapid.T) sample {
		w := drawWorld(t)
		e := proptest.Query(t, proptest.Queries{})
		s := sample{ops: map[string]bool{}}
		for _, tr := range w.traces {
			r := query.Eval(e, tr)
			s.selected = s.selected || !r.Empty()
			s.logs = s.logs || len(r.Logs) > 0
			s.anyLogs = s.anyLogs || len(w.logs(tr.ID)) > 0
		}
		for _, ev := range w.events {
			switch ev := ev.(type) {
			case domain.SpanUpserted:
				s.standIn = s.standIn || ev.Synthetic
			case domain.LogReceived:
				s.declared = s.declared || ev.DeclaredSpanID != ""
			case domain.SpanParentLinked:
				s.unknownParent = s.unknownParent || ev.ParentSpanID == proptest.UnknownParent
			}
		}
		for _, op := range []string{" && ", " || ", " & ", "!", " > ", " >> ", " ~> ", "count(", "duration", "log{", "=~", "*=", "exists("} {
			s.ops[op] = strings.Contains(query.Format(e), op)
		}
		return s
	})

	const n = 400
	count := map[string]int{}
	for i := range n {
		s := gen.Example(i)
		for name, hit := range map[string]bool{
			"selected something": s.selected, "selected logs": s.logs, "has logs": s.anyLogs,
			"stand-in span": s.standIn, "log on a missing span": s.declared, "unknown parent": s.unknownParent,
		} {
			if hit {
				count[name]++
			}
		}
		for op, hit := range s.ops {
			if hit {
				count[op]++
			}
		}
	}
	atLeast := map[string]int{
		"selected something": n * 30 / 100, "selected logs": n * 8 / 100, "has logs": n * 80 / 100,
		"stand-in span": n * 30 / 100, "log on a missing span": n * 10 / 100, "unknown parent": n * 10 / 100,
		" && ": n / 20, " || ": n / 20, " & ": n / 20, "!": n / 20, " > ": n / 20, " >> ": n / 20,
		" ~> ": n / 40, "count(": n / 40, "duration": n / 20,
		"log{": n / 5, "=~": n / 40, "*=": n / 40, "exists(": n / 20,
	}
	for name, min := range atLeast {
		if count[name] < min {
			t.Errorf("%s: %d of %d cases, want at least %d", name, count[name], n, min)
		}
	}
	t.Logf("of %d cases: %v", n, count)
}

// "A ~> B (B with an earlier sibling in A)": it selects from B only.
func TestPropAfterSelectsFromTheRightSide(t *testing.T) {
	proptest.Check(t, aRunAndTwoQueries, func(t *rapid.T, g aRunAndQueries) {
		b := g.selects(g.b)
		afterA := g.selects(query.After{Prev: g.a, Next: g.b})

		for trace := range g.traces {
			if !within(afterA[trace], b[trace]) {
				g.broken(t, trace, "A ~> B has an item B lacks\nA ~> B: %s\nB: %s", show(afterA[trace]), show(b[trace]))
			}
		}
	})
}

// aRunAQueryAndACount is a run, a query A, and the N of count(A) >= N.
type aRunAQueryAndACount struct {
	aRunAndQueries
	n int64
}

func anyRunQueryAndCount(t *rapid.T) aRunAQueryAndACount {
	return aRunAQueryAndACount{aRunAndQueries: aRunAndAQuery(t), n: rapid.Int64Range(0, 3).Draw(t, "N")}
}

// "count(A) >= N keeps the items of A only if the trace has that many":
// it selects all of A or nothing, and all of A when N is 0.
func TestPropACountKeepsAllOfTheSelectionOrNone(t *testing.T) {
	proptest.Check(t, anyRunQueryAndCount, func(t *rapid.T, g aRunAQueryAndACount) {
		a := g.selects(g.a)
		counted := g.selects(query.Count{X: g.a, Op: query.Ge, N: g.n})

		for trace := range g.traces {
			if !counted[trace].Empty() && !same(counted[trace], a[trace]) {
				g.broken(t, trace, "count(A) >= %d kept part of A\ncounted: %s\nA: %s", g.n, show(counted[trace]), show(a[trace]))
			}
			if g.n == 0 && !same(counted[trace], a[trace]) {
				g.broken(t, trace, "count(A) >= 0 is not A\ncounted: %s\nA: %s", show(counted[trace]), show(a[trace]))
			}
		}
	})
}

// aRunAndAQueryWithVariablesThatValidationAccepts: the query A uses
// variables, and CheckVars has no complaint about them.
func aRunAndAQueryWithVariablesThatValidationAccepts(t *rapid.T) aRunAndQueries {
	q := proptest.Query(t, proptest.Queries{Vars: true})
	if query.CheckVars(q) != nil {
		t.Skip("validation rejects the query: nothing to hold it to")
	}
	return aRunAndQueries{world: drawWorld(t), a: q}
}

// "Plan validation rejects a variable that nothing binds, because a
// comparison with such a variable is true for every value." So a query
// that validation (CheckVars) accepts never compares with a variable
// that nothing has bound.
func TestPropAVariableThatValidationAcceptsIsAlwaysBound(t *testing.T) {
	var comparedUnbound []string
	defer query.SetUnboundHook(func(name string) { comparedUnbound = append(comparedUnbound, name) })()

	proptest.Check(t, aRunAndAQueryWithVariablesThatValidationAccepts, func(t *rapid.T, g aRunAndQueries) {
		comparedUnbound = nil
		g.selects(g.a)

		if len(comparedUnbound) > 0 {
			t.Fatalf("%s passes validation, but evaluating it compared with unbound %v\nevents:\n%s",
				query.Format(g.a), comparedUnbound, proptest.Describe(g.events))
		}
	})
}

// aRunAndABoundVariable is a run and a query whose anchor binds a
// variable that the other side uses: span{ n = $x } >> span{ k = $x * 2 }.
type aRunAndABoundVariable struct {
	aRunAndQueries // A is the query
	bound          proptest.BoundQuery
}

func anyRunAndBoundVariable(t *rapid.T) aRunAndABoundVariable {
	b := proptest.Bound(t)
	if err := query.Check(b.Expr); err != nil {
		t.Fatal(err)
	}
	if err := query.CheckVars(b.Expr); err != nil {
		t.Fatalf("%s: %v", query.Format(b.Expr), err)
	}
	return aRunAndABoundVariable{aRunAndQueries: aRunAndQueries{world: drawWorld(t), a: b.Expr}, bound: b}
}

// writtenOut evaluates the query once for each value the variable's field
// has on a span of the trace, with the variable written out as that
// value, and joins the results: trace → result.
func (g aRunAndABoundVariable) writtenOut() map[string]query.Result {
	out := map[string]query.Result{}
	for id, tr := range g.traces {
		joined := query.Result{Spans: map[string]bool{}, Logs: map[string]bool{}}
		seen := map[string]bool{}
		for _, sp := range g.spans(id) {
			v, ok := attrOf(sp.Attributes, g.bound.Field.Name)
			if key := v.Kind().String() + ":" + v.String(); !ok || seen[key] {
				continue
			} else {
				seen[key] = true
			}
			b := g.bound
			one := proptest.Relate(b.Rel, proptest.WithValue(b.Anchor, b.Var, v), proptest.WithValue(b.Kid, b.Var, v))
			joined = union(joined, query.Eval(one, tr))
		}
		out[id] = joined
	}
	return out
}

// "A variable binds to a value in the anchor. The check then uses that
// value below the anchor." So the query selects what it would with the
// variable written out as each value the anchor's spans have, in turn.
func TestPropAVariableStandsForEachValueItsAnchorHas(t *testing.T) {
	proptest.Check(t, anyRunAndBoundVariable, func(t *rapid.T, g aRunAndABoundVariable) {
		withTheVariable := g.selects(g.a)
		writtenOut := g.writtenOut()

		for trace := range g.traces {
			if !same(withTheVariable[trace], writtenOut[trace]) {
				g.broken(t, trace, "with the variable: %s\nwritten out as each value: %s", show(withTheVariable[trace]), show(writtenOut[trace]))
			}
		}
	})
}

func attrOf(attrs []domain.Attr, key string) (domain.Value, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return domain.Value{}, false
}

// The share of queries with variables that CheckVars accepts and rejects:
// both must turn up for TestPropAVariableThatValidationAcceptsIsAlwaysBound to
// mean anything.
func TestPropVariableGeneratorIsNotVacuous(t *testing.T) {
	gen := rapid.Custom(func(t *rapid.T) query.Expr { return proptest.Query(t, proptest.Queries{Vars: true}) })
	const n = 400
	var with, accepted, rejected int
	for i := range n {
		e := gen.Example(i)
		if len(query.Vars(e)) == 0 {
			continue
		}
		with++
		if query.CheckVars(e) == nil {
			accepted++
		} else {
			rejected++
		}
	}
	if with < n/4 || accepted < n/10 || rejected < n/20 {
		t.Errorf("of %d queries, %d have variables: %d accepted, %d rejected", n, with, accepted, rejected)
	}
	t.Logf("of %d queries, %d have variables: %d accepted, %d rejected", n, with, accepted, rejected)
}

// A selection that reads the trace's duration is not one a single record
// decides: the stream, which has only the record, must not take it.
func TestTraceDurationNeedsTheTrace(t *testing.T) {
	for _, src := range []string{`span{ trace:duration > 1s }`, `log{ log:body *= "x" && trace:duration > 1s }`, `!log{ trace:duration < 1s }`} {
		e, err := query.Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, local := query.RecordLocal(e); local {
			t.Fatalf("RecordLocal(%s) is true", src)
		}
	}
}
