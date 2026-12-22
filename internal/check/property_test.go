package check_test

import (
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
)

// A property over inputs not known before the run: each test's output is
// twice its input. One test is wrong.
func TestPropertyWithAVariable(t *testing.T) {
	f := projection.New()
	run := func(trace string, in, out int64) {
		for _, ev := range []domain.Event{
			domain.SpanUpserted{TraceID: trace, SpanID: "t", Name: "test.TestDouble",
				Attributes: []domain.Attr{{Key: "test.name", Value: domain.StringValue("TestDouble")}, {Key: "input", Value: domain.Int64Value(in)}}},
			domain.SpanUpserted{TraceID: trace, SpanID: "d", Name: "double",
				Attributes: []domain.Attr{{Key: "output", Value: domain.Int64Value(out)}}},
			domain.SpanParentLinked{TraceID: trace, SpanID: "d", ParentSpanID: "t"},
			domain.SpanClosed{TraceID: trace, SpanID: "d"},
			domain.SpanClosed{TraceID: trace, SpanID: "t"},
		} {
			f.Apply(ev)
		}
	}
	run("a", 2, 4)
	run("b", 7, 14)
	property := plan.Check{Kind: plan.CheckEvery, Name: "doubles",
		Anchor: `span(attrs = {"input": var("x"), "test.name": "TestDouble"})`,
		Select: `span(attrs = {"output": var("x") * 2})`}

	v, lines := judge(t, property, f)
	if v.Outcome() != check.Pass {
		t.Fatalf("all correct: %s\n%s", v.Outcome(), strings.Join(lines, "\n"))
	}

	run("c", 3, 7)
	v, lines = judge(t, property, f)
	report := strings.Join(lines, "\n")
	if v.Outcome() != check.Fail || !strings.Contains(report, "trace c") || strings.Contains(report, "trace a") {
		t.Fatalf("one wrong: %s\n%s", v.Outcome(), report)
	}
}

// The N+1 check of design/PIPELINE.md: no request makes more than N
// database calls.
func TestNPlusOne(t *testing.T) {
	f := projection.New()
	f.Apply(domain.SpanUpserted{TraceID: "t", SpanID: "r", Name: "GET /orders", Kind: domain.SpanKindServer})
	for _, id := range []string{"q1", "q2", "q3", "q4"} {
		f.Apply(domain.SpanUpserted{TraceID: "t", SpanID: id, Name: "select",
			Attributes: []domain.Attr{{Key: "db.system", Value: domain.StringValue("postgresql")}}})
		f.Apply(domain.SpanParentLinked{TraceID: "t", SpanID: id, ParentSpanID: "r"})
	}
	c := plan.Check{Kind: plan.CheckEvery, Name: "n+1",
		Anchor: `span(kind = "server")`, Select: `span(attrs = {"db.system": "postgresql"})`,
		Count: &plan.Count{Op: "at_most", N: 3}}
	v, lines := judge(t, c, f)
	if v.Outcome() != check.Fail || !strings.Contains(strings.Join(lines, "\n"), "GET /orders (r) has 4") {
		t.Fatalf("%s\n%s", v.Outcome(), strings.Join(lines, "\n"))
	}
}

// An anchor inside has can use the variables of every's anchor.
func TestAnAnchorSeesTheVariables(t *testing.T) {
	c := plan.Check{Kind: plan.CheckEvery, Anchor: `span(name = "Orders.Create", attrs = {"order.id": var("o")})`,
		Select: `span(name = "Orders.Place", attrs = {"items": ge(1), "of": ~eq(var("o"))}) >> span(name = "Gateway.Charge")`}
	_, lines := judge(t, c, orders())
	if report := strings.Join(lines, "\n"); strings.Contains(report, "never exercised") {
		t.Fatalf("report:\n%s", report)
	}
	c = plan.Check{Kind: plan.CheckEvery, Anchor: `span(attrs = {"items": var("n")})`,
		Select: `span(name = "Orders.Place", attrs = {"items": var("n") * 2}) >> span()`}
	_, lines = judge(t, c, orders())
	report := strings.Join(lines, "\n")
	for _, want := range []string{"never exercised", `attrs["items"]: want var("n") * 2 = 2, got 1`} {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}
	c.Select = `span(attrs = {"items": var("n") * 1}) >> span(name = "Gateway.Charge")`
	_, lines = judge(t, c, orders())
	if report := strings.Join(lines, "\n"); strings.Contains(report, "never exercised") {
		t.Fatalf("report:\n%s", report)
	}
}
