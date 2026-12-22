package query_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

func attr(k string, v domain.Value) domain.Attr { return domain.Attr{Key: k, Value: v} }

// tree is an asymmetric trace:
//
//	front (frontend, server)
//	├── checkout (checkout)          log "retrying" (otlp, severity 13)
//	│   └── db (postgres, client)    status error, db.statement "DROP TABLE x"
//	│       └── cache (redis)
//	└── health (frontend)            log "ok"
func tree() *query.Trace {
	f := projection.New()
	for _, ev := range []domain.Event{
		domain.SpanUpserted{TraceID: "t", SpanID: "front", Name: "GET /", Component: "frontend", Kind: domain.SpanKindServer,
			Resource:   domain.Resource{Attributes: []domain.Attr{attr("service.name", domain.StringValue("frontend"))}},
			Attributes: []domain.Attr{attr("http.status_code", domain.Int64Value(500))}},
		domain.SpanUpserted{TraceID: "t", SpanID: "checkout", Name: "checkout", Component: "checkout",
			Resource: domain.Resource{Attributes: []domain.Attr{attr("service.name", domain.StringValue("checkout"))}}},
		domain.SpanUpserted{TraceID: "t", SpanID: "db", Name: "query", Component: "postgres", Kind: domain.SpanKindClient,
			Status:     domain.SpanStatusError,
			Attributes: []domain.Attr{attr("db.statement", domain.StringValue("DROP TABLE x")), attr("rows", domain.Float64Value(2.5))}},
		domain.SpanUpserted{TraceID: "t", SpanID: "cache", Name: "get", Component: "redis"},
		domain.SpanUpserted{TraceID: "t", SpanID: "health", Name: "health", Component: "frontend"},
		domain.SpanUpserted{TraceID: "t", SpanID: "orphans", Synthetic: true},
		domain.SpanParentLinked{TraceID: "t", SpanID: "checkout", ParentSpanID: "front"},
		domain.SpanParentLinked{TraceID: "t", SpanID: "db", ParentSpanID: "checkout"},
		domain.SpanParentLinked{TraceID: "t", SpanID: "cache", ParentSpanID: "db"},
		domain.SpanParentLinked{TraceID: "t", SpanID: "health", ParentSpanID: "front"},
		domain.LogReceived{ID: "retry", TraceID: "t", SpanID: "checkout", Body: "retrying", Source: domain.SourceOTLP, SeverityNumber: 13},
		domain.LogReceived{ID: "ok", TraceID: "t", SpanID: "health", Body: "ok", Source: domain.SourceStdout},
		domain.SpanUpserted{TraceID: "other", SpanID: "x", Name: "checkout"},
	} {
		f.Apply(ev)
	}
	return query.TraceOf(f, "t")
}

func spans(r query.Result) string {
	return strings.Join(slices.Sorted(maps.Keys(r.Spans)), " ")
}

func TestEval(t *testing.T) {
	tr := tree()
	for _, c := range []struct{ query, want string }{
		{`span()`, "cache checkout db front health"},
		{`span(name = "checkout")`, "checkout"},
		{`span(component = "frontend")`, "front health"},
		{`span(service = "checkout")`, "checkout"},
		{`span(kind = "server")`, "front"},
		{`span(status = "error")`, "db"},
		{`span(attrs = {"db.statement": match("DROP.*")})`, "db"},
		{`span(attrs = {"db.statement": match("DROP")})`, ""}, // anchored
		{`span(attrs = {"db.statement": contains("TABLE")})`, "db"},
		{`span(attrs = {"http.status_code": 500})`, "front"},
		{`span(attrs = {"http.status_code": "500"})`, ""}, // no conversion
		{`span(attrs = {"http.status_code": ge(400)})`, "front"},
		{`span(attrs = {"rows": gt(2)})`, "db"},
		{`span(attrs = {"rows": exists() & ~eq(1)})`, "db"},
		{`span(attrs = {"missing": exists() & ~eq(1)})`, ""},
		{`span(attrs = {"missing": ~eq(1)})`, "cache checkout db front health"},
		{`span(attrs = {"missing": ~exists()})`, "cache checkout db front health"},
		{`span(attrs = {"rows": exists()})`, "db"},
		{`span().child_of(span(name = "query"))`, "cache"},
		{`span(trace_id = "t") & span(name = "get")`, "cache"},
		{`log(body = "retrying")`, "checkout"},
		{`log(source = "stdout")`, "health"},
		{`log(severity = ge(13))`, "checkout"},
		{`span().child_of(span(component = "frontend"))`, "checkout health"},
		{`span(component = "frontend") >> span()`, "cache checkout db health"},
		{`span(name = "get").child_of(span(name = "checkout"))`, ""},
		{`span(name = "checkout") >> span(name = "get")`, "cache"},
		{`log(body = "retrying") >> span(status = "error")`, "db"},
		{`both(span(status = "error"), log(body = "ok"))`, "db health"},
		{`both(span(status = "error"), log(body = "nope"))`, ""},
		{`span(name = "get") | span(name = "health")`, "cache health"},
		{`span() << span(name = "query")`, "checkout front"},
		{`span(component = "frontend") << span(status = "error")`, "front"},
		{`span() << log(body = "retrying")`, "front"},
		{`log() << span(status = "error")`, "checkout"},
		{`within(span(name = "query"))`, "cache db"},
		{`within(log(body = "retrying"))`, "cache checkout db"},
		{`path(span(name = "query"))`, "cache checkout db front"},
		{`between(span(name = "checkout"), span(name = "query"))`, "checkout db"},
		{`between(span(name = "checkout"), span(name = "health"))`, ""},
		{`between(span(name = "query"), span(name = "query"))`, "db"},
		{`~span(component = "frontend")`, "cache checkout db"},
		{`span(component = "frontend") & span(kind = "server")`, "front"},
	} {
		if got := spans(query.Eval(build(t, c.query), tr)); got != c.want {
			t.Fatalf("%s: got %q, want %q", c.query, got, c.want)
		}
	}
}

// build is the tree of builder calls, as a script makes it.
func build(t *testing.T, calls string) query.Expr {
	t.Helper()
	v, err := starlark.EvalOptions(&syntax.FileOptions{}, &starlark.Thread{}, "query", calls, selection.NewEnv().Builtins())
	if err != nil {
		t.Fatalf("%s: %v", calls, err)
	}
	return v.(selection.Selection).Expr
}

func TestEvalLogsEvidence(t *testing.T) {
	tr := tree()
	e := build(t, `span(component = "frontend") >> log(body = "retrying")`)
	r := query.Eval(e, tr)
	if !r.Logs["retry"] || r.Logs["ok"] || spans(r) != "checkout" {
		t.Fatalf("result %+v", r)
	}
}

func TestPath(t *testing.T) {
	tr := tree()
	e := build(t, `span(name = "checkout")`)
	keep := query.Eval(query.Path{X: e}, tr).Spans
	if got := strings.Join(slices.Sorted(maps.Keys(keep)), " "); got != "cache checkout db front" {
		t.Fatalf("path %q", got)
	}
}

func TestRecordLocal(t *testing.T) {
	cases := map[string]bool{
		`span(attrs = {"a": 1})`:                           true,
		`span(attrs = {"a": 1}) & ~span(attrs = {"b": 2})`: true,
		`log() | log(attrs = {"x": 1})`:                    true,
		`span() | log()`:                                   false,
		`both(span(), span())`:                             false,
		`span().child_of(span())`:                          false,
		`span() >> log()`:                                  false,
		`count(log(), at_least = 1)`:                       false,
	}
	for q, want := range cases {
		if _, got := query.RecordLocal(build(t, q)); got != want {
			t.Fatalf("%s: RecordLocal = %v", q, got)
		}
	}
}

func TestGlobRegexp(t *testing.T) {
	cases := []struct {
		glob, name string
		want       bool
	}{
		{"orders*", "orders/v2", true},
		{"orders/*", "orders/v2", true},
		{"o?ders", "orders", true},
		{"db", "db", true},
		{"db", "dbx", false},
		{"a.b", "axb", false},
		{"[a-c]x", "bx", true},
		{"[^a-c]x", "bx", false},
		{`\*`, "*", true},
		{"*", "", true},
	}
	for _, c := range cases {
		re, err := query.GlobRegexp(c.glob)
		if err != nil {
			t.Fatal(err)
		}
		e := build(t, "span(name = match("+strconv.Quote(re)+"))")
		sp := &projection.Span{Name: c.name}
		if got := query.Matches(e, sp); got != c.want {
			t.Fatalf("glob %q (regexp %q) on %q = %v", c.glob, re, c.name, got)
		}
	}
	if _, err := query.GlobRegexp("["); err == nil {
		t.Fatal("bad glob accepted")
	}
}
