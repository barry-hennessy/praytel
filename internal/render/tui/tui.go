package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/barry-hennessy/bones/observability"
	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/filter"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
	"github.com/barry-hennessy/praytel/internal/stage"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

type searchMode uint8

const (
	searchTraces searchMode = iota
	searchLogs
)

// viewMode is orthogonal to searchMode: it picks the full-screen display
// (tree vs. component graph), independent of which fuzzy search
// mode narrows it.
type viewMode uint8

const (
	viewTree viewMode = iota
	viewGraph
	// viewLines is a pane made of lines: a stream, a table, a snapshot or
	// checks.
	viewLines
)

// componentPalette is handed out, in order and then round again, to each
// component that calls another (see Model.colors). A component that calls
// nothing is drawn in neutralColor.
var componentPalette = []lipgloss.Color{
	lipgloss.Color("39"),
	lipgloss.Color("135"),
	lipgloss.Color("214"),
	lipgloss.Color("42"),
	lipgloss.Color("207"),
}

var neutralColor = lipgloss.Color("240")

// spanView and logView are the projection's spans and logs as this view
// reads them.
type (
	spanView = projection.Span
	logView  = projection.Log
)

// eventMsg carries every event that was waiting when the model last asked
// for one, so a burst costs one update and one redraw rather than one per
// event. ok is false once the stream has closed, after events.
type eventMsg struct {
	events []domain.Event
	ok     bool
}

// maxEventBatch caps one eventMsg, so a stream that never pauses still
// gets redrawn now and then.
const maxEventBatch = 4096

type tickMsg time.Time

// Model is the live trace-tree Bubble Tea model.
type Model struct {
	events <-chan domain.Event
	filt   *filter.Filter

	// forest holds the telemetry. Its Version tells cache whether what it
	// holds was built from what is here now.
	forest *projection.Forest
	cache  *viewCache

	// panes are the plan's TUI outputs; pane is the one on show.
	panes []*paneState
	pane  int
	// nextPane is the last id that a pane got.
	nextPane int

	// editor is open while the user changes a pane's program; runs counts
	// the runs of programs. windowCmd is true after ctrl+w, which starts a
	// pane command. note is a remark for the footer until the next key.
	editor    *editor
	writer    *writer
	runs      int
	windowCmd bool
	note      string

	// dir is where programs load and write files.
	dir string

	// What a pane that opens later has to know of the run: the traces that
	// were evicted, and whether telemetry was shed or all read. final is true once the events have ended.
	evicted     map[string]bool
	shed        bool
	drained     bool
	final       bool
	settleAfter time.Duration

	// callers holds the selectionKey of every span named as another's
	// parent, whether or not it has arrived yet. colors gives each component
	// (by spanLabel) that has such a span a 1-based index into
	// componentPalette, in order of first appearance; once given it is
	// never changed, so a component looks the same in the tree and the
	// graph, across traces, and however the view is filtered.
	callers map[string]bool
	colors  map[string]int

	mode     searchMode
	view     viewMode
	query    string
	width    int
	height   int
	scroll   int
	hscroll  int
	now      time.Time
	done     bool
	warning  string
	quitting bool

	// cursorBack is how many of the query's runes lie after the cursor,
	// so the zero value keeps the cursor at the end of the query.
	cursorBack int

	// plain drops everything that varies between runs from the tree --
	// durations -- for snapshots (see Snapshot).
	plain bool
}

// hscrollStep is how many columns left/right move the viewport per key
// press.
const hscrollStep = 8

// NewModel constructs a model. It is exported for embedding and deterministic
// tests.
func NewModel(events <-chan domain.Event, filt *filter.Filter) Model {
	if filt == nil {
		filt, _ = filter.New(filter.Query{})
	}

	m := Model{
		events:  events,
		filt:    filt,
		forest:  projection.New(),
		callers: make(map[string]bool),
		colors:  make(map[string]int),
		cache:   &viewCache{},
		width:   80,
		height:  24,
		now:     time.Now(),
		dir:     ".",

		evicted:     make(map[string]bool),
		settleAfter: defaultSettleAfter,
	}
	return m.WithPanes(nil)
}

// WithPanes is m showing panes instead of the default tree and graph. The
// first pane is on show.
func (m Model) WithPanes(panes []Pane) Model {
	if len(panes) == 0 {
		panes = DefaultPanes()
	}
	m.panes = nil
	for _, p := range panes {
		m.nextPane++
		st, err := m.startPane(p, paneRev{id: m.nextPane})
		if err != nil {
			// The plan was valid, so this pane is one that a caller made.
			m.note = p.Name + ": " + err.Error()
			continue
		}
		m.panes = append(m.panes, st)
	}
	m.show(0)
	return m
}

// reader is what the pane on show reads: the forest through its stages
// and, in query mode, through the query (see structuredQuery).
func (m Model) reader() projection.Reader {
	var r projection.Reader = m.forest
	if m.pane < len(m.panes) {
		// One lens per pane, kept: a lens such as the where stage's works
		// out what it shows once per change to the forest, and a new lens
		// would work it out again on its first read.
		p := m.panes[m.pane]
		if p.lens == nil {
			p.lens = stage.LensAll(p.Stages, m.forest)
		}
		r = p.lens
	}
	e, err, ok := m.structuredQuery()
	if !ok || err != nil {
		return r
	}
	if m.cache == nil {
		return stage.Where(e).Lens(r)
	}
	key := whereKey{query: m.query, pane: m.paneKey()}
	if m.cache.whereKey != key || m.cache.whereLens == nil {
		m.cache.whereKey, m.cache.whereLens = key, stage.Where(e).Lens(r)
	}
	return m.cache.whereLens
}

// structuredQuery is the search as a selection, when it starts with "/": the
// tree and graph then show what it selects in place (the path view), and
// fuzzy search is off. ok is false for a fuzzy search.
func (m Model) structuredQuery() (e query.Expr, err error, ok bool) {
	text, ok := strings.CutPrefix(m.query, "/")
	if !ok {
		return nil, nil, false
	}
	if strings.TrimSpace(text) == "" {
		return nil, nil, false
	}
	if m.cache == nil {
		e, err = m.parseFilter(text)
		return e, err, true
	}
	// A frame asks for the query several times: evaluate the text once.
	if c := &m.cache.filter; !c.ok || c.text != text || c.pane != m.paneKey() {
		c.e, c.err = m.parseFilter(text)
		c.text, c.pane, c.ok = text, m.paneKey(), true
	}
	return m.cache.filter.e, m.cache.filter.err, true
}

// parseFilter evaluates the text of a search. It can use the names of the
// pane's program.
func (m Model) parseFilter(text string) (query.Expr, error) {
	parse := selection.Parse
	if m.pane < len(m.panes) && m.current().prog != nil {
		parse = m.current().prog.Filter
	}
	e, err := parse(text)
	if err != nil {
		return nil, err
	}
	// A search shows each match in its place in the tree.
	return query.Path{X: e}, query.CheckVars(e)
}

// fuzzyQuery is the search for fuzzy matching: empty in query mode.
func (m Model) fuzzyQuery() string {
	if strings.HasPrefix(m.query, "/") {
		return ""
	}
	return m.query
}

// Init begins waiting for telemetry and animation ticks.
func (m Model) Init() tea.Cmd {
	return tea.Batch(waitEvent(m.events), tick())
}

func waitEvent(events <-chan domain.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-events
		if !ok {
			return eventMsg{}
		}
		batch := []domain.Event{ev}
		for len(batch) < maxEventBatch {
			select {
			case ev, ok := <-events:
				if !ok {
					return eventMsg{events: batch}
				}
				batch = append(batch, ev)
			default:
				return eventMsg{events: batch, ok: true}
			}
		}
		return eventMsg{events: batch, ok: true}
	}
}

// tickInterval is how often running spans' spinners and durations move on.
const tickInterval = 100 * time.Millisecond

func tick() tea.Cmd {
	return tea.Tick(tickInterval, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

// Update applies one Bubble Tea message.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if rest, ok := m.afterCommand(msg); ok {
		// Keys typed fast come as one message, but a command is one key.
		k := rest
		k.Runes = msg.(tea.KeyMsg).Runes[:1]
		next, cmd := m.Update(k)
		next, more := next.Update(rest)
		return next, tea.Batch(cmd, more)
	}
	next, cmd := m.update(msg)
	if layout := next.relayoutGraph(); layout != nil {
		cmd = tea.Batch(cmd, layout)
	}
	return next, cmd
}

// afterCommand is what was typed after a command key in the same message.
func (m Model) afterCommand(msg tea.Msg) (rest tea.KeyMsg, ok bool) {
	k, isKey := msg.(tea.KeyMsg)
	if !isKey || k.Type != tea.KeyRunes || k.Paste || len(k.Runes) < 2 {
		return tea.KeyMsg{}, false
	}
	switch {
	case m.writer != nil:
		ok = m.writer.asking
	case m.editor != nil:
	case m.windowCmd:
		ok = true
	default:
		ok = m.query == "" && k.Runes[0] == ':'
	}
	rest = k
	rest.Runes = k.Runes[1:]
	return rest, ok
}

func (m Model) update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case programMsg:
		m.programRan(msg)
	case writtenMsg:
		m.programWritten(msg)
	case graphLaidOutMsg:
		g := &m.cache.graph
		g.key, g.ok, g.at, g.cost, g.val = msg.key, true, m.now, msg.cost, msg.layout
		g.pending = false
	case eventMsg:
		for _, ev := range msg.events {
			m.apply(ev)
		}
		if !msg.ok {
			m.finish()
			return m, nil
		}
		return m, waitEvent(m.events)
	case tickMsg:
		m.now = time.Time(msg)
		m.settle()
		if m.done {
			return m, nil
		}
		return m, tick()
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.editor != nil {
			m.sizeEditor()
		}
		m.clampScroll()
	case tea.KeyMsg:
		m.note = ""
		switch key := msg.String(); {
		case key == "ctrl+c", key == "ctrl+q":
			m.quitting = true
			return m, tea.Quit
		case m.writer != nil:
			return m.writeKey(msg)
		case m.editor != nil:
			return m.editKey(msg)
		case m.windowCmd:
			return m.windowKey(msg)
		case key == ":" && m.query == "" && !msg.Paste:
			// In a search it is a character like any other.
			m.openEditor()
			return m, nil
		}
		switch msg.String() {
		case "ctrl+s":
			m.openWriter()
		case "ctrl+w":
			m.windowCmd = true
		case "tab":
			if m.mode == searchTraces {
				m.mode = searchLogs
			} else {
				m.mode = searchTraces
			}
			m.scroll = 0
			m.hscroll = 0
		case "ctrl+g":
			m.show(m.pane + 1)
		case "esc":
			m.query = ""
			m.cursorBack = 0
			m.scroll = 0
			m.hscroll = 0
		case "backspace", "ctrl+h":
			before, after := m.splitQuery()
			if len(before) > 0 {
				m.query = string(before[:len(before)-1]) + string(after)
				m.scroll = 0
			}
		case "up", "ctrl+k":
			if m.scroll > 0 {
				m.scroll--
			}
		case "down", "ctrl+j":
			m.scroll++
			m.clampScroll()
		case "pgup":
			m.scroll -= max(1, m.contentHeight()-1)
			if m.scroll < 0 {
				m.scroll = 0
			}
		case "pgdown":
			m.scroll += max(1, m.contentHeight()-1)
			m.clampScroll()
		case "left", "ctrl+b":
			// While there is a search, the arrows move its cursor; with
			// none they pan, and shift+arrows pan either way, so a wide
			// graph or line can still be panned in the middle of a search.
			if m.query != "" {
				before, after := m.splitQuery()
				m.cursorBack = min(len(before)+len(after), len(after)+1)
			} else {
				m.panLeft()
			}
		case "right", "ctrl+f":
			if m.query != "" {
				_, after := m.splitQuery()
				m.cursorBack = max(0, len(after)-1)
			} else {
				m.hscroll += hscrollStep
			}
		case "shift+left":
			m.panLeft()
		case "shift+right":
			m.hscroll += hscrollStep
		case "home":
			m.hscroll = 0
		default:
			if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
				before, after := m.splitQuery()
				m.query = string(before) + string(msg.Runes) + string(after)
				m.scroll = 0
			}
		}
	}

	return m, nil
}

func (m *Model) panLeft() {
	m.hscroll = max(0, m.hscroll-hscrollStep)
}

// splitQuery returns the query's runes before and after the cursor.
func (m Model) splitQuery() (before, after []rune) {
	r := []rune(m.query)
	at := len(r) - min(m.cursorBack, len(r))
	return r[:at], r[at:]
}

func (m *Model) apply(ev domain.Event) {
	m.filt.Observe(ev)
	if ev, ok := ev.(domain.ForestEvicted); ok {
		// callers is keyed like the spans the eviction removes: drop those
		// keys while the forest still holds the trace.
		for sp := range m.forest.Spans() {
			if sp.TraceID == ev.TraceID {
				delete(m.callers, selectionKey(sp.TraceID, sp.ID))
			}
		}
	}
	m.forest.SetNow(m.now)
	m.forest.Apply(ev)
	for _, p := range m.panes {
		if p.stream != nil {
			p.observe(ev)
		}
		for _, c := range p.checks {
			c.Observe(ev, m.forest)
		}
		switch ev.(type) {
		case domain.ForestEvicted, domain.ForestShed:
			p.reportOf = -1 // the checks have something new to say
		}
	}
	switch ev := ev.(type) {
	case domain.SpanUpserted:
		m.colorCallers(m.forest.Span(ev.TraceID, ev.SpanID))
	case domain.SpanParentLinked:
		m.colorCallers(m.forest.Span(ev.TraceID, ev.SpanID))
	case domain.DrainComplete:
		m.done, m.drained = true, true
	case domain.ForestEvicted:
		m.evicted[ev.TraceID] = true
		m.warning = "data pressure: evicted the oldest completed trace"
	case domain.ForestShed:
		m.shed = true
		m.warning = "data pressure: newest telemetry was dropped"
	}
}

// colorCallers gives a color to sp's component if sp is known to be some
// span's parent, and to its own parent's component, now that sp names it as
// one. A declared placeholder is skipped until it hydrates with its real
// name, so the placeholder name doesn't use up a color.
func (m *Model) colorCallers(sp *spanView) {
	assign := func(caller *spanView) {
		if caller == nil || caller.Declared {
			return
		}
		if label := spanLabel(caller); m.colors[label] == 0 {
			m.colors[label] = len(m.colors)%len(componentPalette) + 1
		}
	}
	if m.callers[selectionKey(sp.TraceID, sp.ID)] {
		assign(sp)
	}
	if sp.ParentID != "" {
		m.callers[selectionKey(sp.TraceID, sp.ParentID)] = true
		assign(m.forest.Span(sp.TraceID, sp.ParentID))
	}
}

// recolor rebuilds callers and colors from the forest as it is now, for a
// model that did not see the events arrive: every span named as a parent is
// a caller, and every caller that is not a placeholder gives its component
// a color. Colors go out in arrival order, as colorCallers gives them.
func (m *Model) recolor() {
	m.callers = make(map[string]bool)
	m.colors = make(map[string]int)
	spans := slices.SortedFunc(m.forest.Spans(), func(a, b *spanView) int { return a.Order - b.Order })
	for _, sp := range spans {
		if sp.ParentID != "" {
			m.callers[selectionKey(sp.TraceID, sp.ParentID)] = true
		}
	}
	for _, sp := range spans {
		if !sp.Declared && m.callers[selectionKey(sp.TraceID, sp.ID)] {
			if label := spanLabel(sp); m.colors[label] == 0 {
				m.colors[label] = len(m.colors)%len(componentPalette) + 1
			}
		}
	}
}

// componentColor is the color everything belonging to sp's component is
// drawn in.
func (m Model) componentColor(sp *spanView) lipgloss.Color {
	if i := m.colors[spanLabel(sp)]; i > 0 {
		return componentPalette[(i-1)%len(componentPalette)]
	}
	return neutralColor
}

// View renders the current tree and interaction panel.
func (m Model) View() string {
	if m.quitting {
		return ""
	}

	// Only the rows on screen are rendered: building every line of a large
	// trace just to show a screenful of it is what made each redraw cost
	// more the more there was to scroll through.
	height := m.contentHeight()
	width := max(1, m.width)
	m.clampScroll()
	var visible []string
	switch m.view {
	case viewLines:
		lines := m.paneLines()
		from := min(m.scroll, len(lines))
		visible = make([]string, 0, height)
		for _, l := range lines[from:min(from+height, len(lines))] {
			visible = append(visible, ansi.Cut(l, m.hscroll, m.hscroll+width))
		}
	case viewGraph:
		// Every row of the graph is as wide as the graph, and it is cut to
		// the screen as it is drawn.
		graph := m.cachedGraph()
		m.hscroll = max(0, min(m.hscroll, graph.columns()-width))
		visible = graph.window(m.scroll, m.scroll+height, m.hscroll, width)
	default:
		visible = m.cachedTree().rows(m, m.scroll, m.scroll+height)
		maxHScroll := 0
		for _, l := range visible {
			if w := ansi.StringWidth(l) - width; w > maxHScroll {
				maxHScroll = w
			}
		}
		if m.hscroll > maxHScroll {
			m.hscroll = maxHScroll
		}
		for i, l := range visible {
			visible[i] = ansi.Cut(l, m.hscroll, m.hscroll+width)
		}
	}
	for len(visible) < height {
		visible = append(visible, "")
	}

	return strings.Join(visible, "\n") + "\n" + m.panel()
}

func (m Model) contentHeight() int {
	return max(1, m.height-m.panelHeight())
}

// panelHeight is how many lines the footer has: a rule, the search and the
// help, unless the editor is open or an error needs more.
func (m Model) panelHeight() int {
	if m.editor == nil && m.writer == nil && !strings.HasPrefix(m.query, "/") {
		return 3
	}
	return lipgloss.Height(m.panel())
}

// clampScroll keeps the vertical scroll within what there is to show, so
// holding ↓ at the bottom doesn't run up a count that ↑ then has to work
// back through before anything moves.
func (m *Model) clampScroll() {
	var lines int
	switch m.view {
	case viewGraph:
		lines = m.cachedGraph().lineCount()
	case viewLines:
		lines = len(m.paneLines())
	default:
		lines = m.cachedTree().lines
	}
	m.scroll = max(0, min(m.scroll, lines-m.contentHeight()))
}

// viewCache keeps the expensive part of each view -- the tree's layout,
// the graph's whole canvas -- between redraws, which happen on every key
// press and animation tick whether or not anything they show has changed.
// It is shared by every copy of a Model, and each entry knows which state
// it was built from.
type viewCache struct {
	tree  cached[*treeLayout]
	graph cached[*graphLayout]
	lines cached[[]string] // of a table or a snapshot

	// whereLens is the reader of the query in the search box, for the pane
	// it was made for; it follows the forest by itself.
	whereKey  whereKey
	whereLens projection.Reader
	// filter is the text after the / of the search box as last evaluated.
	filter struct {
		ok   bool
		text string
		pane paneRev
		e    query.Expr
		err  error
	}

	// panel is the footer as last rendered, which changes far less often
	// than the frames it is drawn on.
	panel    string
	panelKey panelKey
	panelOK  bool
}

type whereKey struct {
	query string
	pane  paneRev
}

// panelKey is everything the footer is rendered from.
type panelKey struct {
	mode       searchMode
	view       viewMode
	pane       int
	paneRev    paneRev
	panes      int
	windowCmd  bool
	note       string
	query      string
	cursorBack int
	width      int
	hscroll    int
	done       bool
	warning    string
}

type cacheKey struct {
	version int
	query   string
	mode    searchMode
	pane    paneRev
}

type cached[T any] struct {
	key  cacheKey
	ok   bool
	at   time.Time     // the model's clock when it was built
	cost time.Duration // how long building it took
	val  T

	pending bool // a rebuild is under way in the background
}

func (m Model) cacheKey() cacheKey {
	return cacheKey{version: m.forest.Version(), query: m.query, mode: m.mode, pane: m.paneKey()}
}

// slowBuild is how long a build has to take before the result is reused
// for a while after the telemetry it shows has moved on.
const slowBuild = 10 * time.Millisecond

// get returns the value built from m's current state, building it if
// needed. While telemetry is still streaming in, a build that was slow is
// reused, out of date, until a tick or so has passed -- longer still, the
// slower it was -- so that a large view keeps up with the keyboard instead
// of rebuilding itself for every few events. A new search, or the end of
// the stream, always rebuilds at once.
func (c *cached[T]) get(m Model, build func() T) T {
	key := m.cacheKey()
	if c.ok && c.key != key {
		sameSearch := c.key.query == key.query && c.key.mode == key.mode && c.key.pane == key.pane
		if sameSearch && !m.done && c.cost >= slowBuild &&
			m.now.Sub(c.at) < max(tickInterval, 4*c.cost) {
			return c.val
		}
	}
	if !c.ok || c.key != key {
		started := time.Now()
		c.val = build()
		c.key, c.ok, c.at, c.cost = key, true, m.now, time.Since(started)
	}
	return c.val
}

func (m Model) cachedTree() *treeLayout {
	if m.cache == nil {
		return m.layoutTree()
	}
	return m.cache.tree.get(m, m.layoutTree)
}

// cachedGraph is the graph to draw: the latest layout, unless laying it
// out is slow enough to be done in the background (see relayoutGraph), in
// which case it is the last one that finished.
func (m Model) cachedGraph() *graphLayout {
	if m.cache == nil {
		return m.layoutGraphView()
	}
	g := &m.cache.graph
	switch {
	case g.ok && g.key.pane == m.paneKey() && (g.pending || g.cost >= slowBuild):
		return g.val
	case g.pending, g.ok && g.cost >= slowBuild:
		// Nothing yet, or the graph of another pane.
		return &graphLayout{placeholder: lipgloss.NewStyle().
			Foreground(lipgloss.Color("245")).
			Render("  Laying out the graph…")}
	}
	return g.get(m, m.layoutGraphView)
}

// graphLaidOutMsg is a layout relayoutGraph started, finished.
type graphLaidOutMsg struct {
	key    cacheKey
	layout *graphLayout
	cost   time.Duration
}

// relayoutGraph starts laying the graph out again in the background, if
// it is on show, out of date, and either too slow to lay out in between
// key presses or not laid out yet -- in which case how slow it will be
// isn't known. A layout of a large graph takes long enough to stall the
// whole interface; this way the graph on show is a little behind instead.
func (m Model) relayoutGraph() tea.Cmd {
	if m.cache == nil || m.view != viewGraph {
		return nil
	}
	g := &m.cache.graph
	key := m.cacheKey()
	if g.pending || (g.ok && (g.key == key || g.cost < slowBuild)) {
		return nil
	}
	g.pending = true
	// The graph is put together from the model here, while nothing else is
	// changing it; only laying it out is left to the background.
	graph, highlights := m.graphToLayOut()
	placeholder := m.treePlaceholder()
	return func() tea.Msg {
		started := time.Now()
		layout := layoutGraphOf(graph, highlights, placeholder)
		return graphLaidOutMsg{key: key, layout: layout, cost: time.Since(started)}
	}
}

// filteredForest applies the glob focus/exclude filter (m.filt.InFocus) to
// m.spans -- but NOT the live fuzzy search, which fuzzyVisible applies separately since its
// mode-dependent semantics (whole-trace vs. per-branch) differ from simple
// inclusion. layoutTree and buildGraph both call this so they can never
// disagree about what's in scope.
func (m Model) filteredForest() (
	children map[string][]*spanView,
	roots []*spanView,
	inScope map[string]*spanView,
) {
	children = make(map[string][]*spanView)
	inScope = make(map[string]*spanView)
	r := m.reader()
	for sp := range r.Spans() {
		if !m.filt.InFocus(sp.ID) {
			continue
		}
		inScope[selectionKey(sp.TraceID, sp.ID)] = sp
		parent := r.Span(sp.TraceID, sp.ParentID)
		if sp.ParentID != "" && parent != nil && m.filt.InFocus(parent.ID) {
			children[selectionKey(sp.TraceID, sp.ParentID)] = append(children[selectionKey(sp.TraceID, sp.ParentID)], sp)
		} else {
			roots = append(roots, sp)
		}
	}
	byOrder := func(s []*spanView) {
		sort.SliceStable(s, func(i, j int) bool {
			return s[i].Order < s[j].Order
		})
	}
	byOrder(roots)
	for id := range children {
		byOrder(children[id])
	}
	return children, roots, inScope
}

// fuzzyVisible reports whether sp should be considered "in view" under the
// current live search (m.mode, m.query): whole-trace in searchTraces mode
// (any span in the trace matched), or per-branch in searchLogs mode (sp or
// a descendant has a matching log; see logBranches). Always true when there
// is no live query.
func (m Model) fuzzyVisible(sp *spanView, traceMatches, logBranches map[string]bool) bool {
	if m.fuzzyQuery() == "" {
		return true
	}
	switch m.mode {
	case searchTraces:
		return traceMatches[sp.TraceID]
	case searchLogs:
		return logBranches[selectionKey(sp.TraceID, sp.ID)]
	}
	return true
}

// treeLayout is the tree view worked out as far as which line each span
// starts on, but not styled. Styling is most of what drawing the tree
// costs, and only a screenful of it is ever on show (see rows).
type treeLayout struct {
	spans      []treeSpan
	lines      int
	highlights map[string]spanHighlight
}

// treeSpan is one span's place in the tree view.
type treeSpan struct {
	sp        *spanView
	ancestors []lipgloss.Color // each enclosing span's component color, outermost first
	logs      []*logView       // those of its logs on show
	line      int              // the line its header is on
}

// height is how many lines s takes up: its header, status message, one per
// attribute, its logs and the rule under it.
func (s treeSpan) height() int {
	n := 2 + len(s.sp.Attributes) + len(s.logs)
	if clean(s.sp.StatusMsg) != "" {
		n++
	}
	return n
}

func (m Model) layoutTree() *treeLayout {
	children, roots, inScope := m.filteredForest()
	traceMatches := m.matchingTraces()
	logMatches := m.matchingLogs()
	logBranches := m.logBranches(children, inScope, logMatches)
	t := &treeLayout{highlights: m.spanHighlights()}
	r := m.reader()

	visited := make(map[string]bool)
	var walk func(sp *spanView, ancestors []lipgloss.Color)
	walk = func(sp *spanView, ancestors []lipgloss.Color) {
		key := selectionKey(sp.TraceID, sp.ID)
		if visited[key] {
			return
		}
		visited[key] = true
		if m.mode == searchLogs && !m.fuzzyVisible(sp, nil, logBranches) {
			return
		}
		s := treeSpan{sp: sp, ancestors: ancestors, line: t.lines}
		for _, id := range sp.Logs {
			log := r.Log(id)
			if log == nil || (m.mode == searchLogs && m.fuzzyQuery() != "" && !logMatches[id]) {
				continue
			}
			s.logs = append(s.logs, log)
		}
		t.spans = append(t.spans, s)
		t.lines += s.height()
		trail := append(ancestors[:len(ancestors):len(ancestors)], m.componentColor(sp))
		for _, child := range children[key] {
			walk(child, trail)
		}
	}
	for _, root := range roots {
		if m.fuzzyVisible(root, traceMatches, logBranches) {
			walk(root, nil)
		}
	}
	if t.lines > 0 {
		t.lines-- // nothing follows the last span's rule
	} else {
		t.lines = 1 // the placeholder
	}
	return t
}

// rows renders lines [from, to) of the tree, styling only the spans that
// have a line in that range.
func (t *treeLayout) rows(m Model, from, to int) []string {
	to = min(to, t.lines)
	from = max(0, min(from, to))
	if len(t.spans) == 0 {
		return []string{m.treePlaceholder()}[from:to]
	}
	i := sort.Search(len(t.spans), func(i int) bool {
		return t.spans[i].line+t.spans[i].height() > from
	})
	out := make([]string, 0, to-from)
	for ; i < len(t.spans) && t.spans[i].line < to; i++ {
		s := t.spans[i]
		lines := m.renderSpan(s, t.highlights[selectionKey(s.sp.TraceID, s.sp.ID)])
		out = append(out, lines[max(0, from-s.line):min(len(lines), to-s.line)]...)
	}
	return out
}

func (m Model) treePlaceholder() string {
	text := "  Waiting for traces and logs…"
	if m.query != "" {
		text = "  No matches"
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Render(text)
}

// treeLines renders the whole tree.
func (m Model) treeLines() []string {
	t := m.layoutTree()
	return t.rows(m, 0, t.lines)
}

func selectionKey(traceID, spanID string) string { return traceID + "\x00" + spanID }

// renderSpan draws one span's lines: its header, status message,
// attributes, logs and rule.
func (m Model) renderSpan(s treeSpan, h spanHighlight) []string {
	sp, ancestors := s.sp, s.ancestors
	trail := append(ancestors[:len(ancestors):len(ancestors)], m.componentColor(sp))
	prefix := bars(trail, sp.Closed)
	// The status symbol takes the span's own column on its header row: the
	// top cell of its bar, or the cell left blank for a span with no bar.
	symbol, style := m.state(sp)
	gap := ""
	if sp.Elided {
		gap = elidedMark
	}
	header := fmt.Sprintf(
		"%s%s %s%s",
		bars(ancestors, false),
		style.Render(symbol),
		gap,
		styleSegments(spanLabel(sp), h.label, lipgloss.NewStyle(), matchHighlightStyle),
	)
	if !m.plain {
		header += " " + m.duration(sp)
	}
	lines := make([]string, 0, s.height())
	lines = append(lines, header)
	if msg := clean(sp.StatusMsg); msg != "" {
		style := okStyle
		if sp.Status == domain.SpanStatusError {
			style = errorStyle
		}
		lines = append(lines, prefix+detailIndent+style.Render(msg))
	}
	for _, row := range attributeRows(sp.Attributes, h.attrs) {
		lines = append(lines, prefix+detailIndent+row)
	}
	for _, log := range s.logs {
		body := clean(log.Body)
		line := prefix + detailIndent +
			lipgloss.NewStyle().
				Foreground(lipgloss.Color("252")).
				Render(body)
		lines = append(lines, line)
	}
	return append(lines, m.spanRule(trail, sp.Closed))
}

// elidedMark stands before the name of a span that shows below an ancestor
// which is not its parent: a where stage hides the spans between them.
const elidedMark = "… "

// detailIndent sets a span's attributes and logs one stop in from its
// header, so the header is the only thing on the span's own bar.
const detailIndent = "   "

// minSpanRuleWidth keeps the rule visible before the first window size
// message arrives and at depths that would otherwise run it off-screen.
const minSpanRuleWidth = 8

// bars draws one vertical bar per span on the path from the root down to
// the span being rendered -- trail holds their component colors, the span's
// own last -- so each ancestor's color runs unbroken down the left of
// everything it encloses. A span whose component calls nothing encloses
// nothing, so its column is left blank rather than drawn in neutralColor.
func bars(trail []lipgloss.Color, closed bool) string {
	var b strings.Builder
	for i, color := range trail {
		bar := "┆"
		if closed && i == len(trail)-1 {
			bar = "┃"
		}
		if color == neutralColor {
			b.WriteString("  ")
			continue
		}
		b.WriteString(lipgloss.NewStyle().Foreground(color).Render(bar))
		b.WriteByte(' ')
	}
	return b.String()
}

// spanRule is the line drawn under a span -- its header, attributes and
// logs -- to set it apart from whatever follows. It is in the span's own
// color and sits inside its bars rather than interrupting them, so the
// span's bar and its rule read as one bracket around what the span owns. A
// span whose component calls nothing owns nothing, and gets only the blank
// row, still crossed by its ancestors' bars.
func (m Model) spanRule(trail []lipgloss.Color, closed bool) string {
	own := trail[len(trail)-1]
	if own == neutralColor {
		return bars(trail, closed)
	}
	width := max(minSpanRuleWidth, m.width-2*len(trail))
	return bars(trail, closed) +
		lipgloss.NewStyle().
			Foreground(own).
			Render(strings.Repeat("─", width))
}

// maxAttributeKeyWidth caps the key column of a span's attribute table, so
// one long key doesn't push every value off to the right; a key longer than
// this runs into its own value's column alone.
const maxAttributeKeyWidth = 32

// attributeRows renders a span's attributes as a two-column table, one
// attribute per row with the keys padded to a shared width, so many or long
// attributes stay readable. Keys are faint and italic so the table reads as
// metadata attached to the header above rather than as a log entry; values
// are left in the terminal's own color. masks, when non-nil, highlights the
// runes of the matching attribute(s) that made the span match the current
// trace search (see matchSpan, whose masks cover "key=value"); it is nil
// outside of a search or for spans not shown for their own sake.
//
// Render is costly next to everything else here, and only a screenful of
// rows is ever drawn per frame, so each row costs one: the key, its padding
// and the column separator share a style, and the value needs none unless
// part of it matched.
func attributeRows(attrs []domain.Attr, masks [][]bool) []string {
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Italic(true)

	keys := make([]string, len(attrs))
	widths := make([]int, len(attrs))
	keyWidth := 0
	for i, a := range attrs {
		keys[i] = clean(a.Key)
		widths[i] = ansi.StringWidth(keys[i])
		keyWidth = max(keyWidth, min(maxAttributeKeyWidth, widths[i]))
	}
	rows := make([]string, 0, len(attrs))
	for i, a := range attrs {
		key := keys[i] + strings.Repeat(" ", max(0, keyWidth-widths[i])) + " │ "
		value := clean(a.Value.String())
		if i >= len(masks) || masks[i] == nil {
			rows = append(rows, keyStyle.Render(key)+value)
			continue
		}
		n := min(utf8.RuneCountInString(a.Key), len(masks[i]))
		rows = append(rows,
			styleSegments(key, masks[i][:n], keyStyle, matchHighlightStyle.Italic(true))+
				styleSegments(value, masks[i][min(n+1, len(masks[i])):], lipgloss.NewStyle(), matchHighlightStyle)) // skip the "="
	}
	return rows
}

// errorStyle and okStyle are the red of the × marking a span in error and
// the green of the ● marking one that succeeded, used for the span's status
// message under its header.
var (
	errorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
)

func (m Model) state(sp *spanView) (string, lipgloss.Style) {
	if sp.Closed {
		if sp.Status == domain.SpanStatusError {
			return "×", errorStyle.Bold(true)
		}
		return "●", okStyle.Bold(true)
	}
	spinner := []string{"◐", "◓", "◑", "◒"}
	i := int(m.now.UnixMilli()/150) % len(spinner)
	if m.plain {
		i = 0 // the frame is the time of day, which a snapshot must not show
	}
	return spinner[i], lipgloss.NewStyle().
		Foreground(lipgloss.Color("214")).
		Bold(true)
}

func (m Model) duration(sp *spanView) string {
	var d time.Duration
	if !sp.Start.IsZero() {
		end := sp.End
		if end.IsZero() {
			end = m.now
		}
		d = end.Sub(sp.Start)
	} else if !sp.Closed {
		d = m.now.Sub(sp.Observed)
		return "~" + formatDuration(d)
	} else {
		return "?"
	}
	return formatDuration(d)
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Millisecond:
		return d.Round(time.Microsecond).String()
	case d < time.Second:
		return d.Round(time.Millisecond).String()
	case d < 10*time.Second:
		return d.Round(10 * time.Millisecond).String()
	case d < time.Minute:
		return d.Round(100 * time.Millisecond).String()
	default:
		return d.Round(time.Second).String()
	}
}

func spanLabel(sp *spanView) string {
	if sp.Component == "" || strings.HasPrefix(sp.Name, sp.Component+".") {
		return sp.Name
	}
	if sp.Name == "" {
		return sp.Component
	}
	return sp.Component + "." + sp.Name
}

// matchingTraces returns the set of trace IDs to keep when searching in
// searchTraces mode. A trace matches if ANY single span in it fuzzy-matches
// on its own trace ID, label, or attributes — the match is per-span, but the
// result is per-trace: treeLines renders every span, attribute, and log in a
// matched trace unconditionally, not just the span that actually matched. So
// a query can surface an entire tree of unrelated calls off the back of one
// incidental hit deep inside it. See fuzzy for why "misses" are rarer than
// they look, and spanHighlights for how the actually-matching span is
// picked out visually.
func (m Model) matchingTraces() map[string]bool {
	out := make(map[string]bool)
	q := m.fuzzyQuery()
	if q == "" {
		return out
	}
	for sp := range m.reader().Spans() {
		if ok, _ := matchSpan(q, sp); ok {
			out[sp.TraceID] = true
		}
	}
	return out
}

// spanHighlight marks which runes of a span's label and of each attribute's
// "key=value" text were consumed by a fuzzy trace-search match, so the
// renderer can highlight only the characters that actually matched.
type spanHighlight struct {
	label []bool
	attrs [][]bool
}

// matchSpan reports whether a span, judged solely on its own trace ID,
// label, and attributes, satisfies a fuzzy trace-search query — the same
// per-span test matchingTraces uses to decide whether to pull in the whole
// trace — and, when it does, which runes of the label and of each attribute
// were part of the match.
func matchSpan(query string, sp *spanView) (bool, spanHighlight) {
	segments := make([]string, 0, len(sp.Attributes)+2)
	segments = append(segments, sp.TraceID, spanLabel(sp))
	for _, a := range sp.Attributes {
		segments = append(segments, a.Key+"="+a.Value.String())
	}
	ok, mask := fuzzyMatch(query, strings.Join(segments, " "))
	if !ok {
		return false, spanHighlight{}
	}

	pos := 0
	next := func(seg string) []bool {
		n := utf8.RuneCountInString(seg)
		m := append([]bool(nil), mask[pos:pos+n]...)
		pos += n + 1 // +1 for the space joining this segment to the next
		return m
	}
	next(segments[0]) // trace ID isn't rendered in the tree; discard its mask
	h := spanHighlight{label: next(segments[1])}
	for _, seg := range segments[2:] {
		h.attrs = append(h.attrs, next(seg))
	}
	return true, h
}

// spanHighlights computes matchSpan for every span, keyed by trace and span ID, for
// use while rendering a trace search. It is empty outside of a non-empty
// searchTraces query, and only contains entries for spans that individually
// matched — spans merely along for the ride in a matched trace get no
// highlight.
func (m Model) spanHighlights() map[string]spanHighlight {
	out := make(map[string]spanHighlight)
	q := m.fuzzyQuery()
	if q == "" || m.mode != searchTraces {
		return out
	}
	for sp := range m.reader().Spans() {
		if ok, h := matchSpan(q, sp); ok {
			out[selectionKey(sp.TraceID, sp.ID)] = h
		}
	}
	return out
}

func (m Model) matchingLogs() map[string]bool {
	out := make(map[string]bool)
	q := m.fuzzyQuery()
	if q == "" {
		return out
	}
	for log := range m.reader().Logs() {
		if fuzzy(q, log.Body) {
			out[log.ID] = true
		}
	}
	return out
}

// logBranches returns, for a log search, the key of every span with a
// matching log of its own or anywhere beneath it, and nil otherwise.
func (m Model) logBranches(
	children map[string][]*spanView,
	inScope map[string]*spanView,
	logMatches map[string]bool,
) map[string]bool {
	if m.fuzzyQuery() == "" || m.mode != searchLogs {
		return nil
	}
	out := make(map[string]bool)
	seen := make(map[string]bool)
	var has func(sp *spanView) bool
	has = func(sp *spanView) bool {
		key := selectionKey(sp.TraceID, sp.ID)
		if seen[key] {
			return out[key]
		}
		seen[key] = true
		for _, id := range sp.Logs {
			if logMatches[id] {
				out[key] = true
			}
		}
		for _, child := range children[key] {
			if has(child) {
				out[key] = true
			}
		}
		return out[key]
	}
	for _, sp := range inScope {
		has(sp)
	}
	return out
}

// fuzzy is a per-character SUBSEQUENCE match, not a substring match: each
// whitespace-separated word in needle must have its characters appear
// somewhere in haystack in the same relative order, but not necessarily
// adjacent, and case-insensitively. It does not know about "key=value"
// structure — "=" and digits are just characters like any other. That makes
// it forgiving of typos and word order, but also means a query can match by
// stitching characters together across unrelated attributes (e.g. "rand"
// from a span's label, "s" from the tail of "ids=", "=12345" from that same
// attribute's value) even when the literal query string appears nowhere in
// the haystack.
func fuzzy(needle, haystack string) bool {
	ok, _ := fuzzyMatch(needle, haystack)
	return ok
}

// fuzzyMatch is fuzzy plus, on a match, a mask over haystack's runes (same
// length and indexing as []rune(strings.ToLower(haystack))) marking which
// ones were consumed by the match, so callers can highlight exactly the
// characters that made the query hit.
func fuzzyMatch(needle, haystack string) (bool, []bool) {
	needles := strings.Fields(strings.ToLower(needle))
	haystackRunes := []rune(strings.ToLower(haystack))
	mask := make([]bool, len(haystackRunes))
	for _, word := range needles {
		wordRunes := []rune(word)
		at := 0
		for i, r := range haystackRunes {
			if at < len(wordRunes) && r == wordRunes[at] {
				mask[i] = true
				at++
			}
		}
		if at != len(wordRunes) {
			return false, nil
		}
	}
	return true, mask
}

// matchHighlightStyle marks the runes a fuzzy trace search actually matched,
// distinct from the depth, status, and duration colors used elsewhere.
var matchHighlightStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true)

// styleSegments renders s rune-by-rune, applying hl to the runs where mask
// is true and base everywhere else. A nil mask (no match for this piece)
// renders the whole string in base.
func styleSegments(s string, mask []bool, base, hl lipgloss.Style) string {
	if mask == nil {
		return base.Render(s)
	}
	runes := []rune(s)
	var b strings.Builder
	for i := 0; i < len(runes); {
		matched := i < len(mask) && mask[i]
		j := i
		for j < len(runes) && (j < len(mask) && mask[j]) == matched {
			j++
		}
		seg := string(runes[i:j])
		if matched {
			b.WriteString(hl.Render(seg))
		} else {
			b.WriteString(base.Render(seg))
		}
		i = j
	}
	return b.String()
}

func clean(s string) string {
	// capture already strips ANSI from stdout/stderr, but OTLP log bodies
	// bypass that path, so strip here too rather than leaving stray CSI
	// text (e.g. "[2m") behind when only the ESC byte gets removed.
	s = ansi.Strip(s)
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// panel returns the footer, rendering it again only when what it shows has
// changed.
func (m Model) panel() string {
	if m.writer != nil {
		return m.writerPanel()
	}
	if m.editor != nil {
		return m.editorPanel()
	}
	key := panelKey{
		mode: m.mode, view: m.view, pane: m.pane, query: m.query,
		paneRev: m.paneKey(), panes: len(m.panes), windowCmd: m.windowCmd, note: m.note, cursorBack: m.cursorBack,
		width: m.width, hscroll: m.hscroll, done: m.done, warning: m.warning,
	}
	c := m.cache
	if !c.panelOK || c.panelKey != key {
		c.panel, c.panelKey, c.panelOK = m.renderPanel(), key, true
	}
	return c.panel
}

func (m Model) renderPanel() string {
	traceStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	logStyle := traceStyle
	active := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	if m.mode == searchTraces {
		traceStyle = active
	} else {
		logStyle = active
	}
	viewStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("135")).Bold(true)
	state := "running"
	if m.done {
		state = "complete"
	}
	line := fmt.Sprintf(
		" %s  %s   %s   › %s",
		traceStyle.Render("traces"),
		logStyle.Render("logs"),
		viewStyle.Render(m.paneLabel()),
		m.queryWithCursor(),
	)
	arrows := "←/→ pan"
	if m.query != "" {
		arrows = "←/→ cursor, ⇧ pan"
	}
	help := fmt.Sprintf(
		" tab mode • ctrl+g next pane • : program • ↑/↓ scroll • %s • esc clear • ctrl+q quit • %s",
		arrows,
		state,
	)
	if m.hscroll > 0 {
		help = fmt.Sprintf(" ◂ panned %d cols • home reset • %s", m.hscroll, help)
	}
	helpColor := lipgloss.Color("241")
	if _, err, ok := m.structuredQuery(); ok && err != nil {
		help = m.wrapError(err.Error())
		helpColor = lipgloss.Color("203")
	} else if m.windowCmd {
		help = " ctrl+w: n new pane • c close • w next • p previous"
		helpColor = lipgloss.Color("39")
	} else if m.note != "" {
		help = " " + m.note
		helpColor = lipgloss.Color("214")
	} else if m.warning != "" {
		help = " " + m.warning + " • " + state
		helpColor = lipgloss.Color("214")
	}
	return m.frame(line, help, helpColor)
}

// paneLabel is the name of the pane on show, with its place among them.
func (m Model) paneLabel() string {
	if m.pane >= len(m.panes) {
		return ""
	}
	if len(m.panes) == 1 {
		return m.current().Name
	}
	return fmt.Sprintf("%s %d/%d", m.current().Name, m.pane+1, len(m.panes))
}

// frame is a footer: a rule, body and help.
func (m Model) frame(body, help string, helpColor lipgloss.Color) string {
	help = lipgloss.NewStyle().Foreground(helpColor).Render(help)
	return lipgloss.NewStyle().
		BorderTop(true).
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("240")).
		Width(max(1, m.width)).
		Render(body + "\n" + help)
}

// queryWithCursor renders the query with the rune under the cursor in
// reverse video, or a reversed space after it when the cursor is at the end.
func (m Model) queryWithCursor() string {
	before, after := m.splitQuery()
	under, rest := " ", ""
	if len(after) > 0 {
		under, rest = string(after[0]), string(after[1:])
	}
	return string(before) + lipgloss.NewStyle().Reverse(true).Render(under) + rest
}

// TUI renders the event stream as an interactive live tree.
type TUI struct {
	lt     observability.LoggingTracer
	events <-chan domain.Event
	filt   *filter.Filter
	in     io.Reader
	out    io.Writer
	panes  []Pane

	settleAfter time.Duration
}

// New constructs a TUI over the event stream. A nil filt shows everything;
// nil panes show the tree and the graph.
func New(
	lt observability.LoggingTracer,
	events <-chan domain.Event,
	in io.Reader,
	out io.Writer,
	filt *filter.Filter,
	panes []Pane,
) TUI {
	_, _, span := lt.Name("tui.New").Start(context.Background())
	defer span.End()

	return TUI{lt: lt, events: events, filt: filt, in: in, out: out, panes: panes}
}

// WithSettleAfter is t with panes of checks that judge a trace once it has
// been quiet for d; zero means half a second.
func (t TUI) WithSettleAfter(d time.Duration) TUI {
	t.settleAfter = d
	return t
}

func (t TUI) Run(ctx context.Context) error {
	_, log, span := t.lt.Name("tui.TUI.Run").Start(ctx)
	defer span.End()
	if os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" {
		lipgloss.SetColorProfile(termenv.ANSI256)
	}

	p := tea.NewProgram(
		NewModel(t.events, t.filt).WithPanes(t.panes).WithSettleAfter(t.settleAfter),
		tea.WithContext(ctx),
		tea.WithInput(t.in),
		tea.WithOutput(t.out),
		tea.WithAltScreen(),
	)
	if _, err := p.Run(); err != nil {
		log.Error("run tui", "err", err)
		return err
	}
	return nil
}
