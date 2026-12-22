package stage_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/render/tui"
	"github.com/barry-hennessy/praytel/internal/stage"
	"github.com/barry-hennessy/praytel/internal/view"
)

// shop is two traces: an order that fails in the database, and a health
// check.
var shop = []domain.Event{
	domain.SpanUpserted{TraceID: "order", SpanID: "front", Name: "POST /order", Component: "api"},
	domain.SpanUpserted{TraceID: "order", SpanID: "pay", Name: "pay", Component: "payments"},
	domain.SpanUpserted{TraceID: "order", SpanID: "db", Name: "insert", Component: "db", Status: domain.SpanStatusError},
	domain.SpanUpserted{TraceID: "order", SpanID: "audit", Name: "audit", Component: "api"},
	domain.SpanParentLinked{TraceID: "order", SpanID: "pay", ParentSpanID: "front"},
	domain.SpanParentLinked{TraceID: "order", SpanID: "db", ParentSpanID: "pay"},
	domain.SpanParentLinked{TraceID: "order", SpanID: "audit", ParentSpanID: "front"},
	domain.LogReceived{ID: "l1", TraceID: "order", SpanID: "db", Body: "constraint failed", Source: domain.SourceStderr},
	domain.LogReceived{ID: "l2", TraceID: "order", SpanID: "audit", Body: "audited", Source: domain.SourceStdout},
	domain.SpanUpserted{TraceID: "health", SpanID: "h", Name: "GET /health", Component: "api"},
	domain.LogReceived{ID: "l3", TraceID: "health", SpanID: "h", Body: "ok", Source: domain.SourceStdout},
	domain.DrainComplete{},
}

func where(t *testing.T, q string) stage.Stage {
	t.Helper()
	st, err := stage.Build(plan.Stage{Kind: plan.StageWhere, Query: q})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func lensed(t *testing.T, q string) projection.Reader {
	t.Helper()
	f := projection.New()
	for _, ev := range shop {
		f.Apply(ev)
	}
	return where(t, q).Lens(f)
}

func ids(r projection.Reader) (spans, logs string) {
	var s, l []string
	for sp := range r.Spans() {
		s = append(s, sp.ID)
	}
	for lg := range r.Logs() {
		l = append(l, lg.ID)
	}
	slices.Sort(s)
	slices.Sort(l)
	return strings.Join(s, " "), strings.Join(l, " ")
}

func TestWhereLensShowsTheSelection(t *testing.T) {
	cases := map[string][2]string{
		// The match only, and its logs.
		`span(name = "pay")`: {"pay", ""},
		`span(component = "api") >> span(status = "error")`: {"db", "l1"},
		// In its place: with its ancestors and descendants and their logs.
		`path(span(name = "pay"))`:     {"db front pay", "l1"},
		`within(span(name = "pay"))`:   {"db pay", "l1"},
		`span() << span(name = "pay")`: {"front", ""},
		// A query of single logs keeps only the logs it selects.
		`log(source = "stdout")`:       {"audit h", "l2 l3"},
		`path(log(source = "stdout"))`: {"audit front h", "l2 l3"},
		`path(log(source = "stderr"))`: {"db front pay", "l1"},
		`span(name = "nope")`:          {"", ""},
	}
	for q, want := range cases {
		r := lensed(t, q)
		spans, logs := ids(r)
		if spans != want[0] || logs != want[1] {
			t.Fatalf("%s: spans %q logs %q, want %q %q", q, spans, logs, want[0], want[1])
		}
		if r.Span("health", "h") != nil && !strings.Contains(want[0], "h") {
			t.Fatalf("%s: Span() shows a hidden span", q)
		}
		if got := slices.Collect(r.TraceIDs()); len(want[0]) > 0 && len(got) == 0 {
			t.Fatalf("%s: no traces", q)
		}
	}
}

// TestWhereLensKeepsLogsOffSpans checks that a selected log which sits on
// no real span stays on show, under the span that stands in for one: a
// line printed outside any span, and a log naming a span that never came.
func TestWhereLensKeepsLogsOffSpans(t *testing.T) {
	f := projection.New()
	for _, ev := range append(slices.Clone(shop),
		// The correlator puts lines printed outside any span on a span of
		// its own making.
		domain.SpanUpserted{TraceID: "run", SpanID: "proc", Name: "process", Synthetic: true},
		domain.LogReceived{ID: "loose", TraceID: "run", SpanID: "proc", Body: "panic: boom", Source: domain.SourceStderr},
		domain.LogReceived{ID: "quiet", TraceID: "run", SpanID: "proc", Body: "starting", Source: domain.SourceStdout},
		domain.LogReceived{ID: "named", Body: "lost span", Source: domain.SourceStderr,
			DeclaredTraceID: "gone", DeclaredSpanID: "s1"},
		// On the path of l1, and not selected with it.
		domain.LogReceived{ID: "beside", TraceID: "order", SpanID: "pay", Body: "paying", Source: domain.SourceStdout},
	) {
		f.Apply(ev)
	}
	shown := func(q string) []string {
		r := where(t, q).Lens(f)
		var out []string
		// As a view reads: each span on show, then the logs on it.
		for sp := range r.Spans() {
			for _, id := range sp.Logs {
				if r.Log(id) != nil {
					out = append(out, id)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	if got, want := shown(`log(source = "stderr")`), []string{"l1", "loose", "named"}; !slices.Equal(got, want) {
		t.Fatalf("log query: shown %v, want %v", got, want)
	}
	if got, want := shown(`path(log(source = "stderr"))`), []string{"l1", "loose", "named"}; !slices.Equal(got, want) {
		t.Fatalf("log query in its place: shown %v, want %v", got, want)
	}
	// A span query shows nothing that is not on its path.
	if got, want := shown(`path(span(name = "pay"))`), []string{"beside", "l1"}; !slices.Equal(got, want) {
		t.Fatalf("span query: shown %v, want %v", got, want)
	}
}

func TestWhereLensFollowsTheForest(t *testing.T) {
	f := projection.New()
	r := where(t, `span(status = "error")`).Lens(f)
	if r.Len() != 0 {
		t.Fatal("empty forest")
	}
	f.Apply(domain.SpanUpserted{TraceID: "t", SpanID: "s", Status: domain.SpanStatusError})
	if r.Len() != 1 {
		t.Fatal("the lens did not see the new span")
	}
}

func TestWhereOnEventsKeepsSelectedLogs(t *testing.T) {
	st := where(t, `log(source = "stdout")`)
	var kept []string
	types := map[string]bool{}
	emit := func(ev domain.Event) {
		switch e := ev.(type) {
		case domain.LogReceived:
			kept = append(kept, e.ID)
		case domain.LogAssigned:
			kept = append(kept, "assigned:"+e.ID)
		}
		types[strings.TrimPrefix(fmt.Sprintf("%T", ev), "domain.")] = true
	}
	for _, ev := range append(slices.Clone(shop), domain.LogAssigned{ID: "l1"}, domain.LogAssigned{ID: "l2"}) {
		st.OnEvent(ev, emit)
	}
	if got := strings.Join(kept, " "); got != "l2 l3 assigned:l2" {
		t.Fatalf("kept %q", got)
	}
	for _, want := range []string{"SpanUpserted", "SpanParentLinked", "DrainComplete"} {
		if !types[want] {
			t.Fatalf("%s did not pass: %v", want, slices.Collect(maps.Keys(types)))
		}
	}
}

// A span whose parent is hidden shows below its nearest ancestor on show,
// with a mark; the forest does not change.
func TestWhereLensReconnects(t *testing.T) {
	q := `span(name = "POST /order") | span(status = "error")`
	r := lensed(t, q)
	if db := r.Span("order", "db"); db.ParentID != "front" || !db.Elided {
		t.Fatalf("db is below %q, marked %t", db.ParentID, db.Elided)
	}
	if front := r.Span("order", "front"); front.ParentID != "" || front.Elided {
		t.Fatalf("front is below %q, marked %t", front.ParentID, front.Elided)
	}
	// With no ancestor on show the span is a root, and there is no parent
	// for a mark to be about.
	if db := lensed(t, `span(status = "error")`).Span("order", "db"); db.ParentID != "" || db.Elided {
		t.Fatalf("db is below %q, marked %t", db.ParentID, db.Elided)
	}

	const want = `# praytel-snapshot v1
## tree
◐ api.POST /order
┆ ──────────────────────────────────────────────────────────────────────────────
┆ ◐ … db.insert`
	v := tui.NewSnapshotView(tui.SnapshotOptions{Tree: true})
	if got := strings.Join(v.Render(r, view.Viewport{}), "\n"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// Below a span that never arrived nobody knows what is on show: the span
// keeps the parent it named, and a snapshot reports it.
func TestWhereLensKeepsAMissingParent(t *testing.T) {
	f := projection.New()
	for _, ev := range []domain.Event{
		domain.LogReceived{ID: "l", DeclaredTraceID: "t", DeclaredSpanID: "placeholder", Body: "named only by a log"},
		domain.SpanUpserted{TraceID: "t", SpanID: "a", Name: "a"},
		domain.SpanUpserted{TraceID: "t", SpanID: "b", Name: "b"},
		domain.SpanUpserted{TraceID: "t", SpanID: "c", Name: "c"},
		domain.SpanParentLinked{TraceID: "t", SpanID: "a", ParentSpanID: "placeholder"},
		domain.SpanParentLinked{TraceID: "t", SpanID: "b", ParentSpanID: "a"},
		domain.SpanParentLinked{TraceID: "t", SpanID: "c", ParentSpanID: "gone"},
	} {
		f.Apply(ev)
	}
	r := where(t, `span(name = "b") | span(name = "c")`).Lens(f)
	if b, c := r.Span("t", "b"), r.Span("t", "c"); b.ParentID != "a" || b.Elided || c.ParentID != "gone" || c.Elided {
		t.Fatalf("b %+v\nc %+v", b, c)
	}
	v := tui.NewSnapshotView(tui.SnapshotOptions{Tree: true})
	v.Render(r, view.Viewport{})
	if got := strings.Join(v.Problems(), "; "); !strings.Contains(got, "2 span(s) name a parent that never arrived") {
		t.Fatalf("problems %q", got)
	}
}

// Two branches that differ only in where a span is hidden have a fixed
// order.
func TestBranchesThatDifferInAMarkHaveAFixedOrder(t *testing.T) {
	branch := func(id string, hidden bool) []domain.Event {
		span := func(id, name, parent string) []domain.Event {
			return []domain.Event{
				domain.SpanUpserted{TraceID: "t", SpanID: id, Name: name},
				domain.SpanParentLinked{TraceID: "t", SpanID: id, ParentSpanID: parent},
				domain.SpanClosed{TraceID: "t", SpanID: id},
			}
		}
		evs := span("top"+id, "top", "root")
		parent := "top" + id
		if hidden {
			evs = append(evs, span("mid"+id, "mid", parent)...)
			parent = "mid" + id
		}
		return append(evs, span("leaf"+id, "leaf", parent)...)
	}
	draw := func(branches ...[]domain.Event) string {
		f := projection.New()
		f.Apply(domain.SpanUpserted{TraceID: "t", SpanID: "root", Name: "root"})
		for _, evs := range branches {
			for _, ev := range evs {
				f.Apply(ev)
			}
		}
		v := tui.NewSnapshotView(tui.SnapshotOptions{Tree: true})
		return strings.Join(v.Render(where(t, `~span(name = "mid")`).Lens(f), view.Viewport{}), "\n")
	}
	one := draw(branch("1", true), branch("2", false))
	for range 20 { // the lens gives its spans in no order
		if other := draw(branch("2", false), branch("1", true)); one != other {
			t.Fatalf("one order:\n%s\nanother:\n%s", one, other)
		}
	}
}
