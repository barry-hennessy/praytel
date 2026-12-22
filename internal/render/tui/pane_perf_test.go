package tui

import (
	"fmt"
	"testing"
	"time"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	tea "github.com/charmbracelet/bubbletea"
)

// linePanes are the panes of BenchmarkPaneNewData: those that a program can
// make and that show lines. The spans of largeModel have no status, so no
// span is in error. The first check passes. The second fails in one trace
// and the third in every trace: each has to say what came close, each time
// it reports.
var linePanes = []struct {
	name string
	pane Pane
	want check.Outcome
}{
	{"table", Pane{Kind: PaneTable, View: plan.View{Select: `span(name = "op0")`, Columns: []string{"name", "duration"}}}, ""},
	{"snapshot", Pane{Kind: PaneSnapshot, View: plan.View{Sections: []string{plan.SectionTree}}}, ""},
	{"checks-pass", Pane{Kind: PaneChecks, Checks: []plan.Check{
		{Kind: plan.CheckNever, Name: "c", Select: `span(name = "op0", status = "error")`},
	}}, check.Incomplete},
	{"checks-fail-one", Pane{Kind: PaneChecks, Checks: []plan.Check{
		{Kind: plan.CheckEvery, Name: "c", Anchor: `span(name = "op0", trace_id = "trace-0000")`, Select: `span(name = "op1", status = "error")`},
	}}, check.Fail},
	{"checks-fail-all", Pane{Kind: PaneChecks, Checks: []plan.Check{
		{Kind: plan.CheckEvery, Name: "c", Anchor: `span(name = "op0")`, Select: `span(name = "op1", status = "error")`},
	}}, check.Fail},
}

// BenchmarkPaneNewData is BenchmarkTreeNewData for the panes of lines: a log
// line arrives, a second passes, so that its trace settles and the checks
// judge it again, and the pane is redrawn.
func BenchmarkPaneNewData(b *testing.B) {
	for _, p := range linePanes {
		for _, traces := range unlessShort(25, 100, 400) {
			b.Run(fmt.Sprintf("pane=%s/traces=%d", p.name, traces), func(b *testing.B) {
				p.pane.Name = "pane"
				var tm tea.Model = largeModel(b, traces, 50, 40, true).WithPanes([]Pane{p.pane})
				now := tm.(Model).now
				n := 0
				for b.Loop() {
					n++
					m := tm.(Model)
					m.apply(domain.LogReceived{ID: fmt.Sprintf("new-%d", n), TraceID: "trace-0000", SpanID: "s0000", Body: "handled request ok"})
					now = now.Add(time.Second)
					tm, _ = m.Update(tickMsg(now))
					_ = tm.View()
				}
				m := tm.(Model)
				if len(m.panes) != 1 {
					b.Fatal(m.note)
				}
				if cs := m.current().checks; len(cs) > 0 && cs[0].Outcome() != p.want {
					b.Fatal(cs[0].Outcome())
				}
			})
		}
	}
}

// BenchmarkOpenStreamPane is a stream pane that opens late in a run: it
// makes the lines of all the logs that came before it.
func BenchmarkOpenStreamPane(b *testing.B) {
	for _, traces := range unlessShort(25, 100, 400) {
		m := largeModel(b, traces, 50, 40, true)
		b.Run(fmt.Sprintf("traces=%d", traces), func(b *testing.B) {
			for b.Loop() {
				if len(m.WithPanes([]Pane{{Name: "logs", Kind: PaneStream}}).panes) != 1 {
					b.Fatal("no pane")
				}
			}
		})
	}
}

// BenchmarkEditorKey is a key typed into the editor of a pane's program and
// the redraw it causes. A character and its removal take turns, so the text
// does not grow.
func BenchmarkEditorKey(b *testing.B) {
	m := largeModel(b, 100, 50, 40, true)
	m.openEditor()
	m.editor.area.SetValue("tree(where = span(name = \"op0\"),\n     attrs = [\"k\"])")
	m.sizeEditor()
	var tm tea.Model = m
	keys := []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune{'x'}}, {Type: tea.KeyBackspace}}
	n := 0
	for b.Loop() {
		tm, _ = tm.Update(keys[n%2])
		_ = tm.View()
		n++
	}
	if tm.(Model).editor == nil {
		b.Fatal("the editor closed")
	}
}
