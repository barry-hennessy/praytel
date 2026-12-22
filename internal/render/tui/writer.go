package tui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// writer is the prompt that writes the program of the pane on show to a
// file, and the question before a pane with a changed program closes. Its
// line is as in Vim: w NAME.star, or w! NAME.star.
type writer struct {
	input textinput.Model
	pane  int // the id of the pane
	// asking is true until the user says what to do with the program.
	asking bool
	// closing is true if the pane closes once it is written.
	closing bool
	err     string
	run     int // as in editor
}

// openWriter opens the prompt for the pane on show.
func (m *Model) openWriter() {
	p := m.current()
	in := textinput.New()
	in.Prompt = ":"
	in.PromptStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	in.Cursor.SetMode(cursor.CursorStatic)
	in.SetValue("w " + p.file)
	in.Focus()
	m.writer = &writer{input: in, pane: p.id}
}

// changed reports whether closing the pane loses a program.
func (p *paneState) changed() bool { return p.Program != p.saved }

// askToClose closes the pane on show, or asks if its program would be lost.
func (m *Model) askToClose() {
	if len(m.panes) > 1 && m.current().changed() {
		m.openWriter()
		m.writer.asking, m.writer.closing = true, true
		return
	}
	m.closePane()
}

// writtenMsg is a program that is ready to go in a file.
type writtenMsg struct {
	run   int
	prog  *starlark.Program
	path  string
	force bool
	text  string
	err   error
	// refused is true if the program runs and cannot be a file.
	refused bool
}

// writeKey is a key press while the prompt is open.
func (m Model) writeKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	w := m.writer
	key := msg.String()
	if key == "esc" {
		m.writer = nil
		m.clampScroll()
		return m, nil
	}
	if w.asking {
		switch key {
		case "w":
			w.asking = false
		case "l":
			m.writer = nil
			m.closePane()
		}
		return m, nil
	}
	if key != "enter" {
		before := w.input.Value()
		var cmd tea.Cmd
		w.input, cmd = w.input.Update(msg)
		if w.input.Value() != before {
			w.err, w.run = "", 0
		}
		return m, cmd
	}
	if w.run != 0 {
		return m, nil
	}
	path, force, err := parseWrite(w.input.Value())
	if err != nil {
		w.err = err.Error()
		return m, nil
	}
	p := m.current()
	text := p.Program
	if m.editor != nil {
		text = strings.TrimRight(m.editor.area.Value(), " \t\n")
	}
	m.runs++
	run, name, dir := m.runs, p.Name, m.dir
	w.run, w.err = run, ""
	return m, func() tea.Msg {
		out := writtenMsg{run: run, path: path, force: force}
		var printed strings.Builder
		if out.prog, out.err = starlark.CompilePane(text, dir, &printed); out.err == nil {
			out.text, out.err = out.prog.File(name, dir)
			out.refused = out.err != nil
		}
		return out
	}
}

// parseWrite reads the line of the prompt.
func parseWrite(line string) (path string, force bool, err error) {
	verb, path, _ := strings.Cut(strings.TrimSpace(line), " ")
	path = strings.TrimSpace(path)
	switch {
	case verb != "w" && verb != "w!":
		return "", false, errors.New("type w NAME.star to write the program of the pane")
	case path == "" || strings.HasSuffix(path, "/.star") || path == ".star":
		return "", false, errors.New("give the file a name: w NAME.star")
	case !strings.HasSuffix(path, ".star"):
		return "", false, fmt.Errorf("the name must end in .star, so that -e can read it: w %s.star", path)
	}
	return path, verb == "w!", nil
}

// programWritten puts a program in its file. The user may have given up
// waiting for it.
func (m *Model) programWritten(msg writtenMsg) {
	w := m.writer
	if w == nil || w.run != msg.run {
		return
	}
	w.run = 0
	if msg.err != nil && !msg.refused && m.editor != nil {
		// The editor is the place to repair it.
		m.writer = nil
		m.editor.err = msg.err.Error()
		return
	}
	if msg.err != nil {
		w.err = msg.err.Error()
		return
	}
	p := m.current()
	if err := writeProgram(filepath.Join(m.dir, msg.path), msg, p); err != nil {
		w.err = err.Error()
		return
	}
	m.writer = nil
	if m.editor != nil {
		m.editor = nil
		if err := m.setProgram(p.id, msg.prog); err != nil {
			m.note = err.Error()
			return
		}
		p = m.current()
	}
	p.saved, p.file, p.wrote = p.Program, msg.path, msg.text
	if w.closing {
		m.closePane()
	}
	tui := ""
	if len(p.Checks) == 0 {
		tui = "--tui "
	}
	m.note = fmt.Sprintf("wrote %s • praytel %s-e %s -- COMMAND runs it", clean(msg.path), tui, clean(msg.path))
	m.clampScroll()
}

// writeProgram writes the file. It leaves a file alone that holds something
// other than what p wrote there, unless the user said w!.
func writeProgram(path string, msg writtenMsg, p *paneState) error {
	if filepath.IsAbs(msg.path) {
		path = msg.path
	}
	mode := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if !msg.force {
		old, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			mode |= os.O_EXCL
		case err != nil:
			return err
		case p.file != msg.path || string(old) != p.wrote:
			return fmt.Errorf("%s exists: w! %s replaces it", msg.path, msg.path)
		}
	}
	f, err := os.OpenFile(path, mode, 0o644) //nolint:gosec // a source file, for others to read too
	if err != nil {
		return err
	}
	_, err = f.WriteString(msg.text)
	return errors.Join(err, f.Close())
}

// writerPanel is the footer while the prompt is open.
func (m Model) writerPanel() string {
	w := m.writer
	if w.asking {
		return m.frame(" "+m.paneLabel()+": its program is not in a file",
			" w write it • l lose it • esc keep the pane", lipgloss.Color("214"))
	}
	help, color := " write the program of "+m.paneLabel()+" • enter write • esc cancel", lipgloss.Color("241")
	switch {
	case w.err != "":
		help, color = m.wrapError(w.err), lipgloss.Color("203")
	case w.run != 0:
		help = " running… • esc cancel"
	}
	w.input.Width = max(1, m.width-3)
	return m.frame(w.input.View(), help, color)
}

// complete is the key tab in the editor: it adds what all the words that can
// stand at the cursor start with, and lists them if there are more.
func (m *Model) complete() {
	ed := m.editor
	before := ed.beforeCursor()
	line := before[strings.LastIndexByte(before, '\n')+1:]
	var names []string
	if p := m.current(); p.prog != nil {
		names = p.prog.Names()
	}
	typed, words := starlark.Complete(before, ed.area.Value(), names, m.attributeKeys())
	insert, listed := "", ""
	switch {
	case typed == 0 && len(words) == 0 && strings.TrimSpace(line) == "":
		insert = indent
	case len(words) == 1:
		insert = words[0][typed:]
	case len(words) > 1:
		insert = commonPrefix(words)[typed:]
		listed = strings.Join(words, "  ")
	}
	if insert != "" {
		ed.area.SetHeight(m.maxEditorHeight())
		ed.area.InsertString(insert)
		m.sizeEditor()
		ed.edited()
	}
	ed.words = listed
}

func commonPrefix(words []string) string {
	p := words[0]
	for _, w := range words[1:] {
		for !strings.HasPrefix(w, p) {
			p = p[:len(p)-1]
		}
	}
	return strings.ToValidUTF8(p, "")
}

// attributeKeys are the keys of all that the run sent, sorted.
func (m Model) attributeKeys() starlark.Keys {
	attrs, resource := map[string]bool{}, map[string]bool{}
	for sp := range m.forest.Spans() {
		for _, a := range sp.Attributes {
			attrs[a.Key] = true
		}
		for _, a := range sp.Resource {
			resource[a.Key] = true
		}
	}
	for l := range m.forest.Logs() {
		for _, a := range l.Attributes {
			attrs[a.Key] = true
		}
	}
	sorted := func(set map[string]bool) []string {
		out := make([]string, 0, len(set))
		for k := range set {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	return starlark.Keys{Attrs: sorted(attrs), Resource: sorted(resource)}
}
