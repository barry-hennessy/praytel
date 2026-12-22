package proptest

import (
	"fmt"
	"slices"
	"strings"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// This file is the vocabulary the property tests are written in. A test
// reads as the rule it checks: given AnyRun and AnyQuery, this holds.

// Run is the telemetry of one generated run of a wrapped command: the
// events the correlator would send, ending with the drain.
type Run struct {
	Events []domain.Event
	// traces holds the same events by trace, each in the order sent.
	traces [][]domain.Event
}

func runOf(t *rapid.T, traces [][]domain.Event) Run {
	return Run{Events: append(Interleave(t, traces), domain.DrainComplete{}), traces: traces}
}

// AnyRun draws a run, awkward shapes included: logs on no real span,
// parents that never arrive, parent cycles, spans that never end.
func AnyRun(t *rapid.T) Run { return runOf(t, Traces(t, Shape{Awkward: true})) }

// AnyRunWithoutCycles is AnyRun with no span among its own ancestors.
func AnyRunWithoutCycles(t *rapid.T) Run {
	return runOf(t, Traces(t, Shape{Awkward: true, NoCycles: true}))
}

// CompleteRun draws a run with nothing missing: every span ends and has
// its parent, and every log is on a span that arrived.
func CompleteRun(t *rapid.T) Run { return runOf(t, Traces(t, Shape{})) }

// InAnotherOrder is the same run with its traces' events interleaved
// another way. Each trace's own events keep their order.
func (r Run) InAnotherOrder(t *rapid.T) Run { return runOf(t, r.traces) }

// WithControlEvents is the run with evictions and shed telemetry
// announced here and there.
func (r Run) WithControlEvents(t *rapid.T) Run {
	ids := r.TraceIDs()
	var out []domain.Event
	for _, ev := range r.Events {
		out = append(out, ev)
		switch rapid.IntRange(0, 7).Draw(t, "control event") {
		case 0:
			out = append(out, domain.ForestShed{})
		case 1:
			if len(ids) > 0 {
				out = append(out, domain.ForestEvicted{TraceID: pick(t, "evict", ids)})
			}
		}
	}
	return Run{Events: out, traces: r.traces}
}

// Forest is the projection of the whole run, its clock pinned at T0.
func (r Run) Forest() *projection.Forest { return Forest(r.Events) }

// Feed is the run as the channel the correlator would send it on, closed
// after the last event.
func (r Run) Feed() <-chan domain.Event {
	ch := make(chan domain.Event, len(r.Events))
	for _, ev := range r.Events {
		ch <- ev
	}
	close(ch)
	return ch
}

// String prints the events one to a line, for a failure message.
func (r Run) String() string { return Describe(r.Events) }

// TraceIDs are the traces of the run, sorted.
func (r Run) TraceIDs() []string {
	seen := map[string]bool{}
	for _, ev := range r.Events {
		if id := TraceOf(ev); id != "" {
			seen[id] = true
		}
	}
	var ids []string
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// NothingMissing reports whether the run is provably complete, as the
// reference manual defines it for a snapshot: no span is unclosed, declared
// but unseen, missing its parent or in a parent cycle, and at least one
// span arrived.
func (r Run) NothingMissing() bool {
	f := r.Forest()
	f.Finalize()
	real := 0
	for sp := range f.Spans() {
		if !sp.Synthetic && !sp.Declared {
			real++
		}
		if inParentCycle(f, sp) {
			return false
		}
	}
	for _, id := range r.TraceIDs() {
		if len(f.Incomplete(id)) > 0 {
			return false
		}
	}
	return real > 0
}

// TraceOf is the trace an event belongs to, or "" for a control event.
func TraceOf(ev domain.Event) string {
	switch ev := ev.(type) {
	case domain.SpanUpserted:
		return ev.TraceID
	case domain.SpanParentLinked:
		return ev.TraceID
	case domain.SpanClosed:
		return ev.TraceID
	case domain.LogReceived:
		if ev.TraceID == "" {
			return ev.DeclaredTraceID
		}
		return ev.TraceID
	case domain.LogAssigned:
		return ev.TraceID
	}
	return ""
}

// IsControl reports whether ev is a control event: the drain, an
// eviction or shed telemetry.
func IsControl(ev domain.Event) bool {
	switch ev.(type) {
	case domain.DrainComplete, domain.ForestEvicted, domain.ForestShed:
		return true
	}
	return false
}

// AnyQuery draws a query of any shape.
func AnyQuery(t *rapid.T) query.Expr { return Query(t, Queries{}) }

// QueryOneLogDecides draws a query that a single log satisfies or not:
// selections of logs under &, || and !.
func QueryOneLogDecides(t *rapid.T) query.Expr {
	return Query(t, Queries{Local: true, Kind: query.KindLog})
}

// QueryOneSpanDecides is QueryOneLogDecides for spans.
func QueryOneSpanDecides(t *rapid.T) query.Expr {
	return Query(t, Queries{Local: true, Kind: query.KindSpan})
}

// AnyAttrsStage draws attrs("GLOBS") or no_attrs().
func AnyAttrsStage(t *rapid.T) plan.Stage {
	if chance(t, "no_attrs", 20) {
		return plan.Stage{Kind: plan.StageNoAttrs}
	}
	globs := rapid.SliceOfN(rapid.SampledFrom([]string{"k", "n", "flag", "-k", "-n", "f*", "*", "-f*"}), 0, 3).Draw(t, "globs")
	return plan.Stage{Kind: plan.StageAttrs, Globs: strings.Join(globs, " ")}
}

// AnyStage draws a stage: attrs, no_attrs or where with any query.
func AnyStage(t *rapid.T) plan.Stage {
	if chance(t, "where", 50) {
		return plan.Stage{Kind: plan.StageWhere, Query: selection.Format(AnyQuery(t))}
	}
	return AnyAttrsStage(t)
}

// Contents lists what a reader shows, in a fixed order: each span with
// its parent, name and attributes, and each log with the span it is on. Two
// readers that show the same have the same contents.
func Contents(r projection.Reader) string {
	var lines []string
	for sp := range r.Spans() {
		attrs := make([]string, len(sp.Attributes))
		for i, a := range sp.Attributes {
			attrs[i] = a.Key + "=" + a.Value.String()
		}
		lines = append(lines, fmt.Sprintf("span %s/%s parent=%q name=%q attrs=%v logs=%v", sp.TraceID, sp.ID, sp.ParentID, sp.Name, attrs, sp.Logs))
	}
	for l := range r.Logs() {
		lines = append(lines, fmt.Sprintf("log %s on %s/%s %q", l.ID, l.TraceID, l.SpanID, l.Body))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// IsStructural reports whether the query uses the relation between spans:
// > or >>.
func IsStructural(e query.Expr) bool {
	switch e := e.(type) {
	case query.Child, query.Desc:
		return true
	case query.Not:
		return IsStructural(e.X)
	case query.Both:
		return IsStructural(e.L) || IsStructural(e.R)
	case query.Either:
		return IsStructural(e.L) || IsStructural(e.R)
	case query.Inter:
		return IsStructural(e.L) || IsStructural(e.R)
	}
	return false
}

func anyStages(t *rapid.T, draw func(*rapid.T) plan.Stage) []plan.Stage {
	var out []plan.Stage
	for range rapid.IntRange(0, 2).Draw(t, "stages") {
		out = append(out, draw(t))
	}
	return out
}

// TheStream is the output of praytel with no mode flag: every log line as
// it comes, to stdout.
func TheStream(stages ...plan.Stage) plan.Output {
	return plan.Output{Stages: stages, View: plan.View{Kind: plan.ViewStream}, Emit: plan.Each, Sink: plan.Sink{Kind: plan.SinkStdout}}
}

// AnyOutput draws a valid output that writes to stdout or stderr: the
// stream, a snapshot (which may decide the exit code), or a tree or graph
// sent per settled trace or at the end.
func AnyOutput(t *rapid.T) plan.Output {
	sink := plan.Sink{Kind: pick(t, "sink", []string{plan.SinkStdout, plan.SinkStderr})}
	var o plan.Output
	switch pick(t, "view", []string{plan.ViewStream, plan.ViewSnapshot, plan.ViewTree, plan.ViewGraph}) {
	case plan.ViewStream:
		o = plan.Output{
			Stages: anyStages(t, func(t *rapid.T) plan.Stage {
				if q := QueryOneLogDecides(t); chance(t, "where", 40) {
					return plan.Stage{Kind: plan.StageWhere, Query: selection.Format(q)}
				}
				return AnyAttrsStage(t)
			}),
			View: plan.View{Kind: plan.ViewStream}, Emit: plan.Each, Sink: sink,
		}
	case plan.ViewSnapshot:
		sink.Exit = rapid.Bool().Draw(t, "exit")
		o = plan.Output{
			Stages: anyStages(t, AnyStage),
			View: plan.View{
				Kind:     plan.ViewSnapshot,
				Sections: pick(t, "sections", [][]string{{plan.SectionTree}, {plan.SectionGraph}, {plan.SectionTree, plan.SectionGraph}}),
				Logs:     rapid.Bool().Draw(t, "logs"),
			},
			Emit: plan.Final, Sink: sink,
		}
	default:
		o = plan.Output{
			Stages: anyStages(t, AnyStage),
			View:   plan.View{Kind: pick(t, "tree or graph", []string{plan.ViewTree, plan.ViewGraph})},
			Emit:   pick(t, "trigger", []plan.Trigger{plan.Settled, plan.Final}),
			Sink:   sink,
		}
	}
	if err := (plan.Plan{Outputs: []plan.Output{o}}).Validate(); err != nil {
		t.Fatalf("the generator made an output that is not valid: %+v: %v", o, err)
	}
	return o
}

// AnyPlan draws a valid plan of one to three outputs.
func AnyPlan(t *rapid.T) plan.Plan {
	var p plan.Plan
	for range rapid.IntRange(1, 3).Draw(t, "outputs") {
		p.Outputs = append(p.Outputs, AnyOutput(t))
	}
	return p
}

// inParentCycle reports whether following sp's parents never reaches a
// root: some span on the way is its own ancestor.
func inParentCycle(f *projection.Forest, sp *projection.Span) bool {
	seen := map[string]bool{}
	for at := sp; at != nil && at.ParentID != ""; at = f.Span(at.TraceID, at.ParentID) {
		if seen[at.ID] {
			return true
		}
		seen[at.ID] = true
	}
	return false
}
