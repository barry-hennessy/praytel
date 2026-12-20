package query_test

import (
	"fmt"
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

func union(a, b map[string]bool) map[string]bool {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

// inEachTrace hands law a way to evaluate a query in one trace of w, for
// each trace in turn. law returns "" when it holds, or what went wrong.
func (w world) inEachTrace(t *rapid.T, law func(selects func(query.Expr) query.Result) string, queries ...query.Expr) {
	t.Helper()
	named := ""
	for i, q := range queries {
		named += fmt.Sprintf("\n%c = %s", 'A'+i, query.Format(q))
	}
	for id, tr := range w.traces {
		selects := func(e query.Expr) query.Result { return query.Eval(e, tr) }
		if wrong := law(selects); wrong != "" {
			w.failf(t, "in trace %s: %s%s", id, wrong, named)
		}
	}
}

// "Format is the canonical text": a query prints as text that parses back
// to the same query.
func TestPropAQueryPrintsAsTextThatParsesBackToIt(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		q := proptest.AnyQuery(t)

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
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		q := proptest.QueryOneLogDecides(t)
		if proptest.NegatesLogs(q) {
			// Open question: !log{…} evaluates to spans, but one log at a
			// time it means the logs that do not match. Until that is
			// decided the two forms are known to differ; then drop this.
			t.Skip("!log{…}: semantics not decided")
		}

		for id, tr := range w.traces {
			overTheTrace := query.Eval(q, tr).Logs
			oneAtATime := map[string]bool{}
			for _, l := range w.logs(id) {
				if query.MatchesLog(q, l) {
					oneAtATime[l.ID] = true
				}
			}

			if !maps.Equal(overTheTrace, oneAtATime) {
				w.failf(t, "%s in trace %s\nover the trace:    [%s]\none log at a time: [%s]", query.Format(q), id, ids(overTheTrace), ids(oneAtATime))
			}
		}
	})
}

// The same for a query one span decides, which Matches answers.
func TestPropAQueryOneSpanDecidesSelectsTheSameSpansEitherWay(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		q := proptest.QueryOneSpanDecides(t)

		for id, tr := range w.traces {
			overTheTrace := query.Eval(q, tr).Spans
			oneAtATime := map[string]bool{}
			for _, sp := range w.spans(id) {
				if query.Matches(q, sp) {
					oneAtATime[sp.ID] = true
				}
			}

			if !maps.Equal(overTheTrace, oneAtATime) {
				w.failf(t, "%s in trace %s\nover the trace:     [%s]\none span at a time: [%s]", query.Format(q), id, ids(overTheTrace), ids(oneAtATime))
			}
		}
	})
}

// The operators, as the table under "Selections" in design/PIPELINE.md
// gives them. A and B are any two queries.

// "a & b: The items that are in a and in b."
func TestPropAndSelectsNoMoreThanEitherSide(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		a, b := proptest.AnyQuery(t), proptest.AnyQuery(t)

		w.inEachTrace(t, func(selects func(query.Expr) query.Result) string {
			A, B := selects(a), selects(b)
			ab, ba := selects(query.Inter{L: a, R: b}), selects(query.Inter{L: b, R: a})
			switch {
			case !same(ab, ba):
				return "A & B is not B & A\nA & B: " + show(ab) + "\nB & A: " + show(ba)
			case !within(ab, A) || !within(ab, B):
				return "A & B has an item that A or B lacks\nA & B: " + show(ab) + "\nA: " + show(A) + "\nB: " + show(B)
			case !same(selects(query.Inter{L: a, R: a}), A):
				return "A & A is not A: " + show(A)
			}
			return ""
		}, a, b)
	})
}

// "a | b: The items that are in a or in b."
func TestPropOrSelectsExactlyWhatEitherSideSelects(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		a, b := proptest.AnyQuery(t), proptest.AnyQuery(t)

		w.inEachTrace(t, func(selects func(query.Expr) query.Result) string {
			A, B := selects(a), selects(b)
			either := selects(query.Either{L: a, R: b})
			both := query.Result{Spans: union(A.Spans, B.Spans), Logs: union(A.Logs, B.Logs)}
			if !same(either, both) {
				return "A || B: " + show(either) + "\nA and B together: " + show(both)
			}
			return ""
		}, a, b)
	})
}

// "~a: The items that are not in a." For spans: each span of the trace is
// in A or in !A and never in both, so !!A has the spans of A. (What !
// means for the logs of a log selection is the open question above.)
func TestPropNotSelectsEachSpanThatTheQueryDoesNot(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		a := proptest.AnyQuery(t)

		for id, tr := range w.traces {
			A := query.Eval(a, tr)
			notA := query.Eval(query.Not{X: a}, tr)
			notNotA := query.Eval(query.Not{X: query.Not{X: a}}, tr)

			for _, sp := range w.spans(id) {
				if A.Spans[sp.ID] == notA.Spans[sp.ID] {
					w.failf(t, "span %s of trace %s is in both or neither\nA = %s: %s\n!A: %s", sp.ID, id, query.Format(a), show(A), show(notA))
				}
			}
			if !maps.Equal(notNotA.Spans, A.Spans) {
				w.failf(t, "in trace %s, !!A has other spans than A\nA = %s: %s\n!!A: %s", id, query.Format(a), show(A), show(notNotA))
			}
		}
	})
}

// "a >> b: The items in b that are below an item in a." and
// "b.child_of(a): The items in b whose parent is in a." A parent is one
// way of being above, so a child is also below.
func TestPropBelowSelectsFromTheRightSideAndIncludesChildren(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		a, b := proptest.AnyQuery(t), proptest.AnyQuery(t)

		w.inEachTrace(t, func(selects func(query.Expr) query.Result) string {
			B := selects(b)
			below := selects(query.Desc{Anc: a, Kid: b})
			children := selects(query.Child{Parent: a, Kid: b})
			switch {
			case !within(below, B):
				return "A >> B has an item B lacks\nA >> B: " + show(below) + "\nB: " + show(B)
			case !within(children, below):
				return "A > B has an item A >> B lacks\nA > B: " + show(children) + "\nA >> B: " + show(below)
			}
			return ""
		}, a, b)
	})
}

// Inside the braces, && adds a condition, and a further condition never
// selects more.
func TestPropAFurtherConditionNeverSelectsMore(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		kind := rapid.SampledFrom([]query.Kind{query.KindSpan, query.KindLog}).Draw(t, "kind")
		wide := proptest.Selection(t, kind)
		further := proptest.Pred(t, kind, 1)
		narrow := query.Select{Kind: kind, Pred: further}
		if wide.Pred != nil {
			narrow.Pred = query.PAnd{L: wide.Pred, R: further}
		}

		w.inEachTrace(t, func(selects func(query.Expr) query.Result) string {
			if !within(selects(narrow), selects(wide)) {
				return query.Format(narrow) + ": " + show(selects(narrow)) + "\n" + query.Format(wide) + ": " + show(selects(wide))
			}
			return ""
		})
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
		for _, op := range []string{" && ", " || ", " & ", "!", " > ", " >> ", "log{", "=~", "*=", "exists("} {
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
		"log{": n / 5, "=~": n / 20, "*=": n / 20, "exists(": n / 20,
	}
	for name, min := range atLeast {
		if count[name] < min {
			t.Errorf("%s: %d of %d cases, want at least %d", name, count[name], n, min)
		}
	}
	t.Logf("of %d cases: %v", n, count)
}
