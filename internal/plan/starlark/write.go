package starlark

import (
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/plan"
)

// File is the text of a file that declares what the program shows, for
// -e FILE.star. A view goes in output(...), as the pane called name. Checks
// stay as they are: a check in a file declares itself. The rest of the text
// does not change.
//
// It refuses a program with a value that another run does not have, such as
// a trace ID, and a program that would not make the same outputs in a file.
func (p *Program) File(name, dir string) (string, error) {
	if err := p.checkStable(); err != nil {
		return "", err
	}
	text := strings.TrimRight(p.Text, " \t\r\n") + "\n"
	pane := p.Outputs[0].View.Kind != plan.ViewCheck
	if pane {
		var err error
		if text, err = inOutput(text, name); err != nil {
			return "", err
		}
	}

	// The file has to give what the pane shows.
	c := newCompiler(dir, io.Discard)
	_, err := c.exec("file", text, true)
	if uses := c.env.BoolUses(); uses != nil {
		err = uses
	}
	var made plan.Plan
	if err == nil {
		made, err = c.finish()
	}
	if err != nil {
		return "", fmt.Errorf("the program does not run as a file: %s", oneLine(err.Error()))
	}
	want := p.Outputs
	if pane {
		want = []plan.Output{PaneOutput(name, want[0])}
	}
	if !slices.EqualFunc(made.Outputs, want, func(a, b plan.Output) bool {
		return reflect.DeepEqual(a.Stages, b.Stages) && reflect.DeepEqual(a.View, b.View) && a.Sink == b.Sink
	}) {
		return "", errors.New("the program does not make the same thing as a file")
	}
	return text, nil
}

// inOutput puts the last expression of a program in output(...).
func inOutput(text, name string) (string, error) {
	f, err := paneOptions.Parse(paneFile, text, 0)
	if err != nil {
		return "", paneError(err)
	}
	last, ok := f.Stmts[len(f.Stmts)-1].(*syntax.ExprStmt)
	if !ok {
		return "", errors.New("the last line of the program is not a view")
	}
	from, to := last.Span()
	start, end := offsetOf(text, from), offsetOf(text, to)
	open, shut := "output(", " | tick | pane("+quote(name)+"))"
	if bindsLooserThanPipe(last.X) {
		open, shut = open+"(", ")"+shut
	}
	return text[:start] + open + text[start:end] + shut + text[end:], nil
}

func bindsLooserThanPipe(e syntax.Expr) bool {
	switch e := e.(type) {
	case *syntax.CondExpr, *syntax.LambdaExpr, *syntax.TupleExpr:
		return true
	case *syntax.UnaryExpr:
		return e.Op == syntax.NOT
	case *syntax.BinaryExpr:
		switch e.Op {
		case syntax.OR, syntax.AND, syntax.IN, syntax.NOT_IN, syntax.EQL, syntax.NEQ, syntax.LT, syntax.GT, syntax.LE, syntax.GE:
			return true
		}
	}
	return false
}

// offsetOf is the byte offset of a position, whose column counts runes.
func offsetOf(text string, pos syntax.Position) int {
	at := 0
	for range pos.Line - 1 {
		at += strings.IndexByte(text[at:], '\n') + 1
	}
	col := int32(1)
	for i := range text[at:] {
		if col == pos.Col {
			return at + i
		}
		col++
	}
	return len(text)
}

// volatileKeys are the attributes, and the fields of a selection, whose
// value differs from run to run by its nature: IDs, processes and the ports
// of clients, as the OpenTelemetry conventions name them. A file must not compare them
// with a value; exists() and var() are fine.
var volatileKeys = map[string]bool{
	"trace_id": true, "span_id": true, "parent_id": true,

	"client.port":                       true,
	"container.id":                      true,
	"faas.invocation_id":                true,
	"host.id":                           true,
	"k8s.pod.name":                      true,
	"k8s.pod.uid":                       true,
	"messaging.message.conversation_id": true,
	"messaging.message.id":              true,
	"net.peer.port":                     true,
	"net.sock.peer.port":                true,
	"network.peer.port":                 true,
	"process.creation.time":             true,
	"process.parent_pid":                true,
	"process.pid":                       true,
	"service.instance.id":               true,
	"session.id":                        true,
	"thread.id":                         true,
}

// An ID or a timestamp in a string, with no letter or digit beside it.
var volatileText = []struct {
	what string
	re   *regexp.Regexp
}{
	{"a trace ID", regexp.MustCompile(`(?i)(?:^|[^0-9a-z])([0-9a-f]{32})(?:$|[^0-9a-z])`)},
	{"a span ID", regexp.MustCompile(`(?i)(?:^|[^0-9a-z])([0-9a-f]{16})(?:$|[^0-9a-z])`)},
	{"an ID", regexp.MustCompile(`(?i)(?:^|[^0-9a-z])([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})(?:$|[^0-9a-z])`)},
	{"a timestamp", regexp.MustCompile(`(?i)(?:^|[^0-9a-z])(\d{4}-\d\d-\d\d[t ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:z|[+-]\d\d:?\d\d)?)(?:$|[^0-9a-z])`)},
	{"a timestamp", regexp.MustCompile(`(?:^|[^0-9A-Za-z.])(\d{10}|\d{13}|\d{16}|\d{19})(?:$|[^0-9A-Za-z])`)},
}

// checkStable finds a value that is of one run only: in the text, and in
// what the text makes, which also has the values it puts together.
func (p *Program) checkStable() error {
	texts := []string{p.Text}
	for _, o := range p.Outputs {
		texts = append(texts, FormatOutput(o))
	}
	for _, text := range texts {
		f, err := paneOptions.Parse(paneFile, text, 0)
		if err != nil {
			return paneError(err)
		}
		var found error
		syntax.Walk(f, func(n syntax.Node) bool {
			if found != nil {
				return false
			}
			switch n := n.(type) {
			case *syntax.Literal:
				if what, value := volatileValue(n.Value); what != "" {
					found = fmt.Errorf("%s is %s: another run has another one", value, what)
				}
			case *syntax.DictEntry:
				if key, ok := n.Key.(*syntax.Literal); ok {
					found = volatileKey(key.Value, n.Value)
				}
			case *syntax.BinaryExpr:
				if key, ok := n.X.(*syntax.Ident); ok && n.Op == syntax.EQ {
					found = volatileKey(key.Name, n.Y)
				}
			}
			return found == nil
		})
		if found != nil {
			return found
		}
	}
	return nil
}

// volatileKey is the error for a volatile key that is compared with a value
// in e.
func volatileKey(key any, e syntax.Expr) error {
	name, ok := key.(string)
	if !ok || !volatileKeys[name] {
		return nil
	}
	var value string
	syntax.Walk(e, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.CallExpr); ok {
			if fn, ok := c.Fn.(*syntax.Ident); ok && fn.Name == "var" {
				return false // the name of a variable
			}
		}
		if l, ok := n.(*syntax.Literal); ok && value == "" {
			value = literalText(l.Value)
		}
		return true
	})
	if value == "" {
		return nil
	}
	return fmt.Errorf("%s is a value of %s: another run has another one", value, name)
}

func literalText(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	return fmt.Sprint(v)
}

func volatileValue(v any) (what, value string) {
	switch v := v.(type) {
	case string:
		for _, t := range volatileText {
			m := t.re.FindStringSubmatch(v)
			if m == nil {
				continue
			}
			if digits, ok := new(big.Int).SetString(m[1], 10); ok && t.what == "a timestamp" && !unixTime(digits) {
				continue
			}
			return t.what, strconv.Quote(m[1])
		}
	case int64:
		if unixTime(big.NewInt(v)) {
			return "a timestamp", fmt.Sprint(v)
		}
	case *big.Int:
		if unixTime(v) {
			return "a timestamp", v.String()
		}
	}
	return "", ""
}

// unixTime reports whether n is a time from 2020 to 2035 in seconds, or in
// milli-, micro- or nanoseconds, since 1970. The range leaves out the round
// sizes 1<<30 and 1<<31.
func unixTime(n *big.Int) bool {
	const from, to = 1577836800, 2051222400
	for unit := int64(1); unit <= 1e9; unit *= 1000 {
		s := new(big.Int).Quo(n, big.NewInt(unit))
		if s.IsInt64() && s.Int64() >= from && s.Int64() < to {
			return true
		}
	}
	return false
}
