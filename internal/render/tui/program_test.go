package tui

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/check"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/stage"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// send updates m with msg and then with what the commands of m give.
func send(m Model, msg tea.Msg) Model {
	next, cmd := m.Update(msg)
	m = next.(Model)
	if _, ok := msg.(tickMsg); ok {
		return m // its command waits for the next tick
	}
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range msg {
				run(c)
			}
		case programMsg, graphLaidOutMsg:
			m = send(m, msg)
		}
	}
	run(cmd)
	return m
}

var namedKeys = map[string]tea.KeyMsg{
	"enter":     {Type: tea.KeyEnter},
	"alt+enter": {Type: tea.KeyEnter, Alt: true},
	"ctrl+j":    {Type: tea.KeyCtrlJ},
	"ctrl+w":    {Type: tea.KeyCtrlW},
	"ctrl+g":    {Type: tea.KeyCtrlG},
	"ctrl+u":    {Type: tea.KeyCtrlU},
	"esc":       {Type: tea.KeyEsc},
	"up":        {Type: tea.KeyUp},
	"backspace": {Type: tea.KeyBackspace},
}

// press presses keys: those of namedKeys by name, and any other text as it
// is typed.
func press(m Model, keys ...string) Model {
	for _, k := range keys {
		if msg, ok := namedKeys[k]; ok {
			m = send(m, msg)
			continue
		}
		for _, r := range k {
			msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
			if r == ' ' {
				msg.Type = tea.KeySpace
			}
			m = send(m, msg)
		}
	}
	return m
}

// program runs text as the program of the pane on show.
func program(m Model, text string) Model {
	m = press(m, ":")
	m.editor.area.SetValue(text)
	return press(m, "enter")
}

func screen(m Model) string { return ansi.Strip(m.View()) }

func wantScreen(t *testing.T, m Model, want ...string) {
	t.Helper()
	for _, w := range want {
		if s := screen(m); !strings.Contains(s, w) {
			t.Fatalf("no %q:\n%s", w, s)
		}
	}
}

func (m Model) paneNames() []string {
	var out []string
	for _, p := range m.panes {
		out = append(out, p.Name)
	}
	return out
}

// Each row of the table of pane programs in design/STARLARK-QUERIES.md.
func TestWhatAProgramShows(t *testing.T) {
	t.Run("a view", func(t *testing.T) {
		m := program(queryModel(), `table(span(component = "api"), columns = ["name", "status"])`)
		wantScreen(t, m, "name         status", "checkout     unset", "healthcheck  unset")
		if m.editor != nil || strings.Contains(screen(m), "insert") {
			t.Fatalf("screen:\n%s", screen(m))
		}
	})
	t.Run("stages and a view", func(t *testing.T) {
		m := program(queryModel(), `where(path(span(status = "error"))) | tree()`)
		wantScreen(t, m, "checkout", "insert")
		if strings.Contains(screen(m), "healthcheck") {
			t.Fatalf("screen:\n%s", screen(m))
		}
	})
	t.Run("the graph, a stream and a snapshot", func(t *testing.T) {
		m := queryModel()
		m.apply(domain.LogReceived{ID: "l", TraceID: "t1", SpanID: "b", SpanName: "insert", Body: "too slow", Source: domain.SourceStdout})
		wantScreen(t, program(m, "graph()"), "api", "db", "▶")
		wantScreen(t, program(m, "stream()"), "stdout insert t1 b too slow")
		wantScreen(t, program(m, `no_attrs() | snapshot("tree")`), "## tree", "api.checkout")
	})
	t.Run("checks", func(t *testing.T) {
		m := program(queryModel(), "never(span(status = \"error\"))\nsome(span(name = \"refund\"))\nsome(span(name = \"insert\"), name = \"inserts\")")
		wantScreen(t, m, `INCOMPLETE never(span(status = "error"))`, `INCOMPLETE some(span(name = "refund"))`, "INCOMPLETE inserts")
		for _, id := range []string{"a", "b"} {
			m.apply(domain.SpanClosed{TraceID: "t1", SpanID: id})
		}
		m.apply(domain.SpanClosed{TraceID: "t2", SpanID: "c"})
		m.apply(domain.DrainComplete{})
		m = send(m, eventMsg{})
		wantScreen(t, m, `FAIL never(span(status = "error"))`, "insert (b)", `FAIL some(span(name = "refund"))`, "PASS inserts")
	})
	for name, c := range map[string]struct{ program, want string }{
		"a selection":             {`span(service = "payments")`, `1:1: a selection is not a view: type it after / to filter, or write where(span(service = "payments")) | tree()`},
		"output":                  {`output(tree() | final | stdout)`, "1:7: output(...) is for files: a pane shows one output"},
		"another value":           {"x = 1\n42", "2:1: the value is an int: a pane shows a view, such as tree(), or checks, such as never(...)"},
		"a matcher":               {`contains("x")`, "1:1: the value is a matcher"},
		"stages without view":     {"no_attrs()", "1:1: no_attrs() has no view: add one, such as | tree()"},
		"a trigger and a sink":    {"tree() | final | stdout", "1:1: the pane gives the trigger and the sink: leave out final | stdout"},
		"a view and checks":       {"never(span())\ntree()", "2:1: a pane shows one view or checks, not both"},
		"nothing":                 {"x = tree()", "1:1: the program shows nothing"},
		"no program":              {"  ", "the program is empty"},
		"a syntax error":          {"tree(]", "1:6: got ']'"},
		"an unknown name":         {"trees()", "1:1: undefined: trees"},
		"a structure on a stream": {`where(span() >> span()) | stream()`, "1:1: stage where: the stream can only keep logs"},
	} {
		t.Run("an error: "+name, func(t *testing.T) {
			m := program(queryModel(), c.program)
			if m.editor == nil {
				t.Fatalf("the editor closed:\n%s", screen(m))
			}
			if !strings.HasPrefix(m.editor.err, c.want) {
				t.Fatalf("error %q, want %q", m.editor.err, c.want)
			}
			if p := m.current(); p.Program != "tree()" || p.Kind != PaneTree {
				t.Fatalf("the pane changed to %q", p.Program)
			}
			flat := strings.Join(strings.Fields(screen(m)), " ")
			if !strings.Contains(flat, strings.Join(strings.Fields(c.want), " ")) || !strings.Contains(flat, "healthcheck") {
				t.Fatalf("no error in the footer, or no pane:\n%s", screen(m))
			}
		})
	}
}

func TestAProgramThatRunsAgain(t *testing.T) {
	const slow = `where(span(component = "api")) | tree()`
	m := program(queryModel(), slow)
	once := screen(m)
	m = press(m, ":", "enter")
	if screen(m) != once || len(m.panes) != 2 {
		t.Fatalf("%d panes, once:\n%s\nagain:\n%s", len(m.panes), once, screen(m))
	}
	// Changed, and changed back.
	m = program(m, "graph()")
	if screen(m) == once {
		t.Fatal("the change does not show")
	}
	m = program(m, slow)
	if screen(m) != once {
		t.Fatalf("before:\n%s\nafter:\n%s", once, screen(m))
	}
}

func TestNamesInPrograms(t *testing.T) {
	m := program(queryModel(), "bad = span(status = \"error\")\nwhere(bad) | tree()")
	if m.editor != nil || strings.Contains(screen(m), "checkout") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	t.Run("a second assignment is an error", func(t *testing.T) {
		m := program(m, "bad = span()\nbad = log()\nwhere(bad) | tree()")
		if m.editor == nil || !strings.HasPrefix(m.editor.err, "2:1: cannot reassign global bad") {
			t.Fatalf("editor %+v", m.editor)
		}
	})
	t.Run("a search can use them", func(t *testing.T) {
		m := program(m, "bad = span(status = \"error\")\ndef db(s):\n    return s & span(component = \"db\")\ntree()")
		m = press(m, "/db(bad)")
		wantScreen(t, m, "insert", "checkout")
		if strings.Contains(screen(m), "healthcheck") {
			t.Fatalf("screen:\n%s", screen(m))
		}
	})
	t.Run("another pane cannot", func(t *testing.T) {
		m := press(m, "ctrl+g", ":")
		m.editor.area.SetValue("where(bad) | tree()")
		m = press(m, "enter")
		if m.editor == nil || !strings.HasPrefix(m.editor.err, "1:7: undefined: bad") {
			t.Fatalf("editor %+v", m.editor)
		}
		m = press(m, "esc", "/bad")
		wantScreen(t, m, "1:1: undefined: bad")
	})
}

func TestBooleansInPrograms(t *testing.T) {
	const want = "is used as a boolean: and, or, not and if do not work on it; use &, | and ~"
	m := program(queryModel(), "a = span()\nb = log()\nwhere(a and b) | tree()")
	if m.editor == nil || !strings.HasPrefix(m.editor.err, "3:7: the selection span() "+want) {
		t.Fatalf("editor %+v", m.editor)
	}
	m = press(m, "esc", "/span() and log()")
	if _, err, _ := m.structuredQuery(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("search: %v", err)
	}
	m = program(queryModel(), "deep = True and not False\ntree() if deep or False else graph()")
	if m.editor != nil {
		t.Fatalf("editor %+v", m.editor)
	}
}

func TestEditorKeys(t *testing.T) {
	open := func() Model { return press(queryModel(), ":", "ctrl+u") }
	t.Run("it has the program and one line", func(t *testing.T) {
		m := press(queryModel(), ":")
		wantScreen(t, m, ": tree()", "tree 1/2 • enter run")
		if h := m.panelHeight(); h != 3 {
			t.Fatalf("the footer has %d lines", h)
		}
	})
	t.Run("enter goes on in an open bracket", func(t *testing.T) {
		m := press(open(), "table(", "enter", `span(name = "insert"),`, "enter", `columns = ["name"]`, "enter", ")")
		if got, want := m.editor.area.Value(), "table(\n    span(name = \"insert\"),\n    columns = [\"name\"]\n    )"; got != want {
			t.Fatalf("got\n%s\nwant\n%s", got, want)
		}
		// All of its lines show, and the screen keeps its height.
		wantScreen(t, m, ": table(", `span(name = "insert"),`, `columns = ["name"]`, "    )")
		if got := strings.Count(m.View(), "\n") + 1; got != m.height {
			t.Fatalf("%d lines on a screen of %d", got, m.height)
		}
		m = press(m, "enter")
		if m.editor != nil {
			t.Fatalf("editor %+v", m.editor)
		}
		wantScreen(t, m, "name", "insert")
	})
	t.Run("alt+enter and ctrl+j always add a line", func(t *testing.T) {
		for _, k := range []string{"alt+enter", "ctrl+j"} {
			m := press(open(), "x = 1", k, "tree()")
			if got := m.editor.area.Value(); got != "x = 1\ntree()" {
				t.Fatalf("%s: %q", k, got)
			}
			if m = press(m, "enter"); m.editor != nil || m.current().Program != "x = 1\ntree()" {
				t.Fatalf("%s: %q", k, m.current().Program)
			}
		}
	})
	t.Run("esc keeps the program", func(t *testing.T) {
		m := press(open(), "graph()", "esc")
		if m.editor != nil || m.current().Program != "tree()" || m.query != "" {
			t.Fatalf("program %q, search %q", m.current().Program, m.query)
		}
	})
	t.Run("a colon in a search is a character", func(t *testing.T) {
		if m := press(queryModel(), "a: b"); m.editor != nil || m.query != "a: b" {
			t.Fatalf("search %q", m.query)
		}
	})
	t.Run("keys that come together", func(t *testing.T) {
		m := send(press(queryModel(), "ctrl+w"), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("nx")})
		if len(m.panes) != 3 || m.editor == nil || m.editor.area.Value() != "tree()x" || m.query != "" {
			t.Fatalf("%d panes, search %q", len(m.panes), m.query)
		}
		m = send(queryModel(), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(":x")})
		if m.editor == nil || m.editor.area.Value() != "tree()x" {
			t.Fatalf("editor %+v", m.editor)
		}
	})
	t.Run("a long program fits the screen", func(t *testing.T) {
		m := open()
		m.editor.area.SetValue("tree()" + strings.Repeat("\n# more", 60))
		m = press(m, "x")
		if got := strings.Count(m.View(), "\n") + 1; got != m.height {
			t.Fatalf("%d lines on a screen of %d", got, m.height)
		}
	})
}

func TestPaneCommands(t *testing.T) {
	m := program(queryModel(), "x = 1\ntree()")
	m = press(m, "ctrl+w", "n")
	if got := m.paneNames(); !slices.Equal(got, []string{"tree", "tree 2", "graph"}) || m.pane != 1 {
		t.Fatalf("panes %q, on %d", got, m.pane)
	}
	if m.editor == nil || m.editor.area.Value() != "x = 1\ntree()" || m.current().Program != "x = 1\ntree()" {
		t.Fatalf("editor %+v", m.editor)
	}
	// A change to the copy leaves the first pane as it was.
	m = press(m, "esc")
	m = program(m, "graph()")
	if m.panes[0].Program != "x = 1\ntree()" || m.panes[1].Kind != PaneGraph {
		t.Fatalf("programs %q and %q", m.panes[0].Program, m.panes[1].Program)
	}
	m = press(m, "ctrl+w", "n", "esc")
	if got := m.paneNames(); !slices.Equal(got, []string{"tree", "tree 2", "tree 3", "graph"}) {
		t.Fatalf("panes %q", got)
	}
	for _, step := range []struct {
		key  string
		want int
	}{{"w", 3}, {"w", 0}, {"p", 3}, {"p", 2}} {
		if m = press(m, "ctrl+w", step.key); m.pane != step.want {
			t.Fatalf("ctrl+w %s goes to %d, want %d", step.key, m.pane, step.want)
		}
	}
	// Another key does nothing, and is not a search.
	before := screen(m)
	if m = press(m, "ctrl+w", "x"); screen(m) != before || m.query != "" {
		t.Fatalf("search %q, before:\n%s\nafter:\n%s", m.query, before, screen(m))
	}
	if m = press(m, "x"); m.query != "x" {
		t.Fatalf("search %q", m.query)
	}
	m = press(m, "esc")
	for range 6 {
		m = press(m, "ctrl+w", "c")
	}
	if len(m.panes) != 1 || m.panes[0].Name != "tree" {
		t.Fatalf("panes %q", m.paneNames())
	}
	wantScreen(t, m, "the last pane cannot be closed", "checkout")
}

// A program that does not end stops at the step cap. Until then the TUI goes
// on, and the user can give up waiting.
func TestAProgramThatDoesNotEnd(t *testing.T) {
	m := press(queryModel(), ":")
	m.editor.area.SetValue("while True: pass")
	started := time.Now()
	next, cmd := m.Update(namedKeys["enter"])
	m = next.(Model)
	if took := time.Since(started); took > 100*time.Millisecond {
		t.Fatalf("enter took %s", took)
	}
	wantScreen(t, m, "running…", "checkout")
	msg := cmd()
	if closed := send(press(m, "esc"), msg); closed.editor != nil || closed.current().Program != "tree()" {
		t.Fatalf("a result nobody waits for changed %q", closed.current().Program)
	}
	// The editor is shared by the copies of m: open it again.
	m = press(m, ":")
	m.editor.run = msg.(programMsg).run
	m = send(m, msg)
	wantScreen(t, m, "1:1: Starlark computation cancelled: too many steps")
}

// aSearchOfAPane is a pane, a selection typed in its search, and a run.
type aSearchOfAPane struct {
	run    proptest.Run
	stages string
	sel    query.Expr
}

func anySearchOfAPane(t *rapid.T) aSearchOfAPane {
	return aSearchOfAPane{
		run: proptest.AnyRun(t),
		stages: rapid.SampledFrom([]string{"", "no_attrs() | ", `where(span(status = "error") | span(component = "api")) | `,
			`where(within(span(name = "GET"))) | `}).Draw(t, "stages"),
		sel: rapid.SampledFrom([]func(query.Expr) query.Expr{
			func(e query.Expr) query.Expr { return e },
			func(e query.Expr) query.Expr { return query.Path{X: e} },
			func(e query.Expr) query.Expr { return query.Within{X: e} },
		}).Draw(t, "lens")(proptest.AnyQuery(t)),
	}
}

func shownSpans(r projection.Reader) []projection.Span {
	var out []projection.Span
	for sp := range r.Spans() {
		out = append(out, *sp)
	}
	slices.SortFunc(out, func(a, b projection.Span) int { return a.Order - b.Order })
	return out
}

// "A selection s typed in / shows the same spans as where(path(s)) after the
// stages of the pane, on random forests."
func TestPropASearchIsWherePathAfterThePane(t *testing.T) {
	proptest.Check(t, anySearchOfAPane, func(t *rapid.T, g aSearchOfAPane) {
		m := NewModel(nil, nil)
		m.forest = g.run.Forest()
		m = program(m, g.stages+"tree()")
		if m.editor != nil {
			t.Fatalf("%s: %s", g.stages, m.editor.err)
		}
		m = press(m, "/"+selection.Format(g.sel))
		if _, err, ok := m.structuredQuery(); err != nil || !ok {
			t.Skip(err)
		}
		want := shownSpans(stage.Where(query.Path{X: g.sel}).Lens(stage.LensAll(m.current().Stages, m.forest)))
		if got := shownSpans(m.reader()); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s/%s shows\n%+v\nwant\n%+v\nevents:\n%s", g.stages, selection.Format(g.sel), got, want, g.run)
		}
	})
}

// aPaneOfChecks is checks in a pane that opens at some point in a run.
type aPaneOfChecks struct {
	run      proptest.Run
	programs []string
	openAt   int
	tickAt   []bool
}

func anyPaneOfChecks(t *rapid.T) aPaneOfChecks {
	g := aPaneOfChecks{run: proptest.AnyRun(t)}
	for range rapid.IntRange(1, 3).Draw(t, "checks") {
		sel := selection.Format(proptest.AnyQuery(t))
		g.programs = append(g.programs, rapid.SampledFrom([]string{
			"never(" + sel + ")", "some(" + sel + ")", "exactly(1, " + sel + ")", "at_most(2, " + sel + ")",
			"every(span(component = \"api\"), has = " + sel + ")",
		}).Draw(t, "check"))
	}
	g.openAt = rapid.IntRange(0, len(g.run.Events)).Draw(t, "open at")
	g.tickAt = rapid.SliceOfN(rapid.Bool(), len(g.run.Events), len(g.run.Events)).Draw(t, "ticks")
	return g
}

// "A pane of checks gives the same verdicts as the same checks in -e at the
// end of the run", whenever the pane opened and whatever it judged on the
// way.
func TestPropAPaneOfChecksAgreesWithExecute(t *testing.T) {
	proptest.Check(t, anyPaneOfChecks, func(t *rapid.T, g aPaneOfChecks) {
		m := NewModel(nil, nil).WithSettleAfter(time.Nanosecond)
		text := strings.Join(g.programs, "\n")
		open := func() {
			if m = program(m, text); m.editor != nil {
				t.Fatalf("%s: %s", text, m.editor.err)
			}
		}
		now := proptest.T0
		for i, ev := range g.run.Events {
			if i == g.openAt {
				open()
			}
			m.apply(ev)
			now = now.Add(time.Second)
			if g.tickAt[i] {
				m = send(m, tickMsg(now))
				m.View()
			}
		}
		if g.openAt == len(g.run.Events) {
			open()
		}
		m = send(m, eventMsg{})
		m.View()

		for i, spec := range m.current().Checks {
			v, err := check.New(spec, check.Text)
			if err != nil {
				t.Fatal(err)
			}
			f := projection.New()
			for _, ev := range g.run.Events {
				f.Apply(ev)
				v.Observe(ev, f)
			}
			f.Finalize()
			lines := v.Finish(f)
			got := m.current().checks[i]
			if got.Outcome() != v.Outcome() || !slices.Equal(got.Finish(m.forest), lines) {
				t.Fatalf("%s: the pane says %s, --execute %s\n%s\nevents:\n%s", spec.Name, got.Outcome(), v.Outcome(), strings.Join(lines, "\n"), g.run)
			}
		}
	})
}

// "A pane of checks does not evaluate on a tick with no settled or changed
// trace."
func TestChecksJudgeWhenATraceSettles(t *testing.T) {
	m := queryModel()
	m.apply(domain.SpanClosed{TraceID: "t2", SpanID: "c"})
	m = program(m, `never(span(name = "healthcheck"))`)
	now := m.now
	tickAfter := func(d time.Duration) {
		now = now.Add(d)
		m = send(m, tickMsg(now))
	}
	judged := func() int { return m.current().judged }
	if judged() != 0 {
		t.Fatalf("judged %d times before a trace settled", judged())
	}
	wantScreen(t, m, "INCOMPLETE never(", "the run goes on: 0 trace(s) judged")
	tickAfter(time.Second)
	if judged() != 1 {
		t.Fatalf("judged %d times when a trace settled", judged())
	}
	wantScreen(t, m, "FAIL never(", "healthcheck (c)")
	report := &m.current().report[0]
	for range 5 {
		tickAfter(time.Second)
		m.View()
	}
	if judged() != 1 || &m.current().report[0] != report {
		t.Fatalf("judged %d times with nothing new", judged())
	}
	m.apply(domain.LogReceived{ID: "late", TraceID: "t2", SpanID: "c", Body: "late"})
	tickAfter(100 * time.Millisecond)
	if judged() != 1 {
		t.Fatal("judged a trace that is not quiet")
	}
	tickAfter(time.Second)
	if judged() != 2 {
		t.Fatalf("judged %d times after a new revision", judged())
	}
}

// A pane of checks that opens after a trace was evicted knows that it did
// not see it.
func TestChecksKnowWhatTheRunLost(t *testing.T) {
	m := queryModel()
	m.apply(domain.ForestEvicted{TraceID: "t1"})
	m.apply(domain.SpanClosed{TraceID: "t2", SpanID: "c"})
	m.apply(domain.DrainComplete{})
	m = send(program(m, `never(span(name = "refund"))`), eventMsg{})
	wantScreen(t, m, "INCOMPLETE never(", "trace t1 revision 0: incomplete: evicted")
	m.apply(domain.ForestShed{})
	m = program(m, `never(span(name = "refund"), name = "again")`)
	wantScreen(t, m, "INCOMPLETE again", "incomplete run: shed")
}

// A stream pane that opens late has the lines of the logs before it.
func TestAStreamThatOpensLate(t *testing.T) {
	m := queryModel().WithPanes([]Pane{{Name: "logs", Kind: PaneStream, Program: "stream()"}})
	for i, id := range []string{"b", "a", "c", "a"} {
		trace := "t1"
		if id == "c" {
			trace = "t2"
		}
		m.apply(domain.LogReceived{ID: string(rune('0' + i)), TraceID: trace, SpanID: id, SpanName: m.forest.Span(trace, id).Name,
			Body: "line " + string(rune('0'+i)), Source: domain.SourceStderr})
	}
	lines := slices.Clone(m.paneLines())
	m = press(m, "ctrl+w", "n", "enter")
	if !slices.Equal(m.paneLines(), lines) || len(lines) != 4 {
		t.Fatalf("got %q, want %q", m.paneLines(), lines)
	}
	m.apply(domain.LogReceived{ID: "new", TraceID: "t1", SpanID: "a", SpanName: "checkout", Body: "new", Source: domain.SourceStderr})
	if got := m.paneLines(); len(got) != 5 || !strings.Contains(got[4], "new") {
		t.Fatalf("got %q", got)
	}
	m = program(m, `where(log(body = "line 2")) | stream()`)
	if got := m.paneLines(); len(got) != 1 {
		t.Fatalf("got %q", got)
	}
}

// Two panes with the same view do not show each other's cached frame, even
// one that was slow to make.
func TestPanesDoNotShareAFrame(t *testing.T) {
	m := program(queryModel(), `where(span(name = "insert")) | tree()`)
	m = press(m, "ctrl+g")
	m = program(m, `where(span(name = "healthcheck")) | tree()`)
	m.View()
	m.cache.tree.cost = time.Hour
	m = press(m, "ctrl+g")
	wantScreen(t, m, "insert")
}

// The panes of a plan have programs that make them.
func TestNewPane(t *testing.T) {
	for _, o := range []plan.Output{
		{View: plan.View{Kind: plan.ViewTable, Select: "span()", Columns: []string{"name"}}, Sink: plan.Sink{Pane: "t"}},
		{View: plan.View{Kind: plan.ViewSnapshot, Sections: []string{"tree"}}},
		{Stages: []plan.Stage{{Kind: plan.StageNoAttrs}}, View: plan.View{Kind: plan.ViewGraph}},
	} {
		p, err := NewPane(o)
		if err != nil {
			t.Fatal(err)
		}
		if p.Name == "" || p.Program == "" {
			t.Fatalf("pane %+v", p)
		}
		m := queryModel().WithPanes([]Pane{p})
		before := screen(m)
		if m = press(m, ":", "enter"); m.editor != nil || screen(m) != before {
			t.Fatalf("%s: before:\n%s\nafter:\n%s", p.Program, before, screen(m))
		}
	}
	if _, err := NewPane(plan.Output{View: plan.View{Kind: plan.ViewCheck}}); err == nil {
		t.Fatal("a check is a pane of a plan")
	}
}

// A pane of checks that opens after a trace settled judges it at once.
func TestChecksJudgeWhatSettledBefore(t *testing.T) {
	m := queryModel()
	m.apply(domain.SpanClosed{TraceID: "t2", SpanID: "c"})
	m = program(m, `never(span(name = "healthcheck"))`)
	m = send(m, tickMsg(m.now.Add(time.Second)))
	wantScreen(t, m, "FAIL never(")
	m = press(m, "ctrl+w", "n", "esc")
	wantScreen(t, m, "tree 2 2/3", "FAIL never(")
}

// An eviction shows in the report of a pane of checks when it happens.
func TestChecksShowAnEviction(t *testing.T) {
	m := program(queryModel(), `never(span(name = "refund"))`)
	m.View()
	m.apply(domain.ForestEvicted{TraceID: "t1"})
	wantScreen(t, m, "trace t1 revision 0: incomplete: evicted")
}

// What the pane showed before its program changed, or what another pane
// shows, is not on show in its place.
func TestAPaneShowsItsOwnProgram(t *testing.T) {
	m := queryModel()
	m.View()
	m = program(m, `where(span(name = "insert")) | tree()`)
	if s := screen(m); strings.Contains(s, "healthcheck") {
		t.Fatalf("the old program shows:\n%s", s)
	}
	m = press(m, "ctrl+g") // the graph
	wantScreen(t, m, "api", "db")
	m = press(m, "ctrl+w", "n")
	m.cache.graph.cost = time.Hour
	m.editor.area.SetValue(`where(span(component = "api")) | graph()`)
	next, cmd := m.Update(namedKeys["enter"])
	next, _ = next.(Model).Update(cmd())
	if s := screen(next.(Model)); strings.Contains(s, "db") {
		t.Fatalf("the graph of the other pane shows:\n%s", s)
	}
}

// A copy of a pane has its names, also in a search.
func TestACopyHasTheNames(t *testing.T) {
	m := program(queryModel(), "bad = span(name = \"insert\")\ntree()")
	m = press(m, "ctrl+w", "n", "esc", "/bad")
	wantScreen(t, m, "insert")
	if s := screen(m); strings.Contains(s, "undefined") || strings.Contains(s, "healthcheck") {
		t.Fatalf("screen:\n%s", s)
	}
}

// A change to the text while it runs drops the result.
func TestAChangeDropsTheRun(t *testing.T) {
	m := press(queryModel(), ":")
	m.editor.area.SetValue("graph()")
	next, cmd := m.Update(namedKeys["enter"])
	m = press(next.(Model), "#")
	m = send(m, cmd())
	if m.editor == nil || m.current().Kind != PaneTree {
		t.Fatalf("the old text ran: %q", m.current().Program)
	}
}
