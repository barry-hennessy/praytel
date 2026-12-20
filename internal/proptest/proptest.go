// Package proptest generates telemetry and queries for property tests. It
// draws both from one small vocabulary, so that a random query selects
// something in a random run more often than not, and it makes the awkward
// shapes on purpose: logs that sit on no real span, spans that name a parent
// that never arrives, parent cycles, spans that never end.
//
// The generators take a *rapid.T (pgregory.net/rapid), which shrinks a
// failing case to a small one and stores it under testdata/rapid to run
// again. Only tests import this package.
package proptest

import (
	"fmt"
	"strings"
	"time"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
)

// The vocabulary. Queries compare with these values, and with a few that
// no record has.
var (
	traceIDs   = []string{"t1", "t2", "t3"}
	spanIDs    = []string{"s1", "s2", "s3", "s4", "s5"}
	names      = []string{"GET", "query", "auth"}
	components = []string{"api", "db"}
	strs       = []string{"a", "b"}
	bodies     = []string{"ok", "boom", "slow"}
	sevTexts   = []string{"", "INFO", "ERROR"}
	sources    = []domain.Source{domain.SourceStdout, domain.SourceStderr, domain.SourceOTLP}
	statuses   = []domain.SpanStatus{domain.SpanStatusUnset, domain.SpanStatusOK, domain.SpanStatusError}
	kinds      = []domain.SpanKind{domain.SpanKindUnspecified, domain.SpanKindInternal, domain.SpanKindServer, domain.SpanKindClient}
)

// StandInTrace and StandInSpan name the span that holds the lines the
// program printed outside any span, as the correlator makes it.
const (
	StandInTrace = "run"
	StandInSpan  = "proc"
	// MissingSpan is a span that logs name and that never arrives.
	MissingSpan = "lost"
	// UnknownParent is a parent that never arrives.
	UnknownParent = "gone"
)

// T0 is the time every generated forest is pinned to.
var T0 = time.Unix(1_700_000_000, 0)

// Shape says which runs to make.
type Shape struct {
	// Awkward allows what makes a trace incomplete: a parent that never
	// arrives, a parent cycle, a span that never ends, a log that names a
	// span that never arrives. Without it every trace is a closed tree.
	Awkward bool
	// NoCycles leaves parent cycles out of an awkward run.
	NoCycles bool
}

func pick[V any](t *rapid.T, label string, vs []V) V {
	return rapid.SampledFrom(vs).Draw(t, label)
}

func chance(t *rapid.T, label string, percent int) bool {
	return rapid.IntRange(0, 99).Draw(t, label) < percent
}

// attrs draws attributes with the keys k (a string), n (an int or a float)
// and flag (a bool). A key can be absent, and n and k can swap types.
func attrs(t *rapid.T) []domain.Attr {
	var out []domain.Attr
	if chance(t, "has k", 60) {
		v := domain.StringValue(pick(t, "k", strs))
		if chance(t, "k is a number", 10) {
			v = domain.Int64Value(1)
		}
		out = append(out, domain.Attr{Key: "k", Value: v})
	}
	if chance(t, "has n", 60) {
		switch rapid.IntRange(0, 3).Draw(t, "n type") {
		case 0:
			out = append(out, domain.Attr{Key: "n", Value: domain.Float64Value(pick(t, "n", []float64{1.5, 2}))})
		case 1:
			out = append(out, domain.Attr{Key: "n", Value: domain.StringValue("2")})
		default:
			out = append(out, domain.Attr{Key: "n", Value: domain.Int64Value(int64(rapid.IntRange(0, 3).Draw(t, "n")))})
		}
	}
	if chance(t, "has flag", 30) {
		out = append(out, domain.Attr{Key: "flag", Value: domain.BoolValue(rapid.Bool().Draw(t, "flag"))})
	}
	return out
}

// Traces draws a run as one list of events for each trace, in an order the
// producer could send them, and a last list for the lines printed outside
// any span. Every log sits on a span, as the correlator leaves it: a real
// one, the stand-in span, or (when awkward) a placeholder for a span that
// never arrives. Log IDs and bodies are unique over the run.
func Traces(t *rapid.T, sh Shape) [][]domain.Event {
	var out [][]domain.Event
	logN := 0
	logOn := func(trace, span string, declared bool) domain.Event {
		logN++
		id := fmt.Sprintf("l%d", logN)
		ev := domain.LogReceived{
			ID:             id,
			Body:           pick(t, "body", bodies) + " <" + id + ">",
			Source:         pick(t, "source", sources),
			SeverityNumber: pick(t, "severity", []int32{0, 9, 17}),
			SeverityText:   pick(t, "severity text", sevTexts),
			Attributes:     attrs(t),
			TraceID:        trace, SpanID: span,
		}
		if declared {
			ev.TraceID, ev.SpanID = "", ""
			ev.DeclaredTraceID, ev.DeclaredSpanID = trace, span
		}
		return ev
	}

	nTraces := rapid.IntRange(1, len(traceIDs)).Draw(t, "traces")
	for _, trace := range traceIDs[:nTraces] {
		var evs, late []domain.Event
		nSpans := rapid.IntRange(1, len(spanIDs)).Draw(t, "spans")
		for i, id := range spanIDs[:nSpans] {
			evs = append(evs, domain.SpanUpserted{
				TraceID: trace, SpanID: id,
				Name:       pick(t, "name", names),
				Component:  pick(t, "component", components),
				Status:     pick(t, "status", statuses),
				Kind:       pick(t, "kind", kinds),
				Attributes: attrs(t),
				Resource:   domain.Resource{Attributes: []domain.Attr{{Key: "svc", Value: domain.StringValue(pick(t, "svc", strs))}}},
			})
			parent := ""
			switch {
			case sh.Awkward && chance(t, "unknown parent", 8):
				parent = UnknownParent
			case sh.Awkward && !sh.NoCycles && i+1 < len(spanIDs) && chance(t, "cycle", 8):
				// A span that comes later, which can close a cycle, or that
				// never comes. Never itself: the correlator drops that link.
				parent = pick(t, "later parent", spanIDs[i+1:])
			case i > 0 && chance(t, "child", 75):
				parent = spanIDs[rapid.IntRange(0, i-1).Draw(t, "parent")]
			}
			if parent != "" {
				link := domain.SpanParentLinked{TraceID: trace, SpanID: id, ParentSpanID: parent}
				if chance(t, "late link", 25) {
					late = append(late, link)
				} else {
					evs = append(evs, link)
				}
			}
			for range rapid.IntRange(0, 2).Draw(t, "logs") {
				evs = append(evs, logOn(trace, id, false))
			}
			if !sh.Awkward || !chance(t, "never ends", 8) {
				evs = append(evs, domain.SpanClosed{TraceID: trace, SpanID: id})
			}
		}
		if sh.Awkward && chance(t, "missing span", 20) {
			evs = append(evs, logOn(trace, MissingSpan, true))
		}
		out = append(out, append(evs, late...))
	}

	var loose []domain.Event
	if n := rapid.IntRange(0, 2).Draw(t, "loose logs"); n > 0 {
		loose = append(loose, domain.SpanUpserted{TraceID: StandInTrace, SpanID: StandInSpan, Name: "process", Synthetic: true})
		for range n {
			loose = append(loose, logOn(StandInTrace, StandInSpan, false))
		}
	}
	return append(out, loose)
}

// Interleave draws one order of the events of all the lists that keeps the
// order within each list.
func Interleave(t *rapid.T, lists [][]domain.Event) []domain.Event {
	var out []domain.Event
	at := make([]int, len(lists))
	for {
		var open []int
		for i, l := range lists {
			if at[i] < len(l) {
				open = append(open, i)
			}
		}
		if len(open) == 0 {
			return out
		}
		i := pick(t, "next from", open)
		out = append(out, lists[i][at[i]])
		at[i]++
	}
}

// Events draws a whole run: Traces, interleaved, then the drain.
func Events(t *rapid.T, sh Shape) []domain.Event {
	return append(Interleave(t, Traces(t, sh)), domain.DrainComplete{})
}

// Forest applies the events to a new forest with its clock pinned at T0.
func Forest(evs []domain.Event) *projection.Forest {
	f := projection.New()
	f.SetNow(T0)
	for _, ev := range evs {
		f.Apply(ev)
	}
	return f
}

// Describe prints the events one to a line, for a failure message.
func Describe(evs []domain.Event) string {
	var b strings.Builder
	for _, ev := range evs {
		switch ev := ev.(type) {
		case domain.SpanUpserted:
			fmt.Fprintf(&b, "span   %s/%s name=%s component=%s status=%d kind=%d synthetic=%t attrs=%s resource=%s\n",
				ev.TraceID, ev.SpanID, ev.Name, ev.Component, ev.Status, ev.Kind, ev.Synthetic,
				describeAttrs(ev.Attributes), describeAttrs(ev.Resource.Attributes))
		case domain.SpanParentLinked:
			fmt.Fprintf(&b, "parent %s/%s <- %s\n", ev.TraceID, ev.SpanID, ev.ParentSpanID)
		case domain.SpanClosed:
			fmt.Fprintf(&b, "closed %s/%s\n", ev.TraceID, ev.SpanID)
		case domain.LogReceived:
			on := ev.TraceID + "/" + ev.SpanID
			if ev.SpanID == "" {
				on = "declared " + ev.DeclaredTraceID + "/" + ev.DeclaredSpanID
			}
			fmt.Fprintf(&b, "log    %s on %s body=%q source=%s severity=%d %q attrs=%s\n",
				ev.ID, on, ev.Body, ev.Source, ev.SeverityNumber, ev.SeverityText, describeAttrs(ev.Attributes))
		default:
			fmt.Fprintf(&b, "%T%+v\n", ev, ev)
		}
	}
	return b.String()
}

func describeAttrs(as []domain.Attr) string {
	parts := make([]string, len(as))
	for i, a := range as {
		parts[i] = fmt.Sprintf("%s=%s(%s)", a.Key, a.Value.Kind(), a.Value.String())
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// Queries says which queries to make.
type Queries struct {
	// Local makes only queries that one record of Kind decides: selections
	// of that kind under &, || and !.
	Local bool
	Kind  query.Kind
	// NoNot leaves ! between selections out.
	NoNot bool
}

// Query draws a query as a tree, already checked: its text is
// query.Format, which parses back to the same tree.
func Query(t *rapid.T, q Queries) query.Expr {
	e := expr(t, q, 3)
	if err := query.Check(e); err != nil {
		t.Fatalf("the generator made a query that does not check: %s: %v", query.Format(e), err)
	}
	return e
}

func expr(t *rapid.T, q Queries, depth int) query.Expr {
	kind := q.Kind
	if !q.Local {
		kind = pick(t, "kind", []query.Kind{query.KindSpan, query.KindSpan, query.KindLog})
	}
	if depth == 0 || chance(t, "selection", 40) {
		return Selection(t, kind)
	}
	ops := []string{"&", "||"}
	if !q.NoNot {
		ops = append(ops, "!")
	}
	if !q.Local {
		ops = append(ops, "&&", ">", ">>", ">", ">>")
	}
	l, r := func() query.Expr { return expr(t, q, depth-1) }, func() query.Expr { return expr(t, q, depth-1) }
	switch pick(t, "operator", ops) {
	case "&":
		return query.Inter{L: l(), R: r()}
	case "||":
		return query.Either{L: l(), R: r()}
	case "!":
		return query.Not{X: l()}
	case "&&":
		return query.Both{L: l(), R: r()}
	case ">":
		return query.Child{Parent: l(), Kid: r()}
	}
	return query.Desc{Anc: l(), Kid: r()}
}

// Selection draws span{…} or log{…}.
func Selection(t *rapid.T, k query.Kind) query.Select {
	if chance(t, "everything", 15) {
		return query.Select{Kind: k}
	}
	return query.Select{Kind: k, Pred: Pred(t, k, 2)}
}

// Pred draws a condition on one record of kind k.
func Pred(t *rapid.T, k query.Kind, depth int) query.Pred {
	if depth == 0 || chance(t, "comparison", 55) {
		if chance(t, "exists", 10) {
			return query.Exists{Field: query.Field{Scope: k.String(), Name: pick(t, "exists key", []string{"k", "n", "flag", "none"})}}
		}
		return cmp(t, k)
	}
	switch rapid.IntRange(0, 2).Draw(t, "connective") {
	case 0:
		return query.PNot{P: Pred(t, k, depth-1)}
	case 1:
		return query.PAnd{L: Pred(t, k, depth-1), R: Pred(t, k, depth-1)}
	}
	return query.POr{L: Pred(t, k, depth-1), R: Pred(t, k, depth-1)}
}

var (
	eqOps     = []query.Op{query.Eq, query.Eq, query.Ne}
	stringOps = []query.Op{query.Eq, query.Eq, query.Ne, query.Re, query.Re, query.NRe, query.Contains, query.Contains, query.Lt, query.Ge}
	numberOps = []query.Op{query.Eq, query.Ne, query.Gt, query.Ge, query.Lt, query.Le}
)

func str(s string) query.Value   { return query.Value{Kind: query.String, S: s} }
func ident(s string) query.Value { return query.Value{Kind: query.Ident, S: s} }

// text draws a comparison of a string field: =, != and the orders take a
// value, =~ and !~ a pattern over the values, *= a part of one.
func text(t *rapid.T, f query.Field, values []string) *query.Cmp {
	op := pick(t, "string op", stringOps)
	v := pick(t, "string", values)
	switch op {
	case query.Re, query.NRe:
		v = pick(t, "pattern", []string{v, v + ".*", ".*", values[0] + "|" + v, "[a-z]+"})
	case query.Contains:
		v = v[:1+rapid.IntRange(0, len(v)-1).Draw(t, "part")]
	}
	return &query.Cmp{Field: f, Op: op, Value: str(v)}
}

func number(t *rapid.T) query.Value {
	if chance(t, "float", 35) {
		return query.Value{Kind: query.Float, F: pick(t, "float", []float64{0.5, 1.5, 2})}
	}
	return query.Value{Kind: query.Int, I: int64(rapid.IntRange(0, 3).Draw(t, "int"))}
}

func cmp(t *rapid.T, k query.Kind) *query.Cmp {
	scope := k.String()
	in := func(name string) query.Field { return query.Field{Scope: scope, Intrinsic: true, Name: name} }
	at := func(name string) query.Field { return query.Field{Scope: scope, Name: name} }
	traceID := query.Field{Scope: "trace", Intrinsic: true, Name: "id"}

	fields := []string{"k", "n", "flag", "mixed", "trace"}
	if k == query.KindSpan {
		fields = append(fields, "name", "name", "component", "status", "status", "kind", "id", "parent", "resource")
	} else {
		fields = append(fields, "body", "body", "source", "source", "severity", "severity text")
	}
	switch pick(t, "field", fields) {
	case "k":
		return text(t, at("k"), strs)
	case "n":
		return &query.Cmp{Field: at("n"), Op: pick(t, "number op", numberOps), Value: number(t)}
	case "flag":
		return &query.Cmp{Field: at("flag"), Op: pick(t, "bool op", eqOps), Value: query.Value{Kind: query.Bool, B: rapid.Bool().Draw(t, "bool")}}
	case "mixed":
		// A literal of a type the attribute usually is not.
		if rapid.Bool().Draw(t, "number against k") {
			return &query.Cmp{Field: at("k"), Op: pick(t, "number op", numberOps), Value: number(t)}
		}
		return text(t, at("n"), []string{"2", "1"})
	case "trace":
		return &query.Cmp{Field: traceID, Op: pick(t, "id op", eqOps), Value: str(pick(t, "trace id", append([]string{StandInTrace}, traceIDs...)))}
	case "name":
		return text(t, in("name"), names)
	case "component":
		return text(t, in("component"), components)
	case "status":
		return &query.Cmp{Field: in("status"), Op: pick(t, "enum op", eqOps), Value: ident(pick(t, "status", []string{"unset", "ok", "error"}))}
	case "kind":
		return &query.Cmp{Field: in("kind"), Op: pick(t, "enum op", eqOps), Value: ident(pick(t, "kind", []string{"unspecified", "internal", "server", "client", "producer"}))}
	case "id":
		return &query.Cmp{Field: in("id"), Op: pick(t, "id op", eqOps), Value: str(pick(t, "span id", spanIDs))}
	case "parent":
		return &query.Cmp{Field: in("parent_id"), Op: pick(t, "id op", eqOps), Value: str(pick(t, "parent id", append([]string{UnknownParent}, spanIDs...)))}
	case "resource":
		return text(t, query.Field{Scope: "resource", Name: "svc"}, strs)
	case "body":
		c := text(t, in("body"), bodies)
		if c.Op == query.Eq || c.Op == query.Ne {
			// A body ends in its log's ID, so only a part of it can match.
			c.Op = query.Contains
		}
		return c
	case "source":
		return &query.Cmp{Field: in("source"), Op: pick(t, "enum op", eqOps), Value: ident(pick(t, "source", []string{"stdout", "stderr", "otlp"}))}
	case "severity":
		v := query.Value{Kind: query.Int, I: pick(t, "severity", []int64{9, 10, 17})}
		if chance(t, "float severity", 20) {
			v = query.Value{Kind: query.Float, F: 9.5}
		}
		return &query.Cmp{Field: in("severity"), Op: pick(t, "number op", numberOps), Value: v}
	}
	return text(t, in("severity_text"), sevTexts[1:])
}

// SameQuery reports whether two queries are the same tree.
func SameQuery(a, b query.Expr) bool {
	switch a := a.(type) {
	case query.Select:
		b, ok := b.(query.Select)
		return ok && a.Kind == b.Kind && samePred(a.Pred, b.Pred)
	case query.Both:
		b, ok := b.(query.Both)
		return ok && SameQuery(a.L, b.L) && SameQuery(a.R, b.R)
	case query.Either:
		b, ok := b.(query.Either)
		return ok && SameQuery(a.L, b.L) && SameQuery(a.R, b.R)
	case query.Inter:
		b, ok := b.(query.Inter)
		return ok && SameQuery(a.L, b.L) && SameQuery(a.R, b.R)
	case query.Not:
		b, ok := b.(query.Not)
		return ok && SameQuery(a.X, b.X)
	case query.Child:
		b, ok := b.(query.Child)
		return ok && SameQuery(a.Parent, b.Parent) && SameQuery(a.Kid, b.Kid)
	case query.Desc:
		b, ok := b.(query.Desc)
		return ok && SameQuery(a.Anc, b.Anc) && SameQuery(a.Kid, b.Kid)
	}
	return false
}

func samePred(a, b query.Pred) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case *query.Cmp:
		b, ok := b.(*query.Cmp)
		return ok && a.Field == b.Field && a.Op == b.Op && a.Value == b.Value
	case query.Exists:
		b, ok := b.(query.Exists)
		return ok && a == b
	case query.PNot:
		b, ok := b.(query.PNot)
		return ok && samePred(a.P, b.P)
	case query.PAnd:
		b, ok := b.(query.PAnd)
		return ok && samePred(a.L, b.L) && samePred(a.R, b.R)
	case query.POr:
		b, ok := b.(query.POr)
		return ok && samePred(a.L, b.L) && samePred(a.R, b.R)
	}
	return false
}

// NegatesLogs reports whether e has ! over a selection of logs.
func NegatesLogs(e query.Expr) bool {
	switch e := e.(type) {
	case query.Not:
		if k, ok := query.RecordLocal(e.X); ok && k == query.KindLog {
			return true
		}
		return NegatesLogs(e.X)
	case query.Both:
		return NegatesLogs(e.L) || NegatesLogs(e.R)
	case query.Either:
		return NegatesLogs(e.L) || NegatesLogs(e.R)
	case query.Inter:
		return NegatesLogs(e.L) || NegatesLogs(e.R)
	case query.Child:
		return NegatesLogs(e.Parent) || NegatesLogs(e.Kid)
	case query.Desc:
		return NegatesLogs(e.Anc) || NegatesLogs(e.Kid)
	}
	return false
}

// IntersectsLogs reports whether e has & between two selections of logs.
// Such a query keeps the logs in both, but also every span that has a log
// of each, so it can select spans and no logs.
func IntersectsLogs(e query.Expr) bool {
	switch e := e.(type) {
	case query.Inter:
		if k, ok := query.RecordLocal(e); ok && k == query.KindLog {
			return true
		}
		return IntersectsLogs(e.L) || IntersectsLogs(e.R)
	case query.Not:
		return IntersectsLogs(e.X)
	case query.Both:
		return IntersectsLogs(e.L) || IntersectsLogs(e.R)
	case query.Either:
		return IntersectsLogs(e.L) || IntersectsLogs(e.R)
	case query.Child:
		return IntersectsLogs(e.Parent) || IntersectsLogs(e.Kid)
	case query.Desc:
		return IntersectsLogs(e.Anc) || IntersectsLogs(e.Kid)
	}
	return false
}
