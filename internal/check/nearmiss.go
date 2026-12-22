package check

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// This file says why a check found too few spans. A near miss is a span that
// has the identity a selector asks for (its name, service and component) and
// differs in another field: the span the check is about, most likely, with
// the reason that the check did not count it. See
// design/STARLARK-QUERIES.md, "Near misses".

// maxNearMisses is how many near misses a check shows.
const maxNearMisses = 3

// maxShownValue is how much of a value the text report shows, in runes.
const maxShownValue = 120

// nearMiss is a span that a selector of a failed check almost matches.
type nearMiss struct {
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
	// Span and Trace name the two for people: component/name, and for the
	// trace its first span with an ID it holds.
	Span     string       `json:"span"`
	Trace    string       `json:"trace"`
	Selector string       `json:"selector"`
	Fields   []difference `json:"fields"`
}

// difference is a field that keeps a span out of a selector. Got is nil if
// the span does not have the field.
type difference struct {
	Field string  `json:"field"`
	Want  string  `json:"want"`
	Got   *string `json:"got"`
}

// hunt is one selection that has too few spans, and where to look for what
// it missed.
type hunt struct {
	sel query.Expr
	// trace is the trace to look in, or nil for all of them.
	trace *query.Trace
	env   query.Env
	// usesVars is set if sel uses variables that every's anchor binds, and
	// env is not set yet.
	usesVars bool
	// near are the spans to look at first. The others of the trace count
	// only if no span of near is a near miss, and never if only is set.
	near map[string]bool
	only bool
}

// nearMisses are the near misses of a failed check, the closest first. It is
// nil if the check did not fail for want of a span: it passed, or found too
// many, or is about logs. runWide are the selections that the whole run has
// too few of.
//
// It looks at the traces that are still held, after the run is judged, so a
// check that passes pays nothing. Only a selection of runWide is looked for
// in every trace: without one, the traces that failed are all it reads.
func (v *View) nearMisses(r projection.Reader, runWide []hunt) *[]nearMiss {
	if v.outcome != Fail {
		return nil
	}
	lacks := func(id string) bool {
		j := v.traces[id]
		return j != nil && j.outcome == Fail && (v.spec.Kind == plan.CheckAlways || len(j.lacking) > 0)
	}
	// What is left of an evicted trace is not the trace.
	held := func(id string) bool { return !v.evicted[id] }
	if len(runWide) == 0 {
		held = func(id string) bool { return !v.evicted[id] && lacks(id) }
	}
	traces := query.TracesWhere(r, held)

	hunts := runWide
	searched := false
	for id, j := range v.traces {
		if !lacks(id) {
			continue
		}
		searched = searched || len(selectors(v.want)) > 0
		if t := traces[id]; t != nil {
			hunts = append(hunts, v.huntsIn(t, j)...)
		}
	}

	found := map[[3]string]*candidate{}
	for _, h := range hunts {
		if h.trace != nil {
			h.in(h.trace, found)
			continue
		}
		searched = searched || len(selectors(h.sel)) > 0
		for _, t := range traces {
			for h.env = range v.envsFor(h.usesVars, t) {
				h.in(t, found)
			}
		}
	}
	if !searched {
		return nil
	}
	misses := closest(found, maxNearMisses)
	return &misses
}

// candidate is a near miss with the text that orders it, made when two near
// misses differ in nothing before it.
type candidate struct {
	nearMiss
	text    string
	hasText bool
}

func (c *candidate) lines() string {
	if !c.hasText {
		c.text, c.hasText = strings.Join(differenceLines(c.nearMiss), "\n"), true
	}
	return c.text
}

// closest are the n first of found in the order of closer, without sorting
// the others.
func closest(found map[[3]string]*candidate, n int) []nearMiss {
	best := make([]*candidate, 0, n+1)
	for _, c := range found {
		if len(best) == n && closer(c, best[n-1]) >= 0 {
			continue
		}
		at, _ := slices.BinarySearchFunc(best, c, closer)
		best = slices.Insert(best, at, c)
		best = best[:min(len(best), n)]
	}
	out := make([]nearMiss, len(best))
	for i, c := range best {
		out[i] = c.nearMiss
	}
	return out
}

// huntsIn is what a trace that fails every or always has too few of.
func (v *View) huntsIn(t *query.Trace, j *judged) []hunt {
	if v.spec.Kind == plan.CheckAlways {
		// The spans that break the rule, and why.
		return []hunt{{sel: v.want, trace: t, near: query.Eval(v.sel, t).Spans, only: true}}
	}
	var out []hunt
	for _, a := range j.lacking {
		sp := t.Span(a)
		if sp == nil {
			continue
		}
		env, _ := query.BindSpan(v.anchor, sp, t, nil)
		below := query.Desc{Anc: anchorSpan(a), Kid: query.Select{Kind: query.KindSpan}}
		out = append(out, hunt{sel: v.want, trace: t, env: env, near: query.Eval(below, t).Spans})
	}
	return out
}

// anchorSpan selects one span of a trace.
func anchorSpan(id string) query.Expr {
	return query.Select{Kind: query.KindSpan, Pred: &query.Cmp{
		Field: query.Field{Scope: "span", Intrinsic: true, Name: "id"},
		Value: query.Value{Kind: query.String, S: id},
	}}
}

// in adds the near misses of h in one trace to found.
func (h hunt) in(t *query.Trace, found map[[3]string]*candidate) {
	var matched map[string]bool
	trace := "" // the label of t, made for the first near miss
	for _, s := range selectors(h.sel) {
		identity, others := split(s)
		if identity == nil || len(others) == 0 {
			continue
		}
		if matched == nil {
			matched = query.EvalEnv(h.sel, t, h.env).Spans
		}
		first, rest := map[string][]difference{}, map[string][]difference{}
		for id := range query.EvalEnv(query.Select{Kind: query.KindSpan, Pred: identity}, t, h.env).Spans {
			if matched[id] || h.only && !h.near[id] {
				continue
			}
			ds := h.differences(t, t.Span(id), others)
			if len(ds) == 0 {
				continue // it matches s: the rest of the selection keeps it out
			}
			if h.near[id] {
				first[id] = ds
			} else {
				rest[id] = ds
			}
		}
		if len(first) == 0 {
			first = rest
		}
		if len(first) == 0 {
			continue
		}
		text := selection.Format(s)
		if trace == "" {
			trace = traceLabel(t)
		}
		for id, ds := range first {
			key := [3]string{t.ID, id, text}
			c := &candidate{nearMiss: nearMiss{TraceID: t.ID, SpanID: id, Span: spanLabel(t.Span(id)), Trace: trace, Selector: text, Fields: ds}}
			// Two anchors can miss the same span for different values.
			if old, ok := found[key]; !ok || closer(c, old) < 0 {
				found[key] = c
			}
		}
	}
}

// differences are the conditions that do not hold for sp.
func (h hunt) differences(t *query.Trace, sp *projection.Span, cs []selection.Condition) []difference {
	var out []difference
	for _, c := range cs {
		if t.Holds(c.Pred, sp, h.env) {
			continue
		}
		d := difference{Field: c.Field.String(), Want: c.String()}
		if p, ok := c.Pred.(*query.Cmp); ok && p.Value.Kind == query.Arith {
			if v, ok := p.Value.E.Value(h.env); ok {
				d.Want += " = " + literal(c.Field, v)
			}
		}
		if v, ok := t.Value(sp, c.Field); ok {
			got := literal(c.Field, v)
			d.Got = &got
		}
		out = append(out, d)
	}
	return out
}

// selectors are the span selectors that e needs matches of: not those under
// a ~, which must not match.
func selectors(e query.Expr) []query.Select {
	switch e := e.(type) {
	case query.Select:
		if e.Kind == query.KindSpan {
			return []query.Select{e}
		}
		return nil
	case query.Not:
		return nil
	}
	var out []query.Select
	for _, p := range query.Parts(e) {
		out = append(out, selectors(p)...)
	}
	return out
}

// split divides the conditions of a selector: identity says which span it is
// about, others what that span must be like. identity is nil if the selector
// does not say: with no condition on a name, a service or a component, or
// only ones that nearly every span meets, such as ~eq("x") and exists().
func split(s query.Select) (identity query.Pred, others []selection.Condition) {
	names := false
	for _, c := range selection.Conditions(s.Pred) {
		if !isIdentity(c.Field) {
			others = append(others, c)
			continue
		}
		switch c.Pred.(type) {
		case query.PNot, query.Exists:
		default:
			names = true
		}
		if identity == nil {
			identity = c.Pred
		} else {
			identity = query.PAnd{L: identity, R: c.Pred}
		}
	}
	if !names {
		return nil, others
	}
	return identity, others
}

func isIdentity(f query.Field) bool {
	switch f.String() {
	case "name", "service", "component":
		return true
	}
	return false
}

// closer orders near misses: the fewest differences first, then by what they
// say, which is the same in each run, and last by their IDs.
func closer(a, b *candidate) int {
	if c := cmp.Or(
		cmp.Compare(len(a.Fields), len(b.Fields)),
		cmp.Compare(a.Selector, b.Selector),
		cmp.Compare(a.Span, b.Span),
		cmp.Compare(a.Trace, b.Trace),
	); c != 0 {
		return c
	}
	return cmp.Or(
		cmp.Compare(a.lines(), b.lines()),
		cmp.Compare(a.TraceID, b.TraceID),
		cmp.Compare(a.SpanID, b.SpanID),
	)
}

// missLines are the lines of the text report.
func missLines(misses []nearMiss) []string {
	if len(misses) == 0 {
		return []string{"  no candidate"}
	}
	var out []string
	for _, m := range misses {
		out = append(out, "  near miss "+m.Span+" in trace "+m.Trace)
		out = append(out, differenceLines(m)...)
	}
	return out
}

func differenceLines(m nearMiss) []string {
	var out []string
	for _, d := range m.Fields {
		got := "nothing"
		if d.Got != nil {
			got = shorten(*d.Got)
		}
		out = append(out, "    "+d.Field+": want "+shorten(d.Want)+", got "+got)
	}
	return out
}

func shorten(s string) string {
	if r := []rune(s); len(r) > maxShownValue {
		return string(r[:maxShownValue]) + "…"
	}
	return s
}

// literal writes a value as a script would.
func literal(f query.Field, v domain.Value) string {
	switch v.Kind() {
	case domain.ValueString:
		return syntax.Quote(v.String(), false)
	case domain.ValueBool:
		if b, _ := v.AsBool(); b {
			return "True"
		}
		return "False"
	case domain.ValueInt64:
		if f.Intrinsic && f.Name == "duration" {
			i, _ := v.AsInt64()
			return syntax.Quote(time.Duration(i).String(), false)
		}
	}
	return printable(v.String())
}

// spanLabel is component/name, or what there is of the two.
func spanLabel(sp *projection.Span) string {
	name := sp.Name
	if name == "" {
		name = "(" + short(sp.ID) + ")"
	}
	if sp.Component != "" {
		name = sp.Component + "/" + name
	}
	return printable(name)
}

// traceLabel names a trace by its first span and an ID that the span holds,
// such as web/Orders.Create{order.id="A-1001"}; without one, by the start of
// the trace ID.
func traceLabel(t *query.Trace) string {
	root := t.Root()
	if root == nil {
		return short(t.ID)
	}
	var id *domain.Attr
	for i, a := range root.Attributes {
		if isID(a.Key) && (id == nil || a.Key < id.Key) {
			id = &root.Attributes[i]
		}
	}
	if id == nil {
		return spanLabel(root) + " (" + short(t.ID) + ")"
	}
	value := shorten(literal(query.Field{Name: id.Key}, id.Value))
	return spanLabel(root) + "{" + printable(id.Key) + "=" + value + "}"
}

// isID reports whether an attribute's key says that its value is an ID.
func isID(key string) bool {
	return key != "thread.id" && (key == "id" || strings.HasSuffix(key, ".id") || strings.HasSuffix(key, "_id"))
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// printable replaces what would break the line.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
}
