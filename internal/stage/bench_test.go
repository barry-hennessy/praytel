package stage_test

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/stage"
)

// manyTraces is traces of 50 spans, each span below a span that came before
// it and with one of three names, op0 to op2.
func manyTraces(traces int) *projection.Forest {
	rng := rand.New(rand.NewSource(1))
	f := projection.New()
	for t := range traces {
		tr := fmt.Sprintf("trace-%04d", t)
		for s := range 50 {
			id := fmt.Sprintf("s%02d", s)
			f.Apply(domain.SpanUpserted{TraceID: tr, SpanID: id, Name: fmt.Sprintf("op%d", rng.Intn(3))})
			if s > 0 {
				f.Apply(domain.SpanParentLinked{TraceID: tr, SpanID: id, ParentSpanID: fmt.Sprintf("s%02d", rng.Intn(s))})
			}
			f.Apply(domain.SpanClosed{TraceID: tr, SpanID: id})
		}
	}
	return f
}

// deepTrace is one trace: a chain of depth spans named trunk, and 2000 spans
// named leaf below the last of them. Each leaf has the whole chain above it,
// so a lens that walks up from every span it shows walks the chain 2000
// times.
func deepTrace(depth int) *projection.Forest {
	f := projection.New()
	for i := range depth {
		id := fmt.Sprintf("t%d", i)
		f.Apply(domain.SpanUpserted{TraceID: "T", SpanID: id, Name: "trunk"})
		if i > 0 {
			f.Apply(domain.SpanParentLinked{TraceID: "T", SpanID: id, ParentSpanID: fmt.Sprintf("t%d", i-1)})
		}
	}
	for i := range 2000 {
		id := fmt.Sprintf("l%d", i)
		f.Apply(domain.SpanUpserted{TraceID: "T", SpanID: id, Name: "leaf"})
		f.Apply(domain.SpanParentLinked{TraceID: "T", SpanID: id, ParentSpanID: fmt.Sprintf("t%d", depth-1)})
	}
	return f
}

// whereLenses are the where stages of BenchmarkWhereLens, by the selection
// that each has for the name it is given.
var whereLenses = []struct {
	name string
	sel  func(spanName string) string
}{
	// The spans of that name only, each below its nearest shown ancestor.
	{"where", func(n string) string { return fmt.Sprintf(`span(name = %q)`, n) }},
	// Each match in its place in the tree: what where itself showed before
	// it showed the selection only.
	{"path", func(n string) string { return fmt.Sprintf(`path(span(name = %q))`, n) }},
}

// BenchmarkWhereLens is what a where stage does when the forest has changed
// and a view reads it: evaluate the selection over every trace and say
// which spans are on show. It does not draw them. The cost should grow with
// the number of spans, and not with how deep they are.
func BenchmarkWhereLens(b *testing.B) {
	run := func(b *testing.B, f *projection.Forest, trace, span, sel string) {
		st, err := stage.Build(plan.Stage{Kind: plan.StageWhere, Query: sel})
		if err != nil {
			b.Fatal(err)
		}
		r := stage.LensAll([]stage.Stage{st}, f)
		shown := 0
		for b.Loop() {
			// The same log again: the forest changes and does not grow.
			f.Apply(domain.LogReceived{ID: "same", TraceID: trace, SpanID: span, Body: "again"})
			for range r.Spans() {
				shown++
			}
		}
		if shown == 0 {
			b.Fatal("the lens shows nothing")
		}
	}
	traces, depths := []int{25, 100, 400}, []int{50, 200, 800}
	if testing.Short() {
		// Still a step of 4x, to show the cost growing faster.
		traces, depths = traces[:2], depths[:2]
	}
	for _, l := range whereLenses {
		for _, n := range traces {
			b.Run(fmt.Sprintf("lens=%s/traces=%d", l.name, n), func(b *testing.B) {
				run(b, manyTraces(n), "trace-0000", "s00", l.sel("op0"))
			})
		}
		for _, d := range depths {
			b.Run(fmt.Sprintf("lens=%s/depth=%d", l.name, d), func(b *testing.B) {
				run(b, deepTrace(d), "T", "t0", l.sel("leaf"))
			})
		}
	}
}
