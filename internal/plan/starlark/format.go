package starlark

import (
	"fmt"
	"strings"

	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/plan"
)

// FormatOutput writes the stages and the view of an output as the Starlark
// that makes them, joined with |. It leaves out the trigger and the sink,
// which a TUI pane gives (see design/STARLARK-QUERIES.md, "Scenario 3").
// A check is the call that declares it.
func FormatOutput(o plan.Output) string {
	return formatParts(o.Stages, &o.View, "", nil, false)
}

// formatParts writes the parts of an output that are there.
func formatParts(stages []plan.Stage, view *plan.View, emit plan.Trigger, sink *plan.Sink, exit bool) string {
	var parts []string
	for _, s := range stages {
		parts = append(parts, formatStage(s))
	}
	if view != nil {
		parts = append(parts, formatView(*view))
	}
	if emit != "" {
		parts = append(parts, string(emit))
	}
	if sink != nil {
		parts = append(parts, formatSink(*sink))
	}
	if exit {
		parts = append(parts, "exit")
	}
	return strings.Join(parts, " | ")
}

func formatStage(s plan.Stage) string {
	switch s.Kind {
	case plan.StageAttrs:
		if s.Globs == "" {
			return "attrs()"
		}
		return "attrs(" + quote(s.Globs) + ")"
	case plan.StageWhere:
		return "where(" + s.Query + ")"
	}
	return s.Kind + "()"
}

func formatView(v plan.View) string {
	switch v.Kind {
	case plan.ViewSnapshot:
		args := quoteAll(v.Sections)
		if v.Logs {
			args = append(args, "logs = True")
		}
		return "snapshot(" + strings.Join(args, ", ") + ")"
	case plan.ViewTable:
		return "table(" + v.Select + ", columns = [" + strings.Join(quoteAll(v.Columns), ", ") + "])"
	case plan.ViewCheck:
		return formatCheck(*v.Check)
	}
	return v.Kind + "()"
}

func formatSink(s plan.Sink) string {
	switch s.Kind {
	case plan.SinkFile:
		return "file(" + quote(s.Path) + ")"
	case plan.SinkTUI:
		return "pane(" + quote(s.Pane) + ")"
	}
	return s.Kind
}

// formatCheck writes the call that declares c, with its name if it has one
// of its own.
func formatCheck(c plan.Check) string {
	s := statement(c)
	if c.Name == s || c.Name == "" {
		return s
	}
	return strings.TrimSuffix(s, ")") + ", name = " + quote(c.Name) + ")"
}

// statement writes the call that declares c without a name. It is the name
// of a check that is given none.
func statement(c plan.Check) string {
	counted := c.Select
	if c.Count != nil {
		counted = fmt.Sprintf("%s(%d, %s)", c.Count.Op, c.Count.N, c.Select)
	}
	switch c.Kind {
	case plan.CheckCount:
		return counted
	case plan.CheckEvery:
		return "every(" + c.Anchor + ", has = " + counted + ")"
	case plan.CheckAlways:
		return "always(" + c.Anchor + ", " + c.Select + ")"
	}
	return c.Kind + "(" + c.Select + ")"
}

// quote writes s as a string literal. Starlark has no literal for text that
// is not UTF-8, which only a flag or a slice of a string can give.
func quote(s string) string { return syntax.Quote(strings.ToValidUTF8(s, "\uFFFD"), false) }

func quoteAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = quote(s)
	}
	return out
}
