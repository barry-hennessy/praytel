package query_test

import (
	"strings"
	"testing"
	"time"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
)

func at(s int) time.Time { return time.Unix(1000, 0).Add(time.Duration(s) * time.Millisecond) }

// tests is a property-test run: three tests of a doubling function, one of
// which returns the wrong answer; plus a request that queries three times.
func tests() map[string]*query.Trace {
	f := projection.New()
	test := func(trace string, in, out int64) {
		f.Apply(domain.SpanUpserted{TraceID: trace, SpanID: "test", Name: "test.TestDouble",
			StartTime: at(0), EndTime: at(50),
			Attributes: []domain.Attr{attr("test.name", domain.StringValue("TestDouble")), attr("input", domain.Int64Value(in))}})
		f.Apply(domain.SpanUpserted{TraceID: trace, SpanID: "double", Name: "double",
			StartTime: at(10), EndTime: at(20),
			Attributes: []domain.Attr{attr("output", domain.Int64Value(out))}})
		f.Apply(domain.SpanParentLinked{TraceID: trace, SpanID: "double", ParentSpanID: "test"})
	}
	test("ok1", 2, 4)
	test("ok2", 5, 10)
	test("bad", 3, 7)
	for _, ev := range []domain.Event{
		domain.SpanUpserted{TraceID: "req", SpanID: "r", Name: "request", StartTime: at(0), EndTime: at(900)},
		domain.SpanUpserted{TraceID: "req", SpanID: "auth", Name: "auth", StartTime: at(10), EndTime: at(20)},
		domain.SpanUpserted{TraceID: "req", SpanID: "q1", Name: "query", StartTime: at(30), EndTime: at(40)},
		domain.SpanUpserted{TraceID: "req", SpanID: "q2", Name: "query", StartTime: at(50), EndTime: at(400)},
		domain.SpanUpserted{TraceID: "req", SpanID: "q3", Name: "query", StartTime: at(5), EndTime: at(8)},
		domain.SpanParentLinked{TraceID: "req", SpanID: "auth", ParentSpanID: "r"},
		domain.SpanParentLinked{TraceID: "req", SpanID: "q1", ParentSpanID: "r"},
		domain.SpanParentLinked{TraceID: "req", SpanID: "q2", ParentSpanID: "r"},
		domain.SpanParentLinked{TraceID: "req", SpanID: "q3", ParentSpanID: "r"},
	} {
		f.Apply(ev)
	}
	return query.TracesOf(f)
}

func TestEvalExpressions(t *testing.T) {
	traces := tests()
	cases := []struct {
		trace, query, want string
	}{
		// A variable binds in the test and is used below it.
		{"ok1", `span(attrs = {"input": var("x")}) >> span(attrs = {"output": var("x") * 2})`, "double"},
		{"ok2", `span(attrs = {"input": var("x")}) >> span(attrs = {"output": var("x") * 2})`, "double"},
		{"bad", `span(attrs = {"input": var("x")}) >> span(attrs = {"output": var("x") * 2})`, ""},
		{"bad", `span(attrs = {"output": exists() & ~eq(var("x") * 2)}).child_of(span(attrs = {"input": var("x")}))`, "double"},
		{"bad", `span(attrs = {"output": var("x") * 2 + 1}).child_of(span(attrs = {"input": var("x")}))`, "double"},
		// Durations. No builder reads the trace's duration or a span's
		// parent ID: a structural selection says the same.
		{"req", `span(duration = longer_than("100ms"))`, "q2 r"},
		{"req", `span(name = "query", duration = shorter_than("11ms"))`, "q1 q3"},
		{"req", `span(duration = ge("900ms")) >> span(name = "auth")`, "auth"},
		// Counts within a trace.
		{"req", `count(span(name = "query"), at_least = 3)`, "q1 q2 q3"},
		{"req", `count(span(name = "query"), at_least = 4)`, ""},
		{"req", `span(name = "request") >> count(span(name = "query"), exactly = 3)`, "q1 q2 q3"},
		// Order among siblings.
		{"req", `span(name = "query").after(span(name = "auth"))`, "q1 q2"},
		{"req", `span(name = "auth").after(span(name = "query"))`, "auth"},
		{"req", `span(name = "query").before(span(name = "auth"))`, "q3"},
		{"req", `span(name = "auth").before(span(name = "query"))`, "auth"},
		{"req", `span(name = "auth").before(span(name = "auth"))`, ""},
		// The upper or earlier side binds, whichever side is selected from.
		{"ok1", `span(attrs = {"input": var("x")}) << span(attrs = {"output": var("x") * 2})`, "test"},
		{"bad", `span(attrs = {"input": var("x")}) << span(attrs = {"output": var("x") * 2})`, ""},
	}
	for _, c := range cases {
		if got := spans(query.Eval(build(t, c.query), traces[c.trace])); got != c.want {
			t.Fatalf("%s on %s: got %q, want %q", c.query, c.trace, got, c.want)
		}
	}
}

func TestCheckVars(t *testing.T) {
	bound := []string{
		`span(attrs = {"input": var("x")}) >> span(attrs = {"output": var("x") * 2})`,
		`span(attrs = {"output": var("x")}).child_of(span(attrs = {"input": var("x")}))`,
		`span(attrs = {"output": var("x")}).after(span(attrs = {"input": var("x")}))`,
		`span(attrs = {"input": var("x")}) << span(attrs = {"output": var("x")})`,
		`span(attrs = {"input": var("x")}).before(span(attrs = {"output": var("x")}))`,
		`span(attrs = {"a": var("x")}) >> within(span(attrs = {"b": var("x")}))`,
		`span(attrs = {"a": var("x"), "b": var("y")}) >> span(attrs = {"c": var("x") + var("y")})`,
		`span(attrs = {"a": var("x")}) >> (span(attrs = {"b": var("y")}) >> span(attrs = {"c": var("x") + var("y")}))`,
		`span(attrs = {"a": eq(var("x")) | eq(var("x"))}) >> span(attrs = {"c": var("x")})`,
		`count(span(attrs = {"a": var("x")}) >> span(attrs = {"b": var("x")}), at_least = 1)`,
	}
	for _, src := range bound {
		if err := query.CheckVars(build(t, src)); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
	}
	unbound := map[string]string{
		// Alone, a variable would match any value.
		`span(attrs = {"output": var("x")})`: "x",
		// A misspelt variable.
		`span(attrs = {"input": var("x")}) >> span(attrs = {"output": var("y")})`: "y",
		// A left side of more than one selection binds nothing.
		`(span(attrs = {"input": var("x")}) & span(name = "t")) >> span(attrs = {"output": var("x")})`: "x",
		// Only one side of | binds.
		`span(attrs = {"a": eq(var("x")) | eq(1)}) >> span(attrs = {"c": var("x")})`: "x",
		// A log selection binds nothing.
		`log(attrs = {"a": var("x")}) >> span(attrs = {"c": var("x")})`: "x",
		// The lower or later side binds nothing.
		`span(attrs = {"a": var("x")}) << (span(attrs = {"b": var("y")}) & span())`: "y",
		`span(attrs = {"a": var("x") + 1}).before(span(attrs = {"b": var("x")}))`:   "x",
		// A shorthand is more than one selection.
		`within(span(attrs = {"a": var("x")})) >> span(attrs = {"c": var("x")})`: "x",
		// Bound, but nothing uses it.
		`span(attrs = {"a": var("x"), "b": var("z")}) >> span(attrs = {"c": var("x")})`: "z",
	}
	for src, v := range unbound {
		if err := query.CheckVars(build(t, src)); err == nil || !strings.Contains(err.Error(), `nothing binds var("`+v+`")`) {
			t.Fatalf("%s: error %v, want nothing binds %s", src, err, v)
		}
	}

	anchor := build(t, `span(attrs = {"input": var("x")})`)
	if err := query.CheckVarsBelow(anchor, build(t, `span(attrs = {"output": var("x") * 2})`)); err != nil {
		t.Fatal(err)
	}
	if err := query.CheckVarsBelow(anchor, build(t, `span(attrs = {"output": var("y")})`)); err == nil {
		t.Fatal("a variable the anchor does not bind passed")
	}
}

func TestBindSpan(t *testing.T) {
	tr := tests()["ok2"]
	e := build(t, `span(attrs = {"test.name": "TestDouble", "input": var("x")})`)
	env, ok := query.BindSpan(e, tr.Span("test"), tr, nil)
	if !ok {
		t.Fatal("no match")
	}
	if v, _ := env["x"].AsInt64(); v != 5 {
		t.Fatalf("x = %v", env["x"])
	}
	if _, ok := query.BindSpan(e, tr.Span("double"), tr, nil); ok {
		t.Fatal("the child matched the anchor")
	}
	if got := query.Vars(e); len(got) != 1 || got[0] != "x" {
		t.Fatalf("Vars = %v", got)
	}
}

// The fields that a table shows, on a span with a value for each and on one
// without.
func TestFieldValue(t *testing.T) {
	tr := tests()["req"]
	field := func(scope, name string) query.Field { return query.Field{Scope: scope, Intrinsic: true, Name: name} }
	for _, c := range []struct {
		span  string
		field query.Field
		want  string
		ok    bool
	}{
		{"auth", field("span", "id"), "auth", true},
		{"auth", field("span", "parent_id"), "r", true},
		{"r", field("span", "parent_id"), "", false},
		{"auth", field("span", "duration"), "10ms", true},
		{"auth", field("trace", "duration"), "900ms", true},
		{"auth", field("trace", "id"), "req", true},
		{"auth", field("span", "nope"), "", false},
		{"auth", query.Field{Scope: "span", Name: "missing"}, "", false},
		{"auth", query.Field{Scope: "resource", Name: "missing"}, "", false},
	} {
		if got, ok := query.FieldValue(tr.Span(c.span), tr, c.field); got != c.want || ok != c.ok {
			t.Errorf("%s of %s is %q, %v; want %q, %v", c.field, c.span, got, ok, c.want, c.ok)
		}
	}

	f := projection.New()
	f.Apply(domain.SpanUpserted{TraceID: "open", SpanID: "s", Name: "running", StartTime: at(0)})
	open := query.TraceOf(f, "open")
	for _, scope := range []string{"span", "trace"} {
		if got, ok := query.FieldValue(open.Span("s"), open, field(scope, "duration")); ok {
			t.Errorf("a running span has a %s duration, %q", scope, got)
		}
	}
}

// A variable that an outer relation binds is there for every operator
// inside it.
func TestAVariableReachesNestedOperators(t *testing.T) {
	f := projection.New()
	for i, id := range []string{"root", "mid", "leaf", "late"} {
		f.Apply(domain.SpanUpserted{TraceID: "t", SpanID: id, Name: id, StartTime: at(i), EndTime: at(9),
			Attributes: []domain.Attr{attr("n", domain.Int64Value(int64(i+1)))}}) // root 1, mid 2, leaf 3, late 4
	}
	for child, parent := range map[string]string{"mid": "root", "leaf": "mid", "late": "mid"} {
		f.Apply(domain.SpanParentLinked{TraceID: "t", SpanID: child, ParentSpanID: parent})
	}
	tr := query.TraceOf(f, "t")
	for inner, want := range map[string]string{ // what x + k selects below the root, whose x is 1
		`span() << span(attrs = {"n": var("x") + 2})`:                                             "mid",
		`span().before(span(attrs = {"n": var("x") + 3}))`:                                        "leaf",
		`span().after(span(attrs = {"n": var("x") + 2}))`:                                         "late",
		`within(span(attrs = {"n": var("x") + 1}))`:                                               "late leaf mid",
		`between(span(attrs = {"n": var("x") + 1}), span(attrs = {"n": var("x") + 2}))`:           "leaf mid",
		`count(span(attrs = {"n": var("x") + 1}) >> span(), at_least = 2)`:                        "late leaf",
		`~span(attrs = {"n": var("x") + 1}) & span().child_of(span(attrs = {"n": var("x") + 1}))`: "late leaf",
	} {
		e := build(t, `span(attrs = {"n": var("x")}, name = "root") >> (`+inner+`)`)
		if got := spans(query.Eval(e, tr)); got != want {
			t.Errorf("%s: got %q, want %q", inner, got, want)
		}
	}
}
