package check_test

import (
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

var update = flag.Bool("update", false, "write the golden files of the failure reports")

// orders is a run of the shop: four orders, the last without a charge. The
// third charge is slow and has no card type.
func orders() *projection.Forest {
	f := projection.New()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(trace, id, parent, service, name string, took time.Duration, attrs ...domain.Attr) {
		f.Apply(domain.SpanUpserted{TraceID: trace, SpanID: id, Name: name, Component: service,
			Status: domain.SpanStatusOK, StartTime: at, EndTime: at.Add(took), Attributes: attrs,
			Resource: domain.Resource{Attributes: []domain.Attr{{Key: "service.name", Value: domain.StringValue(service)}}}})
		if parent != "" {
			f.Apply(domain.SpanParentLinked{TraceID: trace, SpanID: id, ParentSpanID: parent})
		}
		f.Apply(domain.SpanClosed{TraceID: trace, SpanID: id})
		at = at.Add(time.Millisecond)
	}
	str := func(k, v string) domain.Attr { return domain.Attr{Key: k, Value: domain.StringValue(v)} }
	for i, order := range []string{"A-1001", "A-1002", "A-1003", "A-1004"} {
		tr := "trace-" + order
		add(tr, "web", "", "web", "Orders.Create", 40*time.Millisecond, str("customer", "ada"), str("order.id", order))
		add(tr, "place", "web", "checkout", "Orders.Place", 30*time.Millisecond, domain.Attr{Key: "items", Value: domain.Int64Value(int64(i + 1))})
		switch i {
		case 0, 1:
			add(tr, "charge", "place", "payments", "Gateway.Charge", 10*time.Millisecond, str("card.type", "visa"))
		case 2:
			add(tr, "charge", "place", "payments", "Gateway.Charge", 2*time.Second)
		}
	}
	return f
}

// The failure reports, as text and as NDJSON.
func TestNearMissReports(t *testing.T) {
	charge := `span(name = "Gateway.Charge"`
	checks := []plan.Check{
		{Kind: plan.CheckCount, Name: `exactly(1, span(name = "Gateway.Charge", status = "error"))`,
			Select: charge + `, status = "error")`, Count: &plan.Count{Op: "exactly", N: 1}},
		{Kind: plan.CheckSome, Name: "a slow declined charge",
			Select: charge + `, status = "error", duration = longer_than("1s"), attrs = {"card.type": match("amex|visa")})`},
		{Kind: plan.CheckEvery, Name: "each order has a quick charge",
			Anchor: `span(name = "Orders.Create")`, Select: charge + `, duration = shorter_than("1s"))`},
		{Kind: plan.CheckAlways, Name: "each charge has a card",
			Anchor: `span(service = "payments")`, Select: charge + `, attrs = {"card.type": exists()})`},
		{Kind: plan.CheckEvery, Name: "a variable", Anchor: `span(name = "Orders.Create", attrs = {"order.id": var("o")})`,
			Select: `span(name = "Orders.Place", attrs = {"items": exists(), "order": var("o")})`},
		{Kind: plan.CheckEvery, Name: "arithmetic", Anchor: `span(name = "Orders.Place", attrs = {"items": var("n")})`,
			Select: charge + `, attrs = {"units": var("n") * 2})`},
		{Kind: plan.CheckNever, Name: "an anchor that never matched",
			Select: `span(name = "Orders.Place", status = "error") >> span(service = "inventory")`},
		{Kind: plan.CheckSome, Name: "no identity", Select: `span(status = "error")`},
		{Kind: plan.CheckSome, Name: "any name but one", Select: `span(name = ~eq("Refund"), status = "error")`},
		{Kind: plan.CheckAlways, Name: "about another span",
			Anchor: `span(service = "payments")`, Select: `span(name = "Orders.Place", status = "error")`},
		{Kind: plan.CheckCount, Name: "what the selection matches",
			Select: charge + `, status = "ok") | ` + charge + `, status = "error")`, Count: &plan.Count{Op: "at_least", N: 5}},
		{Kind: plan.CheckSome, Name: "no such name", Select: `span(name = "Refund", status = "error")`},
		{Kind: plan.CheckNever, Name: "too many, not too few", Select: charge + `, status = "ok")`},
		{Kind: plan.CheckSome, Name: "a log", Select: `log(body = contains("refund"))`},
	}
	for format, file := range map[check.Format]string{check.Text: "testdata/nearmiss.txt", check.NDJSON: "testdata/nearmiss.ndjson"} {
		var out []string
		for _, c := range checks {
			v, err := check.New(c, format)
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			f := orders()
			f.Finalize()
			v.Observe(domain.DrainComplete{}, f)
			out = append(out, v.Finish(f)...)
		}
		got := strings.Join(out, "\n") + "\n"
		if *update {
			if err := os.WriteFile(file, []byte(got), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s: got\n%s\nwant\n%s", file, got, want)
		}
	}
}

// A trace that was evicted is not searched: what is left of it is not the
// trace.
func TestAnEvictedTraceHasNoNearMiss(t *testing.T) {
	v, err := check.New(plan.Check{Kind: plan.CheckSome, Name: "c", Select: `span(name = "Orders.Create", status = "error")`}, check.Text)
	if err != nil {
		t.Fatal(err)
	}
	f := orders()
	for _, id := range []string{"A-1001", "A-1002", "A-1003"} {
		v.Observe(domain.ForestEvicted{TraceID: "trace-" + id}, f)
	}
	v.Observe(domain.DrainComplete{}, f)
	report := strings.Join(v.Finish(f), "\n")
	if strings.Count(report, "near miss") != 1 || !strings.Contains(report, `{order.id="A-1004"}`) {
		t.Fatalf("report:\n%s", report)
	}
}

// aNearMiss is what the NDJSON report says of one.
type aNearMiss struct {
	TraceID  string `json:"trace_id"`
	SpanID   string `json:"span_id"`
	Selector string `json:"selector"`
	Fields   []struct {
		Field string  `json:"field"`
		Want  string  `json:"want"`
		Got   *string `json:"got"`
	} `json:"fields"`
}

// failureOf runs c over the run and gives its outcome, the notes and near
// misses of its NDJSON record of the run (nil if it has none), and its text
// report.
func failureOf(t *rapid.T, c plan.Check, run proptest.Run) (out check.Outcome, notes []string, misses *[]aNearMiss, text string) {
	report := func(format check.Format) (*check.View, []string) {
		v, err := check.New(c, format)
		if err != nil {
			t.Fatal(err)
		}
		f := run.Forest()
		for _, ev := range run.Events {
			v.Observe(ev, f)
		}
		f.Finalize()
		return v, v.Finish(f)
	}
	v, lines := report(check.NDJSON)
	var last struct {
		Notes      []string     `json:"notes"`
		NearMisses *[]aNearMiss `json:"near_misses"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	_, lines = report(check.Text)
	return v.Outcome(), last.Notes, last.NearMisses, strings.Join(lines, "\n")
}

// anyCheckLikelyToMissAndARun is a check whose selections are likely to be missed by
// little: selectors with a name and more, on their own or combined.
func anyCheckLikelyToMissAndARun(t *rapid.T) aCheckOfAWholeRun {
	c := anyCheck(t)
	near := func(label string) string {
		var s query.Expr = proptest.Selection(t, query.KindSpan)
		if rapid.IntRange(0, 2).Draw(t, label) > 0 {
			run := []string{`span(name = "GET", status = "error")`, `span(name = "query", kind = "client", status = "ok")`, `span(component = "api", attrs = {"k": 1})`}
			q, err := selection.Parse(rapid.SampledFrom(run).Draw(t, label+" selector"))
			if err != nil {
				t.Fatal(err)
			}
			if rapid.Bool().Draw(t, label+" alone") {
				return selection.Format(q)
			}
			s = query.Inter{L: s, R: q}
		}
		return selection.Format(s)
	}
	if rapid.Bool().Draw(t, "near") {
		c.Select = near("select")
	}
	if rapid.IntRange(0, 3).Draw(t, "count") == 0 {
		c = plan.Check{Kind: plan.CheckCount, Name: "c", Select: c.Select, Count: &plan.Count{
			Op: rapid.SampledFrom([]string{"at_least", "at_most", "exactly"}).Draw(t, "op"), N: rapid.IntRange(0, 4).Draw(t, "n")}}
	}
	return aCheckOfAWholeRun{check: c, run: proptest.CompleteRun(t)}
}

type aCheckOfAWholeRun struct {
	check plan.Check
	run   proptest.Run
}

func mustParse(t *rapid.T, text string) query.Expr {
	q, err := selection.Parse(text)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return q
}

// spanSelectors are the span selectors of q that are not under a ~.
func spanSelectors(q query.Expr) []query.Select {
	switch q := q.(type) {
	case query.Select:
		if q.Kind == query.KindSpan {
			return []query.Select{q}
		}
	case query.Not:
	default:
		var out []query.Select
		for _, p := range query.Parts(q) {
			out = append(out, spanSelectors(p)...)
		}
		return out
	}
	return nil
}

func isIdentity(f query.Field) bool {
	return slices.Contains([]string{"name", "service", "component"}, f.String())
}

// holds is what the reference evaluator says of one condition on one span.
func holds(f *projection.Forest, trace, span string, c selection.Condition) bool {
	return proptest.Reference(query.Select{Kind: query.KindSpan, Pred: c.Pred}, f, trace).Spans[span]
}

// The rules of near misses, on each report: see the comments below.
func TestPropNearMisses(t *testing.T) {
	proptest.Check(t, anyCheckLikelyToMissAndARun, func(t *rapid.T, g aCheckOfAWholeRun) {
		outcome, notes, reported, text := failureOf(t, g.check, g.run)
		fatal := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("%s\n"+format+"\n%s\nevents:\n%s", append(append([]any{describe(g.check)}, args...), text, g.run)...)
		}

		// "A check that passes shows no near miss."
		if outcome != check.Fail {
			if reported != nil || strings.Contains(text, "near miss") || strings.Contains(text, "no candidate") {
				fatal("%s, with near misses %v", outcome, reported)
			}
			return
		}

		// "Each failure about a span has one or more near misses or the line
		// 'no candidate'", if it is for want of a span.
		forest := g.run.Forest()
		sel := mustParse(t, g.check.Select)
		wanting := []query.Expr{} // the selections that have too few items
		switch g.check.Kind {
		case plan.CheckSome:
			if strings.Contains(text, "nothing matched") {
				wanting = append(wanting, sel)
			}
		case plan.CheckEvery, plan.CheckAlways:
			if strings.Contains(text, " revision ") { // a trace fails
				wanting = append(wanting, sel)
			}
		case plan.CheckCount:
			if n := 0; g.check.Count.Op != "at_most" {
				for _, tr := range query.TracesOf(forest) {
					n += itemsOf(sel, forest, tr)
				}
				if n < g.check.Count.N {
					wanting = append(wanting, sel)
				}
			}
		}
		for _, n := range notes {
			if a, ok := strings.CutPrefix(n, "check never exercised: "); ok {
				wanting = append(wanting, mustParse(t, strings.TrimSuffix(a, " matched nothing")))
			}
		}
		aboutSpans := slices.ContainsFunc(wanting, func(q query.Expr) bool { return len(spanSelectors(q)) > 0 })
		if aboutSpans != (reported != nil) {
			fatal("about a missing span %t, near misses %v", aboutSpans, reported)
		}
		if !aboutSpans {
			return
		}
		misses := *reported
		if len(misses) == 0 != strings.Contains(text, "  no candidate") || strings.Count(text, "  near miss ") != len(misses) {
			fatal("%d near misses, and the text differs", len(misses))
		}
		// "No more than three near misses for each check."
		if len(misses) > 3 {
			fatal("%d near misses", len(misses))
		}

		selects := func(q query.Expr, m aNearMiss) bool {
			return slices.ContainsFunc(spanSelectors(q), func(s query.Select) bool { return selection.Format(s) == m.Selector })
		}
		for _, m := range misses {
			// "A record that the selection matches is never a near miss."
			if !slices.ContainsFunc(wanting, func(q query.Expr) bool {
				return selects(q, m) && !proptest.Reference(q, forest, m.TraceID).Spans[m.SpanID]
			}) {
				fatal("%+v: no selection has this selector and lacks the span", m)
			}
			// "Each near miss matches all identity fields of its Select node
			// and fails each field that the output shows for it", and matches
			// the others.
			var failed, shown []string
			identities := 0
			for _, c := range selection.Conditions(mustParse(t, m.Selector).(query.Select).Pred) {
				ok := holds(forest, m.TraceID, m.SpanID, c)
				if isIdentity(c.Field) {
					identities++
					if !ok {
						fatal("%+v does not have the %s of its selector", m, c.Field)
					}
				} else if !ok {
					failed = append(failed, c.Field.String()+" "+c.String())
				}
			}
			for _, d := range m.Fields {
				shown = append(shown, d.Field+" "+d.Want)
			}
			if identities == 0 || len(failed) == 0 || !slices.Equal(failed, shown) {
				fatal("%+v: %d identity fields; fails %q, shows %q", m, identities, failed, shown)
			}
		}

		// Nothing is missed: for a statement about the whole run, "no
		// candidate" means that there is none.
		if len(misses) == 0 && g.check.Kind != plan.CheckEvery && g.check.Kind != plan.CheckAlways {
			for _, q := range wanting {
				for _, s := range spanSelectors(q) {
					if id, ok := aCandidate(s, q, forest); ok {
						fatal("no candidate, but %s almost matches %s", id, selection.Format(s))
					}
				}
			}
		}
	})
}

// aCandidate looks for a near miss of s, a selector of q, the slow way.
func aCandidate(s query.Select, q query.Expr, f *projection.Forest) (string, bool) {
	identified := false
	cs := selection.Conditions(s.Pred)
	for _, c := range cs {
		_, not := c.Pred.(query.PNot)
		_, exists := c.Pred.(query.Exists)
		identified = identified || isIdentity(c.Field) && !not && !exists
	}
	if !identified {
		return "", false
	}
	for sp := range f.Spans() {
		if sp.Synthetic || sp.Declared || proptest.Reference(q, f, sp.TraceID).Spans[sp.ID] {
			continue
		}
		same, differs := true, false
		for _, c := range cs {
			ok := holds(f, sp.TraceID, sp.ID, c)
			if isIdentity(c.Field) {
				same = same && ok
			} else {
				differs = differs || !ok
			}
		}
		if same && differs {
			return sp.TraceID + "/" + sp.ID, true
		}
	}
	return "", false
}

// itemsOf counts what q selects in a trace: its logs if one log decides q,
// and else its spans and the logs that are on none of them.
func itemsOf(q query.Expr, f *projection.Forest, t *query.Trace) int {
	r := proptest.Reference(q, f, t.ID)
	if k, ok := query.RecordLocal(q); ok && k == query.KindLog {
		return len(r.Logs)
	}
	n := len(r.Spans)
	for _, l := range t.Logs() {
		if r.Logs[l.ID] && !r.Spans[l.SpanID] {
			n++
		}
	}
	return n
}

// The report of a failure is the same whatever order the events came in.
func TestPropNearMissesHaveAStableOrder(t *testing.T) {
	type inTwoOrders struct {
		aCheckOfAWholeRun
		sameRun proptest.Run
	}
	given := func(t *rapid.T) inTwoOrders {
		g := anyCheckLikelyToMissAndARun(t)
		return inTwoOrders{g, g.run.InAnotherOrder(t)}
	}
	proptest.Check(t, given, func(t *rapid.T, g inTwoOrders) {
		only := func(text string) string {
			if i := max(strings.Index(text, "  near miss"), strings.Index(text, "  no candidate")); i >= 0 {
				return text[i:]
			}
			return ""
		}
		_, _, misses, one := failureOf(t, g.check, g.run)
		_, _, others, other := failureOf(t, g.check, g.sameRun)
		if only(one) != only(other) || !reflect.DeepEqual(misses, others) {
			t.Fatalf("%s\none order:\n%s\nanother:\n%s\nevents:\n%s", describe(g.check), one, other, g.run)
		}
	})
}

// The generator makes failures with near misses, and without.
func TestPropNearMissesAreNotVacuous(t *testing.T) {
	const cases = 400
	n := map[string]int{}
	for i := range cases {
		g := rapid.Custom(anyCheckLikelyToMissAndARun).Example(i)
		v, err := check.New(g.check, check.Text)
		if err != nil {
			t.Fatal(err)
		}
		f := g.run.Forest()
		for _, ev := range g.run.Events {
			v.Observe(ev, f)
		}
		f.Finalize()
		text := strings.Join(v.Finish(f), "\n")
		for _, k := range []string{"near miss", "no candidate"} {
			if strings.Contains(text, k) {
				n[k]++
				n[g.check.Kind+": "+k]++
			}
		}
	}
	for _, k := range []string{"near miss", "no candidate", "some: near miss", "every: near miss", "always: near miss", "count: near miss"} {
		if n[k] < cases/80 {
			t.Errorf("%s: %d of %d cases", k, n[k], cases)
		}
	}
	t.Logf("of %d cases: %v", cases, n)
}
