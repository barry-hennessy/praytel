package tui

import (
	"strings"

	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// editor is the prompt that : opens: it edits the program of one pane. See
// design/STARLARK-QUERIES.md, "Scenario 3".
type editor struct {
	area textarea.Model
	pane int // the id of the pane
	err  string
	// run is the number of the run whose result the editor waits for, or 0.
	run int
	// words are what tab found, if there are more than one.
	words string
}

// indent is what a line in a block or a bracket starts with.
const indent = "    "

// editorPrompt stands before the first line of a program.
const editorPrompt = ": "

func (m *Model) openEditor() {
	p := m.current()
	area := textarea.New()
	area.ShowLineNumbers = false
	area.EndOfBufferCharacter = ' '
	area.CharLimit = 0
	area.SetPromptFunc(len(editorPrompt), func(line int) string {
		if line == 0 {
			return editorPrompt
		}
		return strings.Repeat(" ", len(editorPrompt))
	})
	plain := lipgloss.NewStyle()
	area.FocusedStyle.Base, area.FocusedStyle.CursorLine, area.FocusedStyle.Text = plain, plain, plain
	area.FocusedStyle.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	area.Cursor.SetMode(cursor.CursorStatic)
	area.Focus()
	m.editor = &editor{area: area, pane: p.id}
	m.sizeEditor()
	m.editor.area.SetHeight(m.maxEditorHeight())
	m.editor.area.SetValue(p.Program)
	m.sizeEditor()
}

// maxEditorHeight leaves a line of the pane, the rule and the help.
func (m Model) maxEditorHeight() int { return max(1, m.height-3) }

// sizeEditor makes the editor as wide as the screen and as high as its
// text.
func (m *Model) sizeEditor() {
	a := &m.editor.area
	a.SetWidth(max(len(editorPrompt)+1, m.width))
	rows := 0
	for line := range strings.SplitSeq(a.Value(), "\n") {
		wrapped := strings.Split(ansi.Wrap(line, a.Width(), " "), "\n")
		rows += len(wrapped)
		if ansi.StringWidth(wrapped[len(wrapped)-1]) >= a.Width() {
			rows++ // the cursor goes after it, on the next row
		}
	}
	a.SetHeight(min(rows, m.maxEditorHeight()))
}

// programMsg is the result of a run of the program in the editor.
type programMsg struct {
	run     int
	prog    *starlark.Program
	err     error
	printed string
}

// editKey is a key press while the editor is open.
func (m Model) editKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	ed := m.editor
	switch msg.String() {
	case "esc":
		m.editor = nil
		m.clampScroll()
		return m, nil
	case "enter":
		if ed.run != 0 {
			return m, nil // it runs already
		}
		text := ed.area.Value()
		if starlark.NeedsMore(text) {
			m.newLine()
			return m, nil
		}
		m.runs++
		run, dir := m.runs, m.dir
		ed.run, ed.err = run, ""
		// A program can take a while to reach the step cap.
		return m, func() tea.Msg {
			var out strings.Builder
			prog, err := starlark.CompilePane(strings.TrimRight(text, " \t\n"), dir, &out)
			return programMsg{run: run, prog: prog, err: err, printed: out.String()}
		}
	case "alt+enter", "ctrl+j":
		m.newLine()
		return m, nil
	case "tab":
		m.complete()
		return m, nil
	case "ctrl+s":
		m.openWriter()
		return m, nil
	case "ctrl+g":
		return m, nil
	}
	before := ed.area.Value()
	ed.words = ""
	// With room for all it can hold, the area does not scroll as it grows.
	ed.area.SetHeight(m.maxEditorHeight())
	var cmd tea.Cmd
	ed.area, cmd = ed.area.Update(msg)
	m.sizeEditor()
	if ed.area.Value() != before {
		ed.edited()
	}
	return m, cmd
}

// edited drops what was said of the text as it was: an error, and the result
// of a run that is still going.
func (ed *editor) edited() { ed.err, ed.run = "", 0 }

// beforeCursor is the text up to the cursor.
func (ed *editor) beforeCursor() string {
	lines := strings.Split(ed.area.Value(), "\n")
	row := ed.area.Line()
	info := ed.area.LineInfo()
	line := []rune(lines[row])
	line = line[:min(len(line), info.StartColumn+info.ColumnOffset)]
	return strings.Join(append(lines[:row:row], string(line)), "\n")
}

// newLine starts a line at the cursor, with the indent of the line it is on
// and one more after a colon or an open bracket.
func (m *Model) newLine() {
	a := &m.editor.area
	line := m.editor.beforeCursor()
	line = line[strings.LastIndexByte(line, '\n')+1:]
	lead := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	if t := strings.TrimSpace(line); t != "" && strings.ContainsAny(t[len(t)-1:], ":([{") {
		lead += indent
	}
	a.SetHeight(m.maxEditorHeight())
	a.InsertString("\n" + lead)
	m.sizeEditor()
	m.editor.edited()
}

// programRan takes the result of a run. The user may have closed the editor
// or changed the text since: then nobody waits for it.
func (m *Model) programRan(msg programMsg) {
	ed := m.editor
	if ed == nil || ed.run != msg.run {
		return
	}
	ed.run = 0
	err := msg.err
	if err == nil {
		err = m.setProgram(ed.pane, msg.prog)
	}
	if err != nil {
		ed.err = err.Error()
		return
	}
	m.editor = nil
	if lines := strings.Split(strings.TrimSpace(msg.printed), "\n"); lines[len(lines)-1] != "" {
		m.note = clean(lines[len(lines)-1])
	}
	m.clampScroll()
}

// windowKey is the key after ctrl+w.
func (m Model) windowKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	m.windowCmd = false
	switch msg.String() {
	case "n":
		if err := m.newPane(); err != nil {
			m.note = err.Error()
			return m, nil
		}
		m.openEditor()
	case "c":
		m.askToClose()
	case "w":
		m.show(m.pane + 1)
	case "p":
		m.show(m.pane - 1)
	}
	return m, nil
}

// editorPanel is the footer while the editor is open.
func (m Model) editorPanel() string {
	ed := m.editor
	help := " " + m.paneLabel() + " • enter run • alt+enter new line • tab complete • ctrl+s write • esc close"
	color := lipgloss.Color("241")
	switch {
	case ed.err != "":
		help, color = m.wrapError(ed.err), lipgloss.Color("203")
	case ed.words != "":
		help = " " + ansi.Truncate(ed.words, max(1, m.width-2), "…")
	case ed.run != 0:
		help = " " + m.paneLabel() + " • running… • esc close"
	}
	return m.frame(ed.area.View(), help, color)
}

// maxErrorLines is how much of the screen an error can take.
const maxErrorLines = 3

// wrapError sets an error in lines as wide as the screen.
func (m Model) wrapError(text string) string {
	lines := strings.Split(ansi.Wrap(clean(text), max(1, m.width-1), " "), "\n")
	if len(lines) > maxErrorLines {
		lines = lines[:maxErrorLines]
		lines[maxErrorLines-1] = ansi.Truncate(lines[maxErrorLines-1], max(1, m.width-2), "") + "…"
	}
	return " " + strings.Join(lines, "\n ")
}
