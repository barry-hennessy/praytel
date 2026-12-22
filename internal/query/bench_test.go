package query_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
)

// benchTrace is the trace that the benchmarks evaluate.
const benchTrace = "t"

// Shapes of the trace. In a wide trace each span has 8 children, so the tree
// is a few levels deep. A deep trace is chains of 100 spans below one root:
// what a relation between a span and all above or below it has to walk.
const (
	wide = "wide"
	deep = "deep"
)

// benchForest is one trace of that shape. Each span has one of 4 names and a
// key k of 16 values, and every 50th span is named anchor: a selection that
// few spans meet.
func benchForest(shape string, spans int) *projection.Forest {
	f := projection.New()
	at := time.Unix(10, 0)
	for i := range spans {
		id := fmt.Sprintf("s%05d", i)
		name := fmt.Sprintf("op%d", i%4)
		if i%50 == 0 {
			name = "anchor"
		}
		f.Apply(domain.SpanUpserted{
			TraceID: benchTrace, SpanID: id, Name: name,
			StartTime:  at.Add(time.Duration(i) * time.Millisecond),
			Attributes: []domain.Attr{{Key: "k", Value: domain.Int64Value(int64(i % 16))}},
		})
		parent := (i - 1) / 8
		if shape == deep {
			parent = i - 1
			if i%100 == 1 {
				parent = 0
			}
		}
		if i > 0 {
			f.Apply(domain.SpanParentLinked{TraceID: benchTrace, SpanID: id, ParentSpanID: fmt.Sprintf("s%05d", parent)})
		}
		f.Apply(domain.SpanClosed{TraceID: benchTrace, SpanID: id})
	}
	return f
}

func named(name string) query.Expr {
	return query.Select{Kind: query.KindSpan, Pred: &query.Cmp{
		Field: query.Field{Scope: "span", Intrinsic: true, Name: "name"},
		Op:    query.Eq, Value: query.Value{Kind: query.String, S: name},
	}}
}

// withK is the spans of that name whose key k is the variable x: as the
// upper side of a relation it gives x a value, and as the lower side it
// asks for that value.
func withK(name string) query.Expr {
	sel := named(name).(query.Select)
	sel.Pred = query.PAnd{L: sel.Pred, R: &query.Cmp{
		Field: query.Field{Scope: "span", Name: "k"},
		Op:    query.Eq, Value: query.Value{Kind: query.Arith, E: &query.Expression{Var: "x"}},
	}}
	return sel
}

// evalCases are the queries of BenchmarkEval, each with the shapes that
// show its cost. A nil query measures the index of the trace alone, which
// every case pays: a where stage makes it again each time the forest
// changes.
var evalCases = []struct {
	name   string
	e      query.Expr
	shapes []string
}{
	{"index", nil, []string{wide, deep}},
	{"select", named("op1"), []string{wide}},
	{"child", query.Child{Parent: named("op0"), Kid: named("op1")}, []string{wide}},
	{"desc", query.Desc{Anc: named("anchor"), Kid: named("op1")}, []string{wide, deep}},
	{"after", query.After{Prev: named("op0"), Next: named("op1")}, []string{wide}},
	// The lower side is evaluated once for each span of the upper side.
	{"desc-var", query.Desc{Anc: withK("anchor"), Kid: withK("op2")}, []string{wide}},
	{"above", query.Above{X: named("op1"), Below: named("anchor")}, []string{wide, deep}},
	{"before", query.Before{X: named("op0"), Later: named("op1")}, []string{wide}},
	{"within", query.Within{X: named("anchor")}, []string{wide, deep}},
	{"path", query.Path{X: named("anchor")}, []string{wide, deep}},
	{"between", query.Between{From: named("anchor"), To: named("op1")}, []string{deep}},
	// The lower side, and the walk up from it, once for each span of the
	// upper side.
	{"above-var", query.Above{X: withK("anchor"), Below: withK("op2")}, []string{wide}},
}

// BenchmarkEval indexes one trace and evaluates a query over it. The cost of
// a query should grow with the trace and no faster, except where a variable
// has the lower side evaluated again for each span.
func BenchmarkEval(b *testing.B) {
	sizes := []int{1_000, 4_000, 16_000}
	if testing.Short() {
		sizes = sizes[:2] // still a step of 4x, to show the cost growing faster
	}
	for _, c := range evalCases {
		if c.e != nil {
			if err := query.Check(c.e); err != nil {
				b.Fatal(c.name, err)
			}
		}
		for _, shape := range c.shapes {
			for _, spans := range sizes {
				b.Run(fmt.Sprintf("op=%s/shape=%s/spans=%d", c.name, shape, spans), func(b *testing.B) {
					f := benchForest(shape, spans)
					if c.e != nil && query.Eval(c.e, query.TraceOf(f, benchTrace)).Empty() {
						b.Fatal("the query selects nothing")
					}
					for b.Loop() {
						t := query.TraceOf(f, benchTrace)
						if c.e != nil {
							query.Eval(c.e, t)
						}
					}
				})
			}
		}
	}
}
