package starlark

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.starlark.net/resolve"
	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// Program is a pane program that ran: the Starlark text that makes what one
// pane of the TUI shows (see design/STARLARK-QUERIES.md, "Scenario 3").
type Program struct {
	Text string
	// Outputs is one output with a view, with the trigger and sink of a
	// pane, or one output for each check.
	Outputs []plan.Output

	env   *selection.Env
	names sl.StringDict
}

// paneFile stands for the text of a pane program in positions.
const paneFile = "pane"

// paneValue is the name that holds the value of a program's last
// expression. No program can use a name with a space.
const paneValue = "pane value"

// paneOptions are those of a file, and the names that load() gives count as
// the program's own, so that a search can use them.
var paneOptions = func() *syntax.FileOptions {
	o := *fileOptions
	o.LoadBindsGlobally = true
	return &o
}()

// CompilePane runs a pane program. The value of its last expression is what
// the pane shows: stages and a view, or checks. An error is for the footer:
// one line, which starts with the line and column in the text. print()
// writes to w, and load() reads from dir.
func CompilePane(text, dir string, w io.Writer) (*Program, error) {
	c := newCompiler(dir, w)
	c.pane = true
	p, err := c.program(text)
	if uses := c.env.BoolUses(); uses != nil {
		err = uses // whatever else went wrong came of this
	}
	if err != nil {
		return nil, paneError(err)
	}
	return p, nil
}

func (c *compiler) program(text string) (*Program, error) {
	f, err := paneOptions.Parse(paneFile, text, 0)
	if err != nil {
		return nil, err
	}
	if len(f.Stmts) == 0 {
		return nil, errors.New("the program is empty: a pane shows " + paneShows)
	}
	// Keep the value of the last expression.
	var at syntax.Position
	last := f.Stmts[len(f.Stmts)-1]
	at, _ = last.Span()
	if e, ok := last.(*syntax.ExprStmt); ok {
		f.Stmts[len(f.Stmts)-1] = &syntax.AssignStmt{
			OpPos: at, Op: syntax.EQ, LHS: &syntax.Ident{NamePos: at, Name: paneValue}, RHS: e.X,
		}
	}
	prog, err := sl.FileProgram(f, c.predeclared.Has)
	if err != nil {
		return nil, err
	}
	th := c.thread(paneFile, true)
	var globals sl.StringDict
	err = c.env.Run(th, func() (err error) {
		globals, err = prog.Init(th, c.predeclared)
		return err
	})
	if err != nil {
		return nil, err
	}
	value := globals[paneValue]
	delete(globals, paneValue)
	outputs, err := c.paneOutputs(value)
	if err != nil {
		return nil, fmt.Errorf("%d:%d: %w", at.Line, at.Col, err)
	}
	return &Program{Text: text, Outputs: outputs, env: c.env, names: globals}, nil
}

// paneShows says what the value of a pane program can be.
const paneShows = "a view, such as tree(), or checks, such as never(...)"

// paneOutputs are what a program with this value shows. The checks of a
// program declared themselves as it ran.
func (c *compiler) paneOutputs(v sl.Value) ([]plan.Output, error) {
	var checks []plan.Output
	for _, l := range c.outputs {
		if !l.taken {
			checks = append(checks, l.out)
		}
	}
	switch v := v.(type) {
	case *part:
		o, err := v.paneOutput()
		if err != nil {
			return nil, err
		}
		if len(checks) > 0 {
			return nil, errors.New("a pane shows one view or checks, not both: use a second pane (ctrl+w n)")
		}
		return []plan.Output{o}, nil
	case selection.Selection:
		return nil, fmt.Errorf("a selection is not a view: type it after / to filter, or write where(%s) | tree()", v)
	case nil, sl.NoneType, *check:
	case *sl.List:
		for e := range v.Elements() {
			if _, ok := e.(*check); !ok {
				return nil, fmt.Errorf("the list has a value that is not a check (%s): a pane shows %s", e.Type(), paneShows)
			}
		}
	default:
		return nil, fmt.Errorf("the value is %s %s: a pane shows %s", article(v.Type()), v.Type(), paneShows)
	}
	if len(checks) == 0 {
		return nil, errors.New("the program shows nothing: its last line must be " + paneShows)
	}
	for _, o := range checks {
		if err := (plan.Plan{Outputs: []plan.Output{o}}).Validate(); err != nil {
			return nil, errors.New(strings.TrimPrefix(err.Error(), "output 1: "))
		}
	}
	return checks, nil
}

func article(noun string) string {
	if strings.ContainsRune("aeiou", rune(noun[0])) {
		return "an"
	}
	return "a"
}

// paneOutput is the output of a pane that shows p.
func (p *part) paneOutput() (plan.Output, error) {
	if p.emit != "" || p.sink != nil || p.exit {
		return plan.Output{}, fmt.Errorf("the pane gives the trigger and the sink: leave out %s", formatParts(nil, nil, p.emit, p.sink, p.exit))
	}
	if p.view == nil {
		return plan.Output{}, fmt.Errorf("%s has no view: add one, such as | tree()", p)
	}
	o := PaneOutput("pane", plan.Output{Stages: p.stages, View: *p.view})
	if err := (plan.Plan{Outputs: []plan.Output{o}}).Validate(); err != nil {
		return plan.Output{}, errors.New(strings.TrimPrefix(err.Error(), "output 1: "))
	}
	return o, nil
}

// PaneOutput is o as the output of the pane called name.
func PaneOutput(name string, o plan.Output) plan.Output {
	o.Name = name
	o.Emit = plan.Tick
	o.Sink = plan.Sink{Kind: plan.SinkTUI, Pane: name}
	return o
}

// Filter evaluates a selection that can use the names of the program.
func (p *Program) Filter(text string) (query.Expr, error) { return p.env.Parse(text, p.names) }

// Names are the names that the program gives to values, sorted.
func (p *Program) Names() []string { return slices.Sorted(slices.Values(p.names.Keys())) }

// paneError is err on one line, as "line:column: message".
func paneError(err error) error {
	at := func(pos syntax.Position, msg string) error {
		return fmt.Errorf("%d:%d: %s", pos.Line, pos.Col, oneLine(msg))
	}
	var (
		syn  syntax.Error
		res  resolve.ErrorList
		eval *sl.EvalError
	)
	switch {
	// An error in a module is one of the load() that the program calls.
	case errors.As(err, &syn) && syn.Pos.Filename() == paneFile:
		return at(syn.Pos, syn.Msg)
	case errors.As(err, &res) && res[0].Pos.Filename() == paneFile:
		return at(res[0].Pos, res[0].Msg)
	case errors.As(err, &eval):
		// The innermost call that is in the program. A module that it calls
		// is named in the message.
		where := ""
		for i := range eval.CallStack {
			pos := eval.CallStack.At(i).Pos
			if pos.Line == 0 {
				continue // a builtin
			}
			if pos.Filename() == paneFile {
				return at(pos, where+eval.Msg)
			}
			if where == "" {
				where = pos.String() + ": "
			}
		}
		return errors.New(oneLine(where + eval.Msg))
	}
	var lines []string
	for l := range strings.Lines(err.Error()) {
		lines = append(lines, strings.TrimPrefix(strings.TrimSpace(l), paneFile+":"))
	}
	return errors.New(strings.Join(lines, "; "))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// NeedsMore reports whether a program that is typed line by line goes on: a
// bracket or a long string is open, or its last line ends with a colon or a
// backslash.
func NeedsMore(text string) bool {
	depth := 0
	last := byte(0) // the last byte of code that is not a space
	for i := 0; i < len(text); {
		switch c := text[i]; c {
		case '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
			continue
		case '"', '\'':
			end, long := stringEnd(text, i)
			if end < 0 {
				return long
			}
			i, last = end, c
			continue
		case '(', '[', '{':
			depth++
			last = c
		case ')', ']', '}':
			depth--
			last = c
		case '\\':
			if i == len(text)-1 {
				return true
			}
			last = c
		case ' ', '\t', '\r', '\n':
		default:
			last = c
		}
		i++
	}
	return depth > 0 || last == ':'
}

// stringEnd is the offset after the string literal that starts at i, or -1
// if it does not end. long is true for one in three quotes, which can go on
// over a line.
func stringEnd(text string, i int) (end int, long bool) {
	q := text[i : i+1]
	raw := i > 0 && text[i-1] == 'r'
	if strings.HasPrefix(text[i:], q+q+q) {
		q, long = q+q+q, true
	}
	for i += len(q); i < len(text); i++ {
		switch {
		case text[i] == '\\' && !raw, raw && strings.HasPrefix(text[i:], "\\"+q[:1]):
			i++
		case text[i] == '\n' && !long:
			return -1, false
		case strings.HasPrefix(text[i:], q):
			return i + len(q), long
		}
	}
	return -1, long
}
