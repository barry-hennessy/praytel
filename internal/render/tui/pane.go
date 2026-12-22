package tui

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/render/stream"
	"github.com/barry-hennessy/praytel/internal/stage"
	"github.com/barry-hennessy/praytel/internal/table"
	"github.com/barry-hennessy/praytel/internal/view"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Pane kinds.
const (
	PaneTree     = "tree"
	PaneGraph    = "graph"
	PaneStream   = "stream"
	PaneTable    = "table"
	PaneSnapshot = "snapshot"
	PaneChecks   = "checks"
)

// Pane is one pane of the TUI: an output of the plan with a TUI sink, or
// what a pane program makes. The TUI shows its panes as tabs, in order;
// ctrl+g moves to the next.
type Pane struct {
	Name   string
	Kind   string
	Stages []stage.Stage
	// View is the view of a table or a snapshot.
	View plan.View
	// Checks are the statements of a pane of checks.
	Checks []plan.Check
	// Program is the Starlark text that makes the pane's stages and view, or
	// its checks.
	Program string
}

// DefaultPanes are the panes of --tui: the tree, then the graph.
func DefaultPanes() []Pane {
	return []Pane{
		{Name: PaneTree, Kind: PaneTree, Program: "tree()"},
		{Name: PaneGraph, Kind: PaneGraph, Program: "graph()"},
	}
}

// NewPane is the pane that shows o. Its name is that of o's sink, or else of
// its view.
func NewPane(o plan.Output) (Pane, error) {
	stages, err := stage.BuildAll(o.Stages)
	if err != nil {
		return Pane{}, err
	}
	p := Pane{Name: o.Sink.Pane, Stages: stages, View: o.View}
	if p.Name == "" {
		p.Name = o.View.Kind
	}
	switch o.View.Kind {
	case plan.ViewTree:
		p.Kind = PaneTree
	case plan.ViewGraph:
		p.Kind = PaneGraph
	case plan.ViewStream:
		p.Kind = PaneStream
	case plan.ViewTable:
		p.Kind = PaneTable
	case plan.ViewSnapshot:
		p.Kind = PaneSnapshot
	default:
		return Pane{}, fmt.Errorf("view %q cannot be a TUI pane", o.View.Kind)
	}
	p.Program = starlark.FormatOutput(o)
	return p, nil
}

// programPane is the pane called name that shows what prog makes.
func programPane(name string, prog *starlark.Program) (Pane, error) {
	if prog.Outputs[0].View.Kind != plan.ViewCheck {
		p, err := NewPane(prog.Outputs[0])
		p.Name, p.Program = name, prog.Text
		return p, err
	}
	p := Pane{Name: name, Kind: PaneChecks, Program: prog.Text}
	for _, o := range prog.Outputs {
		p.Checks = append(p.Checks, *o.View.Check)
	}
	return p, nil
}

// paneRev names what a pane shows: rev changes with its program.
type paneRev struct{ id, rev int }

// paneState is a pane and what it has made so far.
type paneState struct {
	Pane
	paneRev
	// prog is the program as it ran here, or nil for a pane of the plan. Its
	// names can be used in a search.
	prog *starlark.Program
	// lens is the forest through the pane's stages, made on first use.
	lens projection.Reader

	// saved is the program when the pane opened or was last written, to
	// file, which then held wrote.
	saved, file, wrote string

	// stream makes the lines of a stream pane, one event at a time.
	stream *stream.View
	lines  []string
	// document makes a table or a snapshot from the lens.
	document view.View

	// checks are the checks of the pane. judged counts how often they judged
	// traces; report is their report, made when judged was reportOf.
	checks   []*check.View
	judged   int
	report   []string
	reportOf int
}

func viewOf(kind string) viewMode {
	switch kind {
	case PaneTree:
		return viewTree
	case PaneGraph:
		return viewGraph
	default:
		return viewLines
	}
}

// startPane makes the state of a pane that starts now: what it would have
// made if it had been there from the start of the run, as far as the forest
// can tell.
func (m Model) startPane(p Pane, key paneRev) (*paneState, error) {
	st := &paneState{Pane: p, paneRev: key, reportOf: -1, saved: p.Program}
	switch p.Kind {
	case PaneStream:
		st.stream = stream.NewView(slog.New(slog.DiscardHandler), false, nil)
		m.replayStream(st)
	case PaneTable:
		v, err := table.New(p.View.Select, p.View.Columns, false)
		if err != nil {
			return nil, err
		}
		st.document = v
	case PaneSnapshot:
		st.document = NewSnapshotView(SnapshotOptions{
			Tree:  slices.Contains(p.View.Sections, plan.SectionTree),
			Graph: slices.Contains(p.View.Sections, plan.SectionGraph),
			Logs:  p.View.Logs,
		})
	case PaneChecks:
		for _, c := range p.Checks {
			v, err := check.New(c, check.Text)
			if err != nil {
				return nil, err
			}
			// What the run lost before now: the check cannot have judged it.
			for id := range m.evicted {
				v.Observe(domain.ForestEvicted{TraceID: id}, m.forest)
			}
			if m.shed {
				v.Observe(domain.ForestShed{}, m.forest)
			}
			if m.drained {
				v.Observe(domain.DrainComplete{}, m.forest)
			}
			st.checks = append(st.checks, v)
		}
		if !m.final {
			var settled []string
			for id := range m.forest.TraceIDs() {
				if m.forest.State(id) != projection.Live {
					settled = append(settled, id)
				}
			}
			st.judge(m.forest, settled)
		}
	}
	return st, nil
}

// replayStream gives a stream pane the lines of the logs that came before
// it, in the order they came. A log that got its span late has one line,
// with the span; a pane that was there has a line without it too.
func (m Model) replayStream(st *paneState) {
	for _, l := range slices.SortedFunc(m.forest.Logs(), func(a, b *logView) int { return a.Order - b.Order }) {
		ev := domain.LogReceived{
			ID: l.ID, TraceID: l.TraceID, SpanID: l.SpanID, Body: l.Body, Source: l.Source,
			SeverityNumber: l.SeverityNumber, SeverityText: l.SeverityText, Attributes: l.Attributes,
		}
		if sp := m.forest.Span(l.TraceID, l.SpanID); sp != nil {
			ev.SpanName, ev.Synthetic = sp.Name, sp.Synthetic
		}
		st.observe(ev)
	}
}

// observe passes an event to a stream pane.
func (p *paneState) observe(ev domain.Event) {
	stage.Chain(p.Stages, ev, func(ev domain.Event) {
		p.stream.Observe(ev, nil)
	})
	p.lines = append(p.lines, p.stream.Render(nil, view.Viewport{})...)
}

// judge has the checks of the pane judge traces that settled.
func (p *paneState) judge(f *projection.Forest, ids []string) {
	if len(ids) == 0 || len(p.checks) == 0 {
		return
	}
	for _, id := range ids {
		r := projection.OneTrace(f, id)
		for _, c := range p.checks {
			c.Render(r, view.Viewport{})
		}
	}
	p.judged++
}

// settle has the panes of checks judge the traces that settled since the
// last tick. Without such a pane there is nothing to do.
func (m *Model) settle() {
	if m.final || !slices.ContainsFunc(m.panes, func(p *paneState) bool { return len(p.checks) > 0 }) {
		return
	}
	m.forest.SetNow(m.now)
	ids := m.forest.Settle(m.settleAfter)
	for _, p := range m.panes {
		p.judge(m.forest, ids)
	}
}

// finish makes the run final: its events have ended.
func (m *Model) finish() {
	m.done, m.final = true, true
	m.forest.Finalize()
	for _, p := range m.panes {
		p.judged++ // the last report is over the whole run
	}
}

// paneLines are the lines of the pane on show, if it is made of lines.
func (m Model) paneLines() []string {
	if m.pane >= len(m.panes) {
		return nil
	}
	p := m.panes[m.pane]
	switch p.Kind {
	case PaneTable:
		return m.cache.lines.get(m, func() []string { return tableLines(p.document.Render(m.reader(), view.Viewport{})) })
	case PaneSnapshot:
		return m.cache.lines.get(m, func() []string { return p.document.Render(m.reader(), view.Viewport{}) })
	case PaneChecks:
		if p.reportOf != p.judged {
			p.report, p.reportOf = m.checkLines(p), p.judged
		}
		return p.report
	}
	return p.lines
}

// checkLines is the report of a pane of checks: each check with its outcome
// first, then why.
func (m Model) checkLines(p *paneState) []string {
	var out []string
	for i, c := range p.checks {
		var lines []string
		if m.final {
			lines = c.Finish(m.forest)
		} else {
			lines = c.Interim(m.forest)
		}
		style := warnStyle
		switch c.Outcome() {
		case check.Pass:
			style = okStyle
		case check.Fail:
			style = errorStyle
		}
		out = append(out, style.Render(strings.ToUpper(string(c.Outcome())))+" "+clean(p.Checks[i].Name))
		for _, l := range lines[1:] {
			out = append(out, clean(l))
		}
	}
	return out
}

var warnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))

// tableLines sets the cells of a table, which have tabs between them, in
// columns.
func tableLines(rows []string) []string {
	const gap = 2
	var widths []int
	cells := make([][]string, len(rows))
	for i, row := range rows {
		cells[i] = strings.Split(row, "\t")
		for j := range cells[i] {
			cells[i][j] = clean(cells[i][j])
			if j == len(widths) {
				widths = append(widths, 0)
			}
			widths[j] = max(widths[j], ansi.StringWidth(cells[i][j]))
		}
	}
	out := make([]string, len(rows))
	for i, row := range cells {
		var b strings.Builder
		for j, c := range row {
			b.WriteString(c)
			if j < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[j]-ansi.StringWidth(c)+gap))
			}
		}
		out[i] = b.String()
		if i == 0 {
			out[i] = lipgloss.NewStyle().Bold(true).Render(out[i])
		}
	}
	return out
}

// current is the pane on show.
func (m Model) current() *paneState { return m.panes[m.pane] }

// paneKey names what the pane on show shows.
func (m Model) paneKey() paneRev {
	if m.pane < len(m.panes) {
		return m.panes[m.pane].paneRev
	}
	return paneRev{}
}

// show goes to the pane at index i, which can be one past either end.
func (m *Model) show(i int) {
	if len(m.panes) == 0 {
		return
	}
	m.pane = (i + len(m.panes)) % len(m.panes)
	m.view = viewOf(m.current().Kind)
	m.scroll, m.hscroll = 0, 0
}

// newPane puts a copy of the pane on show after it, and goes there.
func (m *Model) newPane() error {
	p := m.current()
	cp := p.Pane
	cp.Name = m.freeName(cp.Name)
	m.nextPane++
	st, err := m.startPane(cp, paneRev{id: m.nextPane})
	if err != nil {
		return err
	}
	st.prog = p.prog
	m.panes = slices.Insert(slices.Clone(m.panes), m.pane+1, st)
	m.show(m.pane + 1)
	return nil
}

// freeName is name with the first number from 2 that gives a name no pane
// has. A number that name has already goes.
func (m Model) freeName(name string) string {
	base := name
	if i := strings.LastIndexByte(name, ' '); i > 0 {
		if _, err := strconv.ParseUint(name[i+1:], 10, 64); err == nil {
			base = name[:i]
		}
	}
	for n := 2; ; n++ {
		name := fmt.Sprintf("%s %d", base, n)
		if !slices.ContainsFunc(m.panes, func(p *paneState) bool { return p.Name == name }) {
			return name
		}
	}
}

// closePane closes the pane on show and goes to the one that takes its
// place.
func (m *Model) closePane() {
	if len(m.panes) == 1 {
		m.note = "the last pane cannot be closed"
		return
	}
	m.panes = slices.Delete(slices.Clone(m.panes), m.pane, m.pane+1)
	m.show(min(m.pane, len(m.panes)-1))
}

// setProgram makes the pane with this id show what prog makes. The pane may
// be gone.
func (m *Model) setProgram(id int, prog *starlark.Program) error {
	i := slices.IndexFunc(m.panes, func(p *paneState) bool { return p.id == id })
	if i < 0 {
		return nil
	}
	old := m.panes[i]
	pane, err := programPane(old.Name, prog)
	if err != nil {
		return err
	}
	st, err := m.startPane(pane, paneRev{id: id, rev: old.rev + 1})
	if err != nil {
		return err
	}
	st.prog, st.saved, st.file, st.wrote = prog, old.saved, old.file, old.wrote
	m.panes = slices.Clone(m.panes)
	m.panes[i] = st
	if i == m.pane {
		m.view = viewOf(st.Kind)
		if old.Program != st.Program {
			m.scroll, m.hscroll = 0, 0
		}
	}
	return nil
}

// defaultSettleAfter is how long a trace is quiet before checks judge it,
// unless WithSettleAfter says.
const defaultSettleAfter = 500 * time.Millisecond

// WithSettleAfter is m with panes of checks that judge a trace once it has
// been quiet for d.
func (m Model) WithSettleAfter(d time.Duration) Model {
	if d > 0 {
		m.settleAfter = d
	}
	return m
}
