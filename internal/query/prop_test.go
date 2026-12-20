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

// Format is the canonical text: it parses back to the same tree.
func TestPropFormatParses(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		e := proptest.Query(t, proptest.Queries{})
		src := query.Format(e)
		back, err := query.Parse(src)
		if err != nil {
			t.Fatalf("%s does not parse: %v", src, err)
		}
		if !proptest.SameQuery(e, back) {
			t.Fatalf("%s parsed to another tree, which prints as %s", src, query.Format(back))
		}
	})
}

// A query that RecordLocal says one record decides selects exactly the
// records that Matches or MatchesLog accepts one at a time. The stream
// filters with the second and everything else evaluates the first, so
// they must not differ.
func TestPropOneRecordDecides(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		kind := rapid.SampledFrom([]query.Kind{query.KindSpan, query.KindLog}).Draw(t, "kind")
		e := proptest.Query(t, proptest.Queries{Local: true, Kind: kind})
		if k, local := query.RecordLocal(e); !local || k != kind {
			t.Fatalf("RecordLocal(%s) = %s, %t; want %s, true", query.Format(e), k, local, kind)
		}
		if kind == query.KindLog && proptest.NegatesLogs(e) {
			// Open question: !log{…} evaluates to spans, but one log at a
			// time it means the logs that do not match. Until that is
			// decided the two forms are known to differ; then drop this.
			t.Skip("!log{…}: semantics not decided")
		}
		for id, tr := range w.traces {
			got := query.Eval(e, tr)
			want := map[string]bool{}
			if kind == query.KindLog {
				for _, l := range w.logs(id) {
					if query.MatchesLog(e, l) {
						want[l.ID] = true
					}
				}
				if !maps.Equal(got.Logs, want) {
					w.failf(t, "%s in trace %s: Eval selects logs [%s], one at a time [%s]", query.Format(e), id, ids(got.Logs), ids(want))
				}
				continue
			}
			for _, sp := range w.spans(id) {
				if query.Matches(e, sp) {
					want[sp.ID] = true
				}
			}
			if !maps.Equal(got.Spans, want) {
				w.failf(t, "%s in trace %s: Eval selects spans [%s], one at a time [%s]", query.Format(e), id, ids(got.Spans), ids(want))
			}
		}
	})
}

// The laws of the operators.
func TestPropLaws(t *testing.T) {
	same := func(a, b query.Result) bool { return maps.Equal(a.Spans, b.Spans) && maps.Equal(a.Logs, b.Logs) }
	within := func(a, b query.Result) bool { return subset(a.Spans, b.Spans) && subset(a.Logs, b.Logs) }
	show := func(r query.Result) string { return "spans [" + ids(r.Spans) + "] logs [" + ids(r.Logs) + "]" }

	rapid.Check(t, func(t *rapid.T) {
		w := drawWorld(t)
		a := proptest.Query(t, proptest.Queries{})
		b := proptest.Query(t, proptest.Queries{})
		sel := proptest.Selection(t, rapid.SampledFrom([]query.Kind{query.KindSpan, query.KindLog}).Draw(t, "kind"))
		extra := proptest.Pred(t, sel.Kind, 1)
		if err := query.Check(query.Select{Kind: sel.Kind, Pred: extra}); err != nil {
			t.Fatal(err)
		}
		narrowed := query.Select{Kind: sel.Kind, Pred: extra}
		if sel.Pred != nil {
			narrowed.Pred = query.PAnd{L: sel.Pred, R: extra}
		}

		for id, tr := range w.traces {
			eval := func(e query.Expr) query.Result { return query.Eval(e, tr) }
			A, B := eval(a), eval(b)
			law := func(name string, ok bool, got, want query.Result) {
				if !ok {
					w.failf(t, "%s fails in trace %s\nA = %s\nB = %s\n got %s\nwant %s", name, id, query.Format(a), query.Format(b), show(got), show(want))
				}
			}
			r := eval(query.Inter{L: a, R: a})
			law("A & A = A", same(r, A), r, A)
			r, r2 := eval(query.Inter{L: a, R: b}), eval(query.Inter{L: b, R: a})
			law("A & B = B & A", same(r, r2), r, r2)
			law("A & B within A", within(r, A), r, A)
			r, r2 = eval(query.Either{L: a, R: b}), eval(query.Either{L: b, R: a})
			law("A || B = B || A", same(r, r2), r, r2)
			law("A within A || B", within(A, r), A, r)
			r, r2 = eval(query.Both{L: a, R: b}), eval(query.Both{L: b, R: a})
			law("A && B = B && A", same(r, r2), r, r2)

			// ! is about spans: the spans not in A, and twice is the spans of A.
			r = eval(query.Not{X: query.Not{X: a}})
			law("!!A has the spans of A", maps.Equal(r.Spans, A.Spans), r, A)
			r = eval(query.Not{X: a})
			for _, sp := range w.spans(id) {
				if r.Spans[sp.ID] == A.Spans[sp.ID] {
					law("each span is in A or in !A, not both", false, r, A)
				}
			}

			child, desc := eval(query.Child{Parent: a, Kid: b}), eval(query.Desc{Anc: a, Kid: b})
			law("A > B within A >> B", within(child, desc), child, desc)
			law("A >> B within B", within(desc, B), desc, B)

			wide, narrow := eval(sel), eval(narrowed)
			if !within(narrow, wide) {
				w.failf(t, "a further condition selected more in trace %s\n%s: %s\n%s: %s", id, query.Format(narrowed), show(narrow), query.Format(sel), show(wide))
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
