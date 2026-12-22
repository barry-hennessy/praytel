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
	"github.com/barry-hennessy/praytel/internal/selection"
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
			// Starts are in order and mostly apart; now and then two
			// spans start together, or a span has no times.
			start := T0.Add(time.Duration(i) * 10 * time.Millisecond)
			if chance(t, "same start", 10) {
				start = T0
			}
			end := start.Add(pick(t, "took", []time.Duration{50 * time.Millisecond, 300 * time.Millisecond, 2 * time.Second}))
			if chance(t, "no times", 5) {
				start, end = time.Time{}, time.Time{}
			}
			evs = append(evs, domain.SpanUpserted{
				TraceID: trace, SpanID: id,
				StartTime: start, EndTime: end,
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
			times := "no times"
			if !ev.StartTime.IsZero() {
				times = fmt.Sprintf("start=+%s took=%s", ev.StartTime.Sub(T0), ev.EndTime.Sub(ev.StartTime))
			}
			fmt.Fprintf(&b, "span   %s/%s name=%s component=%s status=%d kind=%d synthetic=%t %s attrs=%s resource=%s\n",
				ev.TraceID, ev.SpanID, ev.Name, ev.Component, ev.Status, ev.Kind, ev.Synthetic, times,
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
	// Vars puts variables in: relations whose left side binds var("x") for the
	// right (see Bound), and now and then a variable where nothing binds
	// it, which query.CheckVars must reject.
	Vars bool
}

// Query draws a query as a tree, already checked, in the form the Starlark
// builders make: a selector has one condition for each of its fields, in a
// fixed order.
func Query(t *rapid.T, q Queries) query.Expr {
	e := expr(t, q, 3)
	if !q.Vars {
		if err := query.CheckVars(e); err != nil {
			t.Fatalf("the generator made a variable it was not asked for: %s: %v", selection.Format(e), err)
		}
	}
	if err := query.Check(e); err != nil {
		t.Fatalf("the generator made a query that does not check: %s: %v", selection.Format(e), err)
	}
	return e
}

func expr(t *rapid.T, q Queries, depth int) query.Expr {
	kind := q.Kind
	if !q.Local {
		kind = pick(t, "kind", []query.Kind{query.KindSpan, query.KindSpan, query.KindLog})
	}
	if depth == 0 || chance(t, "selection", 40) {
		sel := Selection(t, kind)
		if q.Vars && chance(t, "stray variable", 6) {
			sel.Pred = &query.Cmp{Field: query.Field{Scope: kind.String(), Name: "n"}, Op: query.Eq, Value: variable(pick(t, "stray", []string{"x", "y"}))}
		}
		return sel
	}
	if q.Vars && chance(t, "binds", 30) {
		return Bound(t).Expr
	}
	ops := []string{"&", "|"}
	if !q.NoNot {
		ops = append(ops, "~")
	}
	if !q.Local {
		ops = append(ops, "both", "child_of", ">>", "child_of", ">>", "after", "count")
	}
	l, r := func() query.Expr { return expr(t, q, depth-1) }, func() query.Expr { return expr(t, q, depth-1) }
	switch pick(t, "operator", ops) {
	case "&":
		return query.Inter{L: l(), R: r()}
	case "|":
		return query.Either{L: l(), R: r()}
	case "~":
		return query.Not{X: l()}
	case "both":
		return query.Both{L: l(), R: r()}
	case "child_of":
		return query.Child{Parent: l(), Kid: r()}
	case "after":
		return query.After{Prev: l(), Next: r()}
	case "count":
		return query.Count{X: l(), Op: pick(t, "count op", countOps), N: int64(rapid.IntRange(0, 3).Draw(t, "count"))}
	}
	return query.Desc{Anc: l(), Kid: r()}
}

func variable(name string) query.Value {
	return query.Value{Kind: query.Arith, E: &query.Expression{Var: name}}
}

// BoundQuery is Anchor Rel Kid, where the anchor binds $Var to its Field
// and the kid compares with arithmetic on it.
type BoundQuery struct {
	Expr   query.Expr
	Anchor query.Select
	Kid    query.Select
	// Rel is "child_of", ">>" or "after".
	Rel   string
	Var   string
	Field query.Field
}

// Relate is anchor rel kid.
func Relate(rel string, anchor, kid query.Expr) query.Expr {
	switch rel {
	case "child_of":
		return query.Child{Parent: anchor, Kid: kid}
	case "after":
		return query.After{Prev: anchor, Next: kid}
	}
	return query.Desc{Anc: anchor, Kid: kid}
}

// Bound draws a relation whose left side binds a variable that its right
// side uses: span(attrs = {"n": var("x")}) >> span(attrs = {"k": var("x") * 2}).
func Bound(t *rapid.T) BoundQuery {
	b := BoundQuery{
		Rel:   pick(t, "relation", []string{"child_of", ">>", "after"}),
		Var:   "x",
		Field: query.Field{Scope: "span", Name: pick(t, "bound key", []string{"n", "n", "k"})},
	}
	with := func(k query.Kind, c *query.Cmp) query.Pred {
		if chance(t, "alone", 50) {
			return c
		}
		return conditions(t, k, map[string]query.Pred{c.Field.Name: c})
	}
	b.Anchor = query.Select{Kind: query.KindSpan, Pred: with(query.KindSpan, &query.Cmp{Field: b.Field, Op: query.Eq, Value: variable(b.Var)})}

	x := &query.Expression{Var: b.Var}
	num := func(i int64) *query.Expression { return &query.Expression{Num: &query.Value{Kind: query.Int, I: i}} }
	half := &query.Expression{Num: &query.Value{Kind: query.Float, F: 0.5}}
	use := pick(t, "arithmetic", []*query.Expression{
		x, x, x,
		{Op: '+', L: x, R: num(1)},
		{Op: '-', L: x, R: num(1)},
		{Op: '*', L: x, R: num(2)},
		{Op: '*', L: num(2), R: x},
		{Op: '/', L: x, R: num(2)},
		{Op: '+', L: x, R: half},
		{Op: '-', L: x, R: &query.Expression{Num: &query.Value{Kind: query.Duration, I: int64(50 * time.Millisecond)}}},
		{Op: '-', L: &query.Expression{Op: '*', L: x, R: x}, R: num(1)},
	})
	kind := pick(t, "kid kind", []query.Kind{query.KindSpan, query.KindSpan, query.KindLog})
	b.Kid = query.Select{Kind: kind, Pred: with(kind, &query.Cmp{
		Field: query.Field{Scope: kind.String(), Name: pick(t, "used key", []string{"n", "n", "k"})},
		Op:    pick(t, "used op", []query.Op{query.Eq, query.Eq, query.Eq, query.Gt, query.Le}),
		Value: query.Value{Kind: query.Arith, E: use},
	})}
	b.Expr = Relate(b.Rel, b.Anchor, b.Kid)
	return b
}

// Selection draws span(…) or log(…).
func Selection(t *rapid.T, k query.Kind) query.Select {
	if chance(t, "everything", 15) {
		return query.Select{Kind: k}
	}
	return query.Select{Kind: k, Pred: Pred(t, k)}
}

// Pred draws the conditions of a selector, as the builders make them.
func Pred(t *rapid.T, k query.Kind) query.Pred { return conditions(t, k, nil) }

// The fields a selector can have, in the order the builders put them in the
// tree: the keywords, the attributes by key, then the resource by key.
var (
	spanFields = []string{"name", "component", "kind", "status", "duration", "trace", "flag", "k", "n", "none", "resource"}
	logFields  = []string{"body", "source", "severity", "severity text", "trace", "flag", "k", "n", "none"}
)

// conditions draws a few conditions, each on a field of its own, joined in
// the order of the fields. given has conditions that must be there.
func conditions(t *rapid.T, k query.Kind, given map[string]query.Pred) query.Pred {
	fields := spanFields
	if k == query.KindLog {
		fields = logFields
	}
	drawn := map[string]query.Pred{}
	for range pick(t, "conditions", []int{1, 1, 1, 2, 2, 3}) {
		f := pick(t, "field", fields)
		drawn[f] = matcher(t, k, f, 2)
	}
	for f, p := range given {
		drawn[f] = p
	}
	var out query.Pred
	for _, f := range fields {
		switch p := drawn[f]; {
		case p == nil:
		case out == nil:
			out = p
		default:
			out = query.PAnd{L: out, R: p}
		}
	}
	return out
}

// matcher draws a condition on one field: a comparison, exists(), or a few
// of them under ~, & and |.
func matcher(t *rapid.T, k query.Kind, field string, depth int) query.Pred {
	if depth == 0 || chance(t, "comparison", 60) {
		if field == "none" || chance(t, "exists", 10) {
			return query.Exists{Field: fieldOf(k, field)}
		}
		return cmp(t, k, field)
	}
	switch rapid.IntRange(0, 3).Draw(t, "connective") {
	case 0:
		return query.PAnd{L: matcher(t, k, field, depth-1), R: matcher(t, k, field, depth-1)}
	case 1:
		return query.POr{L: matcher(t, k, field, depth-1), R: matcher(t, k, field, depth-1)}
	}
	m := matcher(t, k, field, depth-1)
	if not, ok := m.(query.PNot); ok {
		return not.P // ~~m is m
	}
	return query.PNot{P: m}
}

var (
	countOps  = []query.Op{query.Eq, query.Ge, query.Le}
	stringOps = []query.Op{query.Eq, query.Eq, query.Eq, query.Re, query.Re, query.Contains, query.Contains, query.Lt, query.Ge}
	numberOps = []query.Op{query.Eq, query.Eq, query.Gt, query.Ge, query.Lt, query.Le}
)

func str(s string) query.Value   { return query.Value{Kind: query.String, S: s} }
func ident(s string) query.Value { return query.Value{Kind: query.Ident, S: s} }

// text draws a comparison of a string field: equal and the orders take a
// value, a match a pattern over the values, contains a part of one.
func text(t *rapid.T, f query.Field, values []string) *query.Cmp {
	op := pick(t, "string op", stringOps)
	v := pick(t, "string", values)
	switch op {
	case query.Re:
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

// fieldOf is a field of the vocabulary by its name in spanFields or
// logFields.
func fieldOf(k query.Kind, name string) query.Field {
	switch name {
	case "flag", "k", "n", "none":
		return query.Field{Scope: k.String(), Name: name}
	case "trace":
		return query.Field{Scope: "trace", Intrinsic: true, Name: "id"}
	case "resource":
		return query.Field{Scope: "resource", Name: "svc"}
	}
	return query.Field{Scope: k.String(), Intrinsic: true, Name: strings.ReplaceAll(name, " ", "_")}
}

// cmp draws a comparison on the field.
func cmp(t *rapid.T, k query.Kind, field string) *query.Cmp {
	f := fieldOf(k, field)
	switch field {
	case "k":
		if chance(t, "number against k", 15) {
			// A literal of a type the attribute usually is not.
			return &query.Cmp{Field: f, Op: pick(t, "number op", numberOps), Value: number(t)}
		}
		return text(t, f, strs)
	case "n":
		if chance(t, "text against n", 15) {
			return text(t, f, []string{"2", "1"})
		}
		return &query.Cmp{Field: f, Op: pick(t, "number op", numberOps), Value: number(t)}
	case "flag":
		return &query.Cmp{Field: f, Op: query.Eq, Value: query.Value{Kind: query.Bool, B: rapid.Bool().Draw(t, "bool")}}
	case "duration":
		took := pick(t, "duration", []time.Duration{50 * time.Millisecond, 300 * time.Millisecond, time.Second})
		return &query.Cmp{Field: f, Op: pick(t, "number op", numberOps), Value: query.Value{Kind: query.Duration, I: int64(took)}}
	case "trace":
		return &query.Cmp{Field: f, Op: query.Eq, Value: str(pick(t, "trace id", append([]string{StandInTrace}, traceIDs...)))}
	case "name":
		return text(t, f, names)
	case "component":
		return text(t, f, components)
	case "status":
		return &query.Cmp{Field: f, Op: query.Eq, Value: ident(pick(t, "status", []string{"unset", "ok", "error"}))}
	case "kind":
		return &query.Cmp{Field: f, Op: query.Eq, Value: ident(pick(t, "kind", []string{"unspecified", "internal", "server", "client", "producer"}))}
	case "resource":
		return text(t, f, strs)
	case "body":
		c := text(t, f, bodies)
		if c.Op == query.Eq {
			// A body ends in its log's ID, so only a part of it can match.
			c.Op = query.Contains
		}
		return c
	case "source":
		return &query.Cmp{Field: f, Op: query.Eq, Value: ident(pick(t, "source", []string{"stdout", "stderr", "otlp"}))}
	case "severity":
		v := query.Value{Kind: query.Int, I: pick(t, "severity", []int64{9, 10, 17})}
		if chance(t, "float severity", 20) {
			v = query.Value{Kind: query.Float, F: 9.5}
		}
		return &query.Cmp{Field: f, Op: pick(t, "number op", numberOps), Value: v}
	}
	return text(t, f, sevTexts[1:])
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
	case query.After:
		b, ok := b.(query.After)
		return ok && SameQuery(a.Prev, b.Prev) && SameQuery(a.Next, b.Next)
	case query.Count:
		b, ok := b.(query.Count)
		return ok && a.Op == b.Op && a.N == b.N && SameQuery(a.X, b.X)
	}
	return false
}

func sameValue(a, b query.Value) bool {
	if a.Kind != b.Kind || a.S != b.S || a.I != b.I || a.F != b.F || a.B != b.B {
		return false
	}
	return sameArith(a.E, b.E)
}

func sameArith(a, b *query.Expression) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Var != b.Var || a.Op != b.Op || (a.Num == nil) != (b.Num == nil) {
		return false
	}
	if a.Num != nil && !sameValue(*a.Num, *b.Num) {
		return false
	}
	return sameArith(a.L, b.L) && sameArith(a.R, b.R)
}

func samePred(a, b query.Pred) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case *query.Cmp:
		b, ok := b.(*query.Cmp)
		return ok && a.Field == b.Field && a.Op == b.Op && sameValue(a.Value, b.Value)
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
	case query.After:
		return NegatesLogs(e.Prev) || NegatesLogs(e.Next)
	case query.Count:
		return NegatesLogs(e.X)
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
	case query.After:
		return IntersectsLogs(e.Prev) || IntersectsLogs(e.Next)
	case query.Count:
		return IntersectsLogs(e.X)
	}
	return false
}

// WithValue is sel with the variable name written out as the value v:
// a field equal to var("x") equals v, and arithmetic on var("x") becomes arithmetic on
// v. Arithmetic on a value that is not a number has no result, so that
// comparison becomes one that never holds.
func WithValue(sel query.Select, name string, v domain.Value) query.Select {
	return query.Select{Kind: sel.Kind, Pred: predWithValue(sel.Pred, name, v)}
}

func predWithValue(p query.Pred, name string, v domain.Value) query.Pred {
	switch p := p.(type) {
	case *query.Cmp:
		if p.Value.Kind != query.Arith || !usesVar(p.Value.E, name) {
			return p
		}
		lit, isNumber := literal(v)
		if p.Value.E.Var == name {
			return &query.Cmp{Field: p.Field, Op: p.Op, Value: lit}
		}
		if !isNumber {
			return query.PAnd{L: query.Exists{Field: p.Field}, R: query.PNot{P: query.Exists{Field: p.Field}}}
		}
		return &query.Cmp{Field: p.Field, Op: p.Op, Value: query.Value{Kind: query.Arith, E: arithWithValue(p.Value.E, name, lit)}}
	case query.PNot:
		return query.PNot{P: predWithValue(p.P, name, v)}
	case query.PAnd:
		return query.PAnd{L: predWithValue(p.L, name, v), R: predWithValue(p.R, name, v)}
	case query.POr:
		return query.POr{L: predWithValue(p.L, name, v), R: predWithValue(p.R, name, v)}
	}
	return p
}

func usesVar(e *query.Expression, name string) bool {
	return e != nil && (e.Var == name || usesVar(e.L, name) || usesVar(e.R, name))
}

func arithWithValue(e *query.Expression, name string, lit query.Value) *query.Expression {
	switch {
	case e == nil:
		return nil
	case e.Var == name:
		return &query.Expression{Num: &lit}
	case e.Var != "" || e.Num != nil:
		return e
	}
	return &query.Expression{Op: e.Op, L: arithWithValue(e.L, name, lit), R: arithWithValue(e.R, name, lit)}
}

// literal is v as a query literal, and whether it is a number.
func literal(v domain.Value) (query.Value, bool) {
	if i, ok := v.AsInt64(); ok {
		return query.Value{Kind: query.Int, I: i}, true
	}
	if f, ok := v.AsFloat64(); ok {
		return query.Value{Kind: query.Float, F: f}, true
	}
	if b, ok := v.AsBool(); ok {
		return query.Value{Kind: query.Bool, B: b}, false
	}
	return query.Value{Kind: query.String, S: v.String()}, false
}
