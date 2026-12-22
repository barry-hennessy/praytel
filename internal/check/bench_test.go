package check_test

import (
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
)

// BenchmarkPassingCheck is a check that passes, which must not pay for near
// misses.
func BenchmarkPassingCheck(b *testing.B) {
	f := projection.New()
	for i := range 200 {
		tr := string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		for j := range 40 {
			id := string(rune('A' + j))
			f.Apply(domain.SpanUpserted{TraceID: tr, SpanID: id, Name: "op", Component: "api", Status: domain.SpanStatusOK})
			if j > 0 {
				f.Apply(domain.SpanParentLinked{TraceID: tr, SpanID: id, ParentSpanID: string(rune('A' + j/2))})
			}
			f.Apply(domain.SpanClosed{TraceID: tr, SpanID: id})
		}
	}
	f.Finalize()
	for b.Loop() {
		v, err := check.New(plan.Check{Kind: plan.CheckNever, Name: "c", Select: `span(name = "op", status = "error")`}, check.Text)
		if err != nil {
			b.Fatal(err)
		}
		v.Observe(domain.DrainComplete{}, f)
		v.Finish(f)
		if v.Outcome() != check.Pass {
			b.Fatal(v.Outcome())
		}
	}
}
