// Package check judges the checks of a plan: never, some, every and counts
// over selections (see design/PIPELINE.md, "Checks"). A check judges each
// trace when it settles, again when a late event gives it a new revision,
// and once more when the run is final; it keeps a trace's judgement after
// the trace is evicted. Run-wide statements (some, a count on its own and
// the anchor rule) are decided when the run is final.
//
// A check never passes on data it did not see. A trace evicted before its
// last revision was judged is incomplete, and so is the whole run when
// telemetry was shed, when the drain never completed or when the run was
// cut short.
package check

import (
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/view"
)

// Exit codes, when the child succeeded.
const (
	// FailExit is praytel's exit code when a check fails.
	FailExit = 4
	// IncompleteExit is praytel's exit code when no check fails but one
	// cannot be decided because data is missing.
	IncompleteExit = plan.IncompleteExit
)

// Outcome is the result of a check, or of a check on one trace.
type Outcome string

// Outcomes.
const (
	Pass       Outcome = "pass"
	Fail       Outcome = "fail"
	Incomplete Outcome = "incomplete"
)

// Format is how a check reports.
type Format string

// Formats.
const (
	Text   Format = "text"
	NDJSON Format = "ndjson"
)

// View is one check as a pipeline view.
type View struct {
	spec    plan.Check
	sel     query.Expr
	want    query.Expr // the selection as written: always changes sel
	anchor  query.Expr // every and always
	anchors []query.Expr
	// usesVars says of each anchor whether it uses variables that every's
	// anchor may bind.
	usesVars []bool
	format   Format

	traces  map[string]*judged
	outcome Outcome

	// touched holds the traces with events since they were last judged.
	touched map[string]bool
	// evicted holds the traces that were evicted. What arrives for one
	// afterwards is only part of it.
	evicted map[string]bool
	// What the run lost: see Observe and Interrupt.
	drained, shed, interrupted bool
}

var (
	_ view.View        = (*View)(nil)
	_ view.Finisher    = (*View)(nil)
	_ view.Verdict     = (*View)(nil)
	_ view.Interrupter = (*View)(nil)
)

// Reasons a trace or the run is incomplete, besides those the projection
// gives (see projection.Forest.Incomplete).
const (
	reasonEvicted     = "evicted"
	reasonShed        = "shed"
	reasonNoDrain     = "drain_incomplete"
	reasonInterrupted = "interrupted"
)

// judged is the last judgement of one trace.
type judged struct {
	revision int
	outcome  Outcome
	evidence []string // trace/span or trace/log:id keys
	shown    []string // the evidence for people: span names and short IDs
	reasons  []string // why the trace is incomplete
	anchors  []int    // matches of each anchor
	lacking  []string // the span IDs of the anchors with too few items, for every
	items    int      // items of Select, for run-wide counts
}

// New compiles a check.
func New(spec plan.Check, format Format) (*View, error) {
	v := &View{spec: spec, format: format, traces: map[string]*judged{}, touched: map[string]bool{}, evicted: map[string]bool{}}
	var err error
	if v.sel, err = selection.Parse(spec.Select); err != nil {
		return nil, err
	}
	if spec.Kind == plan.CheckEvery || spec.Kind == plan.CheckAlways {
		if v.anchor, err = selection.Parse(spec.Anchor); err != nil {
			return nil, err
		}
		v.anchors = append(v.anchors, v.anchor)
	}
	v.usesVars = make([]bool, len(v.anchors))
	for _, a := range Anchors(v.sel) {
		v.anchors = append(v.anchors, a)
		v.usesVars = append(v.usesVars, spec.Kind == plan.CheckEvery && len(query.Vars(a)) > 0)
	}
	if v.anchor != nil {
		v.anchors = append(v.anchors, Anchors(v.anchor)...)
		v.usesVars = append(v.usesVars, make([]bool, len(v.anchors)-len(v.usesVars))...)
	}
	v.want = v.sel
	if spec.Kind == plan.CheckAlways {
		// The items that break the rule.
		v.sel = query.Inter{L: v.anchor, R: query.Not{X: v.sel}}
	}
	return v, nil
}

// Anchors are the selections that set the scope of a query: the upper side
// of each relation between a span and what is below it, and the two ends of
// between. Each must match in the run, or the check never ran.
func Anchors(e query.Expr) []query.Expr {
	var out []query.Expr
	switch e := e.(type) {
	case query.Child:
		out = append(out, e.Parent)
	case query.Desc:
		out = append(out, e.Anc)
	case query.Above:
		out = append(out, e.X)
	case query.Within:
		out = append(out, e.X)
	case query.Path:
		out = append(out, e.X)
	case query.Between:
		out = append(out, e.From, e.To)
	}
	for _, p := range query.Parts(e) {
		out = append(out, Anchors(p)...)
	}
	return out
}

// Observe judges nothing: a check judges whole traces. It records what
// the run lost, so that a check never passes on data it did not see.
func (v *View) Observe(ev domain.Event, _ projection.Reader) {
	switch ev := ev.(type) {
	case domain.SpanUpserted:
		v.touched[ev.TraceID] = true
	case domain.SpanParentLinked:
		v.touched[ev.TraceID] = true
	case domain.SpanClosed:
		v.touched[ev.TraceID] = true
	case domain.LogReceived:
		v.touched[ev.TraceID] = true
	case domain.LogAssigned:
		v.touched[ev.TraceID] = true
	case domain.DrainComplete:
		v.drained = true
	case domain.ForestShed:
		v.shed = true
	case domain.ForestEvicted:
		v.evict(ev.TraceID)
	}
}

// evict records that the trace is gone. Its judgement stays if it covers
// everything that arrived; otherwise the trace was never judged whole.
func (v *View) evict(id string) {
	v.evicted[id] = true
	j := v.traces[id]
	if j != nil && !v.touched[id] {
		return
	}
	if j == nil {
		j = &judged{outcome: Incomplete}
		v.traces[id] = j
	}
	v.lacks(j, reasonEvicted)
	delete(v.touched, id)
}

// lacks adds a reason that j is incomplete. A failure that missing data
// cannot undo stays a failure.
func (v *View) lacks(j *judged, reason string) {
	if !slices.Contains(j.reasons, reason) {
		j.reasons = append(j.reasons, reason)
		slices.Sort(j.reasons)
	}
	if j.outcome == Pass || v.spec.Kind == plan.CheckEvery {
		j.outcome = Incomplete
	}
}

// Interrupt records that the run was cut short.
func (v *View) Interrupt() { v.interrupted = true }

// Render judges every trace r holds (one, when the driver sends a settled
// trace) and reports nothing yet: the report comes at Finish.
func (v *View) Render(r projection.Reader, _ view.Viewport) []string {
	for id, t := range query.TracesOf(r) {
		v.judge(r, id, t)
	}
	return nil
}

func (v *View) judge(r projection.Reader, id string, t *query.Trace) {
	rev := r.Revision(id)
	if j := v.traces[id]; j != nil && j.revision == rev && rev != 0 && !v.touched[id] {
		// Judged at this revision, and nothing has arrived since. (The
		// revision alone does not say so: it starts again after an
		// eviction.)
		return
	}
	delete(v.touched, id)
	j := &judged{revision: rev, outcome: Pass, reasons: r.Incomplete(id)}
	for i := range v.anchors {
		j.anchors = append(j.anchors, v.matchesOf(i, t))
	}
	res := query.Eval(v.sel, t)
	j.items = items(v.sel, res, t)

	// definite is a failure that no missing data could undo.
	definite := false
	switch v.spec.Kind {
	case plan.CheckNever, plan.CheckAlways:
		if !res.Empty() {
			// A bad item is bad whatever else is missing.
			j.outcome, j.evidence, definite = Fail, keys(id, res), true
			for _, sp := range slices.Sorted(maps.Keys(res.Spans)) {
				j.shown = append(j.shown, shown(t, sp))
			}
		}
	case plan.CheckEvery:
		perAnchor := len(query.Vars(v.sel)) > 0
		for a := range query.Eval(v.anchor, t).Spans {
			has := res
			if perAnchor {
				// The anchor binds the variables that has uses.
				env, _ := query.BindSpan(v.anchor, t.Span(a), t, nil)
				has = query.EvalEnv(v.sel, t, env)
			}
			n := below(t, a, has, v.sel)
			ok := n > 0
			if v.spec.Count != nil {
				ok = v.spec.Count.Accepts(n)
			}
			if !ok {
				j.outcome = Fail
				j.evidence = append(j.evidence, id+"/"+a)
				j.shown = append(j.shown, fmt.Sprintf("%s has %d", shown(t, a), n))
				if c := v.spec.Count; c != nil && c.Op != "at_least" && n > c.N {
					// Too many: data that is missing can only add more.
					definite = true
				} else {
					j.lacking = append(j.lacking, a)
				}
			}
		}
		slices.Sort(j.evidence)
		slices.Sort(j.shown)
	}
	if len(j.reasons) > 0 && (j.outcome == Pass || (j.outcome == Fail && !definite)) {
		// Missing data could hide a failure, or the item that would pass.
		j.outcome = Incomplete
	}
	if v.evicted[id] {
		// This is what arrived after the trace was evicted, not the trace.
		// A failure seen before the eviction stands.
		if old := v.traces[id]; old != nil && old.outcome == Fail && j.outcome != Fail {
			return
		}
		v.lacks(j, reasonEvicted)
	}
	v.traces[id] = j
}

// matchesOf counts the spans of anchor i in a trace. An anchor of every's has
// that uses variables sees the values that each match of every's anchor binds,
// and one of those is enough.
func (v *View) matchesOf(i int, t *query.Trace) int {
	n := 0
	for env := range v.envsFor(v.usesVars[i], t) {
		if n = len(query.EvalEnv(v.anchors[i], t, env).Spans); n > 0 {
			break
		}
	}
	return n
}

// envsFor are the values of variables to evaluate a selection with.
func (v *View) envsFor(usesVars bool, t *query.Trace) iter.Seq[query.Env] {
	return func(yield func(query.Env) bool) {
		if !usesVars {
			yield(nil)
			return
		}
		for id := range query.Eval(v.anchor, t).Spans {
			env, _ := query.BindSpan(v.anchor, t.Span(id), t, nil)
			if !yield(env) {
				return
			}
		}
	}
}

// items counts what a selection holds: logs for a log query, else spans
// and the logs that are on none of those spans (a line printed outside any
// span has no span to stand for it). So a selection has no items only when
// it is empty, and never and the counts agree on that.
func items(e query.Expr, r query.Result, t *query.Trace) int {
	if k, ok := query.RecordLocal(e); ok && k == query.KindLog {
		return len(r.Logs)
	}
	n := len(r.Spans)
	for _, l := range t.Logs() {
		if r.Logs[l.ID] && !r.Spans[l.SpanID] {
			n++
		}
	}
	return n
}

// below counts the items of res under the anchor span a: its descendant
// spans, or for a log query, the logs on a or under it.
func below(t *query.Trace, a string, res query.Result, sel query.Expr) int {
	under := func(spanID string) bool {
		for id, seen := spanID, map[string]bool{}; id != "" && !seen[id]; {
			seen[id] = true
			sp := t.Span(id)
			if sp == nil {
				return false
			}
			if sp.ParentID == a {
				return true
			}
			id = sp.ParentID
		}
		return false
	}
	if k, ok := query.RecordLocal(sel); ok && k == query.KindLog {
		n := 0
		for _, l := range t.Logs() {
			if res.Logs[l.ID] && (l.SpanID == a || under(l.SpanID)) {
				n++
			}
		}
		return n
	}
	n := 0
	for id := range res.Spans {
		if under(id) {
			n++
		}
	}
	return n
}

// shown is a span for people: its name and the start of its ID.
func shown(t *query.Trace, id string) string {
	short := id
	if len(short) > 8 {
		short = short[:8]
	}
	if sp := t.Span(id); sp != nil && sp.Name != "" {
		return sp.Name + " (" + short + ")"
	}
	return short
}

func keys(trace string, r query.Result) []string {
	var out []string
	for id := range r.Spans {
		out = append(out, trace+"/"+id)
	}
	for id := range r.Logs {
		out = append(out, trace+"/log:"+id)
	}
	slices.Sort(out)
	return out
}

// Finish judges what has not been judged, decides the run-wide statements
// and reports.
func (v *View) Finish(r projection.Reader) []string {
	v.Render(r, view.Viewport{})
	return v.report(r, true)
}

// Interim is the report on the traces judged so far, while the run goes on.
// A trace that breaks the check fails it. Until then the check is incomplete:
// what it lacks can still come, and so can what breaks it.
func (v *View) Interim(r projection.Reader) []string { return v.report(r, false) }

// report decides the run-wide statements and writes the report.
func (v *View) report(r projection.Reader, final bool) []string {
	// What the run lost. Shed telemetry may have belonged to any trace,
	// judged before the shed or after.
	var lost []string
	if v.interrupted {
		lost = append(lost, reasonInterrupted)
	}
	if final && !v.drained {
		lost = append(lost, reasonNoDrain)
	}
	if v.shed {
		lost = append(lost, reasonShed)
		for _, j := range v.traces {
			v.lacks(j, reasonShed)
		}
	}

	ids := slices.Sorted(maps.Keys(v.traces))
	v.outcome = Pass
	var notes []string
	if len(lost) > 0 {
		v.outcome = Incomplete
		notes = append(notes, "incomplete run: "+strings.Join(lost, ", "))
	}
	if !final && v.outcome == Pass {
		v.outcome = Incomplete
		notes = append(notes, fmt.Sprintf("the run goes on: %d trace(s) judged", len(ids)))
	}
	for _, id := range ids {
		switch v.traces[id].outcome {
		case Fail:
			v.outcome = Fail
		case Incomplete:
			if v.outcome == Pass {
				v.outcome = Incomplete
			}
		}
	}

	// What the check has too few of.
	var hunts []hunt

	// The anchor rule: each anchor must match somewhere in the run.
	for i, a := range v.anchors {
		n := 0
		for _, j := range v.traces {
			if i < len(j.anchors) {
				n += j.anchors[i]
			}
		}
		if n == 0 && !final {
			notes = append(notes, selection.Format(a)+" has matched nothing yet")
		} else if n == 0 {
			v.outcome = Fail
			notes = append(notes, "check never exercised: "+selection.Format(a)+" matched nothing")
			hunts = append(hunts, hunt{sel: a, usesVars: v.usesVars[i]})
		}
	}

	total := 0
	for _, j := range v.traces {
		total += j.items
	}
	switch v.spec.Kind {
	case plan.CheckSome:
		switch {
		case total == 0 && !final:
			notes = append(notes, "nothing has matched "+selection.Format(v.sel)+" yet")
		case total == 0:
			v.outcome = Fail
			notes = append(notes, "nothing matched "+selection.Format(v.sel))
			hunts = append(hunts, hunt{sel: v.want})
		case !final:
			notes = append(notes, fmt.Sprintf("%d matched so far", total))
		}
	case plan.CheckCount:
		c := v.spec.Count
		switch {
		case !final && (total < c.N || c.Accepts(total)):
			notes = append(notes, fmt.Sprintf("%d matched so far, want %s %d", total, strings.ReplaceAll(c.Op, "_", " "), c.N))
		case !c.Accepts(total):
			v.outcome = Fail
			notes = append(notes, fmt.Sprintf("%d matched, want %s %d", total, strings.ReplaceAll(c.Op, "_", " "), c.N))
			if total < c.N {
				hunts = append(hunts, hunt{sel: v.want})
			}
		}
	}

	misses := v.nearMisses(r, hunts)
	if v.format == NDJSON {
		return v.ndjson(ids, notes, misses)
	}
	return v.text(ids, notes, misses)
}

func (v *View) text(ids, notes []string, misses *[]nearMiss) []string {
	lines := []string{fmt.Sprintf("praytel: check %s: %s", v.spec.Name, strings.ToUpper(string(v.outcome)))}
	for _, id := range ids {
		j := v.traces[id]
		switch j.outcome {
		case Fail:
			lines = append(lines, fmt.Sprintf("  trace %s revision %d: %s", id, j.revision, strings.Join(j.shown, ", ")))
		case Incomplete:
			lines = append(lines, fmt.Sprintf("  trace %s revision %d: incomplete: %s", id, j.revision, strings.Join(j.reasons, ", ")))
		}
	}
	for _, n := range notes {
		lines = append(lines, "  "+n)
	}
	if misses != nil {
		lines = append(lines, missLines(*misses)...)
	}
	return lines
}

type record struct {
	Check             string   `json:"check"`
	TraceID           string   `json:"trace_id,omitempty"`
	Revision          int      `json:"revision,omitempty"`
	Outcome           Outcome  `json:"outcome"`
	Evidence          []string `json:"evidence,omitempty"`
	IncompleteReasons []string `json:"incomplete_reasons,omitempty"`
	Notes             []string `json:"notes,omitempty"`
	// NearMisses is on the record of the run, if the check failed for want of
	// a span. It is empty if there is no candidate.
	NearMisses *[]nearMiss `json:"near_misses,omitempty"`
}

func (v *View) ndjson(ids, notes []string, misses *[]nearMiss) []string {
	var lines []string
	emit := func(r record) {
		b, _ := json.Marshal(r)
		lines = append(lines, string(b))
	}
	for _, id := range ids {
		j := v.traces[id]
		emit(record{Check: v.spec.Name, TraceID: id, Revision: j.revision, Outcome: j.outcome,
			Evidence: j.evidence, IncompleteReasons: j.reasons})
	}
	emit(record{Check: v.spec.Name, Outcome: v.outcome, Notes: notes, NearMisses: misses})
	return lines
}

// ExitCode is FailExit if the check failed, IncompleteExit if it could not
// be decided, and 0 if it passed. It is only meaningful after Finish.
func (v *View) ExitCode() int {
	switch v.outcome {
	case Fail:
		return FailExit
	case Incomplete:
		return IncompleteExit
	}
	return 0
}

// Outcome is the check's result, after Finish.
func (v *View) Outcome() Outcome { return v.outcome }
