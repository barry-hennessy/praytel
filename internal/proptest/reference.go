package proptest

import (
	"regexp"
	"strings"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
)

// This file is a second evaluator of the query tree, written from the
// rules of the language and not from internal/query/eval.go. It asks of
// one record at a time "does the query select this?", and works out
// everything it needs to know for that from scratch. It is slow and it
// shares no code with the evaluator it is compared with.

// Reference is what the query selects in one trace of the forest,
// according to the reference evaluator.
func Reference(e query.Expr, f projection.Reader, trace string) query.Result {
	w := refOf(f, trace)
	return w.result(e, nil)
}

// ReferencePath is the path view of a selection of spans: each of them, the
// spans above it and the spans below it.
func ReferencePath(f projection.Reader, trace string, selected map[string]bool) map[string]bool {
	w := refOf(f, trace)
	out := map[string]bool{}
	for _, sp := range w.spans {
		for _, other := range w.spans {
			if selected[other.ID] && (sp == other || w.above(sp, other) || w.above(other, sp)) {
				out[sp.ID] = true
			}
		}
	}
	return out
}

// refTrace is the records of one trace that a query can select.
type refTrace struct {
	spans []*projection.Span
	logs  []*projection.Log
}

type refEnv map[string]domain.Value

func refOf(f projection.Reader, trace string) refTrace {
	var w refTrace
	for sp := range f.Spans() {
		if sp.TraceID == trace && !sp.Synthetic && !sp.Declared {
			w.spans = append(w.spans, sp)
		}
	}
	for l := range f.Logs() {
		if l.TraceID == trace {
			w.logs = append(w.logs, l)
		}
	}
	return w
}

func (w refTrace) result(e query.Expr, env refEnv) query.Result {
	r := query.Result{Spans: map[string]bool{}, Logs: map[string]bool{}}
	for _, sp := range w.spans {
		if w.hasSpan(e, sp, env) {
			r.Spans[sp.ID] = true
		}
	}
	for _, l := range w.logs {
		if w.hasLog(e, l, env) {
			r.Logs[l.ID] = true
		}
	}
	return r
}

func (w refTrace) span(id string) *projection.Span {
	for _, sp := range w.spans {
		if sp.ID == id {
			return sp
		}
	}
	return nil
}

// above reports whether a is an ancestor of sp: some number of steps from
// child to parent leads from sp to a. A trace has no longer chain than it
// has spans, so more steps than that only go round a cycle. No span is
// above itself.
func (w refTrace) above(a, sp *projection.Span) bool {
	if a == sp {
		return false
	}
	at := sp
	for range w.spans {
		at = w.span(at.ParentID)
		if at == nil {
			return false
		}
		if at == a {
			return true
		}
	}
	return false
}

func earlierSibling(a, sp *projection.Span) bool {
	return a != sp && a.ParentID == sp.ParentID && !a.Start.IsZero() && a.Start.Before(sp.Start)
}

// refLongForm is the query that a shorthand stands for.
func refLongForm(e query.Expr) (query.Expr, bool) {
	all := query.Select{Kind: query.KindSpan}
	switch e := e.(type) {
	case query.Within:
		return query.Either{L: e.X, R: query.Desc{Anc: e.X, Kid: all}}, true
	case query.Path:
		below := query.Desc{Anc: e.X, Kid: all}
		return query.Either{L: query.Either{L: e.X, R: below}, R: query.Above{X: all, Below: e.X}}, true
	case query.Between:
		from := query.Either{L: e.From, R: query.Desc{Anc: e.From, Kid: all}}
		to := query.Either{L: e.To, R: query.Above{X: all, Below: e.To}}
		return query.Inter{L: from, R: to}, true
	}
	return nil, false
}

// upper is a relation that selects from its anchor: an item of x is kept if
// some span of other stands in rel to the item's span. The item gives the
// variables.
type upper struct {
	x, other query.Expr
	rel      func(w refTrace, sp, other *projection.Span) bool
}

func upperOf(e query.Expr) (upper, bool) {
	switch e := e.(type) {
	case query.Above:
		return upper{e.X, e.Below, func(w refTrace, sp, o *projection.Span) bool { return w.above(sp, o) }}, true
	case query.Before:
		return upper{e.X, e.Later, func(_ refTrace, sp, o *projection.Span) bool { return earlierSibling(sp, o) }}, true
	}
	return upper{}, false
}

func (w refTrace) keepsUpper(u upper, sp *projection.Span, env refEnv) bool {
	inner, ok := w.anchor(u.x, sp, env)
	if !ok {
		return false
	}
	for _, o := range w.spans {
		if u.rel(w, sp, o) && w.hasSpan(u.other, o, inner) {
			return true
		}
	}
	return false
}

// relation is a structure operator: one side is selected from, and an item
// of it is kept if some span of the other side, the anchor, stands in rel
// to the item's span.
type relation struct {
	anchor, from query.Expr
	rel          func(w refTrace, anchor, sp *projection.Span) bool
}

func relationOf(e query.Expr) (relation, bool) {
	switch e := e.(type) {
	case query.Child:
		return relation{e.Parent, e.Kid, func(_ refTrace, a, sp *projection.Span) bool { return sp.ParentID == a.ID }}, true
	case query.Desc:
		return relation{e.Anc, e.Kid, func(w refTrace, a, sp *projection.Span) bool { return w.above(a, sp) }}, true
	case query.After:
		return relation{e.Prev, e.Next, func(_ refTrace, a, sp *projection.Span) bool { return earlierSibling(a, sp) }}, true
	}
	return relation{}, false
}

// holds reports whether the relation has an anchor for sp such that
// selected holds with the variables that the anchor binds.
func (w refTrace) holds(r relation, sp *projection.Span, env refEnv, selected func(refEnv) bool) bool {
	for _, a := range w.spans {
		inner, ok := w.anchor(r.anchor, a, env)
		if ok && r.rel(w, a, sp) && selected(inner) {
			return true
		}
	}
	return false
}

// anchor reports whether e selects a, and the variables that are bound for
// the other side then: those of env and, if e is one span selection, those
// it binds.
func (w refTrace) anchor(e query.Expr, a *projection.Span, env refEnv) (refEnv, bool) {
	sel, ok := e.(query.Select)
	if !ok || sel.Kind != query.KindSpan {
		return env, w.hasSpan(e, a, env)
	}
	if sel.Pred == nil {
		return env, true
	}
	return refHolds(sel.Pred, w.spanField(a), env)
}

func (w refTrace) hasSpan(e query.Expr, sp *projection.Span, env refEnv) bool {
	if r, ok := relationOf(e); ok {
		return w.holds(r, sp, env, func(inner refEnv) bool { return w.hasSpan(r.from, sp, inner) })
	}
	if long, ok := refLongForm(e); ok {
		return w.hasSpan(long, sp, env)
	}
	if u, ok := upperOf(e); ok {
		return w.keepsUpper(u, sp, env)
	}
	switch e := e.(type) {
	case query.Select:
		if e.Kind == query.KindSpan {
			return refMatches(e.Pred, w.spanField(sp), env)
		}
		// A log stands for the span it is on.
		for _, l := range w.logs {
			if l.SpanID == sp.ID && w.hasLog(e, l, env) {
				return true
			}
		}
		return false
	case query.Both:
		return w.some(e.L, env) && w.some(e.R, env) && (w.hasSpan(e.L, sp, env) || w.hasSpan(e.R, sp, env))
	case query.Either:
		return w.hasSpan(e.L, sp, env) || w.hasSpan(e.R, sp, env)
	case query.Inter:
		return w.hasSpan(e.L, sp, env) && w.hasSpan(e.R, sp, env)
	case query.Not:
		return !w.hasSpan(e.X, sp, env)
	case query.Count:
		return w.counts(e, env) && w.hasSpan(e.X, sp, env)
	}
	return false
}

func (w refTrace) hasLog(e query.Expr, l *projection.Log, env refEnv) bool {
	if r, ok := relationOf(e); ok {
		// A log has a place in the tree through the span it is on.
		sp := w.span(l.SpanID)
		return sp != nil && w.holds(r, sp, env, func(inner refEnv) bool {
			return w.hasSpan(r.from, sp, inner) && w.hasLog(r.from, l, inner)
		})
	}
	if long, ok := refLongForm(e); ok {
		return w.hasLog(long, l, env)
	}
	if u, ok := upperOf(e); ok {
		sp := w.span(l.SpanID)
		return sp != nil && w.hasLog(u.x, l, env) && w.keepsUpper(u, sp, env)
	}
	switch e := e.(type) {
	case query.Select:
		return e.Kind == query.KindLog && refMatches(e.Pred, refLogField(l), env)
	case query.Both:
		return w.some(e.L, env) && w.some(e.R, env) && (w.hasLog(e.L, l, env) || w.hasLog(e.R, l, env))
	case query.Either:
		return w.hasLog(e.L, l, env) || w.hasLog(e.R, l, env)
	case query.Inter:
		return w.hasLog(e.L, l, env) && w.hasLog(e.R, l, env)
	case query.Count:
		return w.counts(e, env) && w.hasLog(e.X, l, env)
	}
	return false // ~ gives spans only
}

// some reports whether the trace has an item of e.
func (w refTrace) some(e query.Expr, env refEnv) bool {
	r := w.result(e, env)
	return len(r.Spans)+len(r.Logs) > 0
}

// counts reports whether the trace has a number of items that the count
// accepts: of logs if each one of them is decided on its own, else of
// spans.
func (w refTrace) counts(e query.Count, env refEnv) bool {
	r := w.result(e.X, env)
	n := int64(len(r.Spans))
	if onlyLogs(e.X) {
		n = int64(len(r.Logs))
	}
	return refOrder(float64(n), float64(e.N), e.Op)
}

func onlyLogs(e query.Expr) bool {
	switch e := e.(type) {
	case query.Select:
		return e.Kind == query.KindLog
	case query.Either:
		return onlyLogs(e.L) && onlyLogs(e.R)
	case query.Inter:
		return onlyLogs(e.L) && onlyLogs(e.R)
	case query.Not:
		return onlyLogs(e.X)
	}
	return false
}

type refField func(query.Field) (domain.Value, bool)

func refAttr(attrs []domain.Attr, key string) (domain.Value, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return domain.Value{}, false
}

func refText(s string) (domain.Value, bool) { return domain.StringValue(s), true }

func (w refTrace) spanField(sp *projection.Span) refField {
	return func(f query.Field) (domain.Value, bool) {
		if !f.Intrinsic {
			if f.Scope == "resource" {
				return refAttr(sp.Resource, f.Name)
			}
			return refAttr(sp.Attributes, f.Name)
		}
		switch f.Scope + " " + f.Name {
		case "span name":
			return refText(sp.Name)
		case "span component":
			return refText(sp.Component)
		case "span status":
			return refText([]string{"unset", "ok", "error"}[sp.Status])
		case "span kind":
			return refText([]string{"unspecified", "internal", "server", "client", "producer", "consumer"}[sp.Kind])
		case "span duration":
			return domain.Int64Value(int64(sp.End.Sub(sp.Start))), !sp.Start.IsZero() && !sp.End.IsZero()
		case "trace id":
			return refText(sp.TraceID)
		}
		return domain.Value{}, false
	}
}

func refLogField(l *projection.Log) refField {
	return func(f query.Field) (domain.Value, bool) {
		if !f.Intrinsic {
			return refAttr(l.Attributes, f.Name)
		}
		switch f.Scope + " " + f.Name {
		case "log body":
			return refText(l.Body)
		case "log source":
			return refText(string(l.Source))
		case "log severity":
			return domain.Int64Value(int64(l.SeverityNumber)), l.SeverityNumber != 0
		case "log severity_text":
			return domain.StringValue(l.SeverityText), l.SeverityText != ""
		case "trace id":
			return refText(l.TraceID)
		}
		return domain.Value{}, false
	}
}

func refMatches(p query.Pred, get refField, env refEnv) bool {
	if p == nil {
		return true
	}
	_, ok := refHolds(p, get, env)
	return ok
}

// refHolds reports whether p holds for a record, and env with the variables
// that p bound: a field equal to var("x"), with no value yet, holds for any value of
// the field and gives it to the variable. A side that does not hold binds nothing, and
// neither does ~.
func refHolds(p query.Pred, get refField, env refEnv) (refEnv, bool) {
	switch p := p.(type) {
	case query.Exists:
		_, ok := get(p.Field)
		return env, ok
	case query.PNot:
		_, ok := refHolds(p.P, get, env)
		return env, !ok
	case query.PAnd:
		l, ok := refHolds(p.L, get, env)
		if !ok {
			return env, false
		}
		return refHolds(p.R, get, l)
	case query.POr:
		if l, ok := refHolds(p.L, get, env); ok {
			return l, true
		}
		return refHolds(p.R, get, env)
	case *query.Cmp:
		have, ok := get(p.Field)
		if !ok {
			return env, false
		}
		if p.Value.Kind != query.Arith {
			return env, refCompare(have, p.Op, literalValue(p.Value))
		}
		if name := p.Value.E.Var; name != "" && p.Op == query.Eq {
			if _, bound := env[name]; !bound {
				next := refEnv{name: have}
				for k, v := range env {
					next[k] = v
				}
				return next, true
			}
		}
		want, ok := refArith(p.Value.E, env)
		return env, ok && refCompare(have, p.Op, want)
	}
	return env, false
}

func literalValue(v query.Value) domain.Value {
	switch v.Kind {
	case query.Int, query.Duration:
		return domain.Int64Value(v.I)
	case query.Float:
		return domain.Float64Value(v.F)
	case query.Bool:
		return domain.BoolValue(v.B)
	}
	return domain.StringValue(v.S)
}

func refNumber(v domain.Value) (float64, bool) {
	if i, ok := v.AsInt64(); ok {
		return float64(i), true
	}
	return v.AsFloat64()
}

// refArith is arithmetic on numbers: on two integers an integer, except /.
func refArith(e *query.Expression, env refEnv) (domain.Value, bool) {
	if e.Var != "" {
		v, ok := env[e.Var]
		return v, ok
	}
	if e.Num != nil {
		return literalValue(*e.Num), true
	}
	l, lok := refArith(e.L, env)
	r, rok := refArith(e.R, env)
	x, xok := refNumber(l)
	y, yok := refNumber(r)
	if !lok || !rok || !xok || !yok || (e.Op == '/' && y == 0) {
		return domain.Value{}, false
	}
	return domain.Float64Value(map[byte]float64{'+': x + y, '-': x - y, '*': x * y, '/': x / max(y, -y) * sign(y)}[e.Op]), true
}

func sign(y float64) float64 {
	if y < 0 {
		return -1
	}
	return 1
}

// refCompare compares values of one type: strings, bools, or numbers of
// either kind. Values of two types are different and have no order.
func refCompare(have domain.Value, op query.Op, want domain.Value) bool {
	hs, hIsString := have.AsString()
	ws, wIsString := want.AsString()
	switch op {
	case query.Re:
		return hIsString && regexp.MustCompile("^(?:"+ws+")$").MatchString(hs)
	case query.Contains:
		return hIsString && strings.Contains(hs, ws)
	}
	if hIsString && wIsString {
		return refOrder(float64(strings.Compare(hs, ws)), 0, op)
	}
	hb, hIsBool := have.AsBool()
	wb, wIsBool := want.AsBool()
	if hIsBool && wIsBool {
		return op == query.Eq && hb == wb
	}
	x, xok := refNumber(have)
	y, yok := refNumber(want)
	if xok && yok {
		return refOrder(x, y, op)
	}
	return false
}

func refOrder(x, y float64, op query.Op) bool {
	switch op {
	case query.Eq:
		return x == y
	case query.Gt:
		return x > y
	case query.Ge:
		return x >= y
	case query.Lt:
		return x < y
	case query.Le:
		return x <= y
	}
	return false
}
