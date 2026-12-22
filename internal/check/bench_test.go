package check_test

import (
	"fmt"
	"testing"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/view"
)

// benchForest is a finished run of traces of 40 spans: a span named root with
// the others, named op, in a tree below it. Each span has the number of its
// trace as the attribute k. Where failed says so, the trace has no span in
// error; the others have one.
func benchForest(traces int, failed func(trace int) bool) *projection.Forest {
	f := projection.New()
	for i := range traces {
		tr := fmt.Sprintf("trace-%04d", i)
		for j := range 40 {
			id := fmt.Sprintf("s%02d", j)
			name, status := "op", domain.SpanStatusOK
			switch {
			case j == 0:
				name = "root"
			case j == 39 && !failed(i):
				status = domain.SpanStatusError
			}
			f.Apply(domain.SpanUpserted{
				TraceID: tr, SpanID: id, Name: name, Component: "api", Status: status,
				Attributes: []domain.Attr{{Key: "k", Value: domain.Int64Value(int64(i))}},
			})
			if j > 0 {
				f.Apply(domain.SpanParentLinked{TraceID: tr, SpanID: id, ParentSpanID: fmt.Sprintf("s%02d", j/2)})
			}
			f.Apply(domain.SpanClosed{TraceID: tr, SpanID: id})
		}
	}
	f.Finalize()
	return f
}

func all(int) bool { return true }

const opInError = `span(name = "op", status = "error")`

// checkCases are checks over a run in which no span is in error. A check that
// passes shows what judging costs. One that fails for want of a span also
// has to say why, and that must not cost much more.
var checkCases = []struct {
	name string
	spec plan.Check
	want check.Outcome
}{
	{"never/pass", plan.Check{Kind: plan.CheckNever, Select: opInError}, check.Pass},
	{"some/fail", plan.Check{Kind: plan.CheckSome, Select: opInError}, check.Fail},
	{"every/fail", plan.Check{Kind: plan.CheckEvery, Anchor: `span(name = "root")`, Select: opInError}, check.Fail},
	{"always/fail", plan.Check{Kind: plan.CheckAlways, Anchor: `span(name = "op")`, Select: opInError}, check.Fail},
	// has is evaluated once for each root, with the root's value of k.
	{"every-var/pass", plan.Check{
		Kind:   plan.CheckEvery,
		Anchor: `span(name = "root", attrs = {"k": var("x")})`,
		Select: `span(name = "op", attrs = {"k": var("x")})`,
	}, check.Pass},
}

// BenchmarkCheck makes a check, has it judge a finished run and report.
func BenchmarkCheck(b *testing.B) {
	sizes := []int{50, 200, 800}
	if testing.Short() {
		sizes = sizes[:2] // still a step of 4x, to show the cost growing faster
	}
	for _, c := range checkCases {
		for _, traces := range sizes {
			b.Run(fmt.Sprintf("%s/traces=%d", c.name, traces), func(b *testing.B) {
				f := benchForest(traces, all)
				c.spec.Name = "c"
				for b.Loop() {
					v, err := check.New(c.spec, check.Text)
					if err != nil {
						b.Fatal(err)
					}
					v.Observe(domain.DrainComplete{}, f)
					v.Finish(f)
					if v.Outcome() != c.want {
						b.Fatal(v.Outcome())
					}
				}
			})
		}
	}
}

// BenchmarkInterim is the report of a check while the run goes on, as a
// pane of checks makes it each time a trace settles. Each root must have a
// span in error below it. With failed=one, one trace of the run has none,
// and the report should cost little more than that trace; with failed=all
// no trace has one.
func BenchmarkInterim(b *testing.B) {
	sizes := []int{50, 200, 800}
	if testing.Short() {
		sizes = sizes[:2] // still a step of 4x, to show the cost growing faster
	}
	spec := plan.Check{Kind: plan.CheckEvery, Name: "c", Anchor: `span(name = "root")`, Select: opInError}
	for _, c := range []struct {
		name   string
		failed func(int) bool
	}{
		{"one", func(trace int) bool { return trace == 0 }},
		{"all", all},
	} {
		for _, traces := range sizes {
			b.Run(fmt.Sprintf("failed=%s/traces=%d", c.name, traces), func(b *testing.B) {
				f := benchForest(traces, c.failed)
				v, err := check.New(spec, check.Text)
				if err != nil {
					b.Fatal(err)
				}
				v.Render(f, view.Viewport{})
				for b.Loop() {
					v.Interim(f)
				}
				if v.Outcome() != check.Fail {
					b.Fatal(v.Outcome())
				}
			})
		}
	}
}
