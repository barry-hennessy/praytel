package selection_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	sl "go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// run evaluates one expression with the builders.
func run(src string) (sl.Value, error) {
	return sl.EvalOptions(&syntax.FileOptions{}, &sl.Thread{}, "test", src, selection.NewEnv().Builtins())
}

// tree evaluates an expression that is a selection.
func tree(src string) (query.Expr, error) {
	v, err := run(src)
	if err != nil {
		return nil, err
	}
	s, ok := v.(selection.Selection)
	if !ok {
		return nil, fmt.Errorf("%s is a %s", src, v.Type())
	}
	return s.Expr, nil
}

func mustTree(t testing.TB, src string) query.Expr {
	t.Helper()
	e, err := tree(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return e
}

func builtin(name string) query.Field {
	scope, field, _ := strings.Cut(name, ":")
	return query.Field{Scope: scope, Intrinsic: true, Name: field}
}

func text(s string) query.Value  { return query.Value{Kind: query.String, S: s} }
func ident(s string) query.Value { return query.Value{Kind: query.Ident, S: s} }
func num(i int64) query.Value    { return query.Value{Kind: query.Int, I: i} }
func took(d time.Duration) query.Value {
	return query.Value{Kind: query.Duration, I: int64(d)}
}

func cmp(f query.Field, op query.Op, v query.Value) *query.Cmp {
	return &query.Cmp{Field: f, Op: op, Value: v}
}

func spans(p query.Pred) query.Expr { return query.Select{Kind: query.KindSpan, Pred: p} }
func logs(p query.Pred) query.Expr  { return query.Select{Kind: query.KindLog, Pred: p} }

// Each builder and matcher makes the tree that it stands for.
func TestBuildersMakeTheirTrees(t *testing.T) {
	var (
		name     = builtin("span:name")
		duration = builtin("span:duration")
		k        = query.Field{Scope: "span", Name: "k"}
		a, b     = spans(cmp(name, query.Eq, text("a"))), spans(cmp(name, query.Eq, text("b")))
	)
	const A, B = `span(name = "a")`, `span(name = "b")`
	cases := map[string]query.Expr{
		`span()`:                         spans(nil),
		`log()`:                          logs(nil),
		A:                                a,
		A + " & " + B:                    query.Inter{L: a, R: b},
		A + " | " + B:                    query.Either{L: a, R: b},
		A + " >> " + B:                   query.Desc{Anc: a, Kid: b},
		"~" + A:                          query.Not{X: a},
		B + ".child_of(" + A + ")":       query.Child{Parent: a, Kid: b},
		B + ".after(" + A + ")":          query.After{Prev: a, Next: b},
		A + " << " + B:                   query.Above{X: a, Below: b},
		A + ".before(" + B + ")":         query.Before{X: a, Later: b},
		"within(" + A + ")":              query.Within{X: a},
		"path(" + A + ")":                query.Path{X: a},
		"between(" + A + ", " + B + ")":  query.Between{From: a, To: b},
		"both(" + A + ", " + B + ")":     query.Both{L: a, R: b},
		"count(" + A + ", at_least = 2)": query.Count{X: a, Op: query.Ge, N: 2},
		"count(" + A + ", at_most = 2)":  query.Count{X: a, Op: query.Le, N: 2},
		"count(" + A + ", exactly = 0)":  query.Count{X: a, Op: query.Eq},
		"count(" + A + ", at_most = 3, at_least = 1)":                     query.Inter{L: query.Count{X: a, Op: query.Ge, N: 1}, R: query.Count{X: a, Op: query.Le, N: 3}},
		`span(service = "s")`:                                             spans(cmp(query.Field{Scope: "resource", Name: "service.name"}, query.Eq, text("s"))),
		`span(resource = {"host.name": "web-1"})`:                         spans(cmp(query.Field{Scope: "resource", Name: "host.name"}, query.Eq, text("web-1"))),
		`span(kind = "server")`:                                           spans(cmp(builtin("span:kind"), query.Eq, ident("server"))),
		`span(status = ~eq("ok"))`:                                        spans(query.PNot{P: cmp(builtin("span:status"), query.Eq, ident("ok"))}),
		`span(status = "error", name = "a")`:                              spans(query.PAnd{L: cmp(name, query.Eq, text("a")), R: cmp(builtin("span:status"), query.Eq, ident("error"))}),
		`span(attrs = {"k": exists()})`:                                   spans(query.Exists{Field: k}),
		`span(attrs = {"k": eq(True)})`:                                   spans(cmp(k, query.Eq, query.Value{Kind: query.Bool, B: true})),
		`span(attrs = {"k": 1.0})`:                                        spans(cmp(k, query.Eq, query.Value{Kind: query.Float, F: 1})),
		`span(attrs = {"k": gt(1)})`:                                      spans(cmp(k, query.Gt, num(1))),
		`span(attrs = {"k": ge(1)})`:                                      spans(cmp(k, query.Ge, num(1))),
		`span(attrs = {"k": lt("x")})`:                                    spans(cmp(k, query.Lt, text("x"))),
		`span(attrs = {"k": le(-1)})`:                                     spans(cmp(k, query.Le, num(-1))),
		`span(attrs = {"k": ge(1) & ~exists() | eq(3)})`:                  spans(query.POr{L: query.PAnd{L: cmp(k, query.Ge, num(1)), R: query.PNot{P: query.Exists{Field: k}}}, R: cmp(k, query.Eq, num(3))}),
		`span(name = match("a.*"))`:                                       spans(cmp(name, query.Re, text("a.*"))),
		`span(name = glob("a*"))`:                                         spans(cmp(name, query.Re, text("a.*"))),
		`log(body = ~match("^DEBUG"))`:                                    logs(query.PNot{P: cmp(builtin("log:body"), query.Re, text("^DEBUG"))}),
		`log(body = contains("x"), source = "stderr")`:                    logs(query.PAnd{L: cmp(builtin("log:body"), query.Contains, text("x")), R: cmp(builtin("log:source"), query.Eq, ident("stderr"))}),
		`log(severity = ge(17), severity_text = "ERROR", trace_id = "t")`: logs(query.PAnd{L: query.PAnd{L: cmp(builtin("log:severity"), query.Ge, num(17)), R: cmp(builtin("log:severity_text"), query.Eq, text("ERROR"))}, R: cmp(builtin("trace:id"), query.Eq, text("t"))}),
		`span(duration = longer_than("200ms"))`:                           spans(cmp(duration, query.Gt, took(200*time.Millisecond))),
		`span(duration = shorter_than("1s"))`:                             spans(cmp(duration, query.Lt, took(time.Second))),
		`span(duration = ge("1s") & ~eq("2s"))`:                           spans(query.PAnd{L: cmp(duration, query.Ge, took(time.Second)), R: query.PNot{P: cmp(duration, query.Eq, took(2*time.Second))}}),
	}
	for src, want := range cases {
		if err := query.Check(want); err != nil {
			t.Fatalf("%s: the wanted tree: %v", src, err)
		}
		if got := mustTree(t, src); !proptest.SameQuery(got, want) {
			t.Errorf("%s made %#v", src, got)
		}
	}
}

func TestBuilderErrors(t *testing.T) {
	cases := map[string]string{
		`span("x")`:                                             "keyword arguments only",
		`span(colour = "red")`:                                  `unexpected keyword argument "colour" (want name, service, component, kind, status, duration, trace_id, attrs, resource)`,
		`log(resource = {"a": 1})`:                              `unexpected keyword argument "resource"`,
		`span(id = "x")`:                                        `unexpected keyword argument "id"`,
		`span(status = "broken")`:                               "want one of",
		`span(status = ge("ok"))`:                               "status",
		`span(attrs = ["x"])`:                                   "attrs: want a dict",
		`span(attrs = {1: "x"})`:                                "a key is a string",
		`span(attrs = {"": "x"})`:                               "empty attribute name",
		`span(name = [1])`:                                      "not a list",
		`span(name = None)`:                                     "not a NoneType",
		`span(name = match("("))`:                               "missing closing )",
		`span(name = glob("["))`:                                "glob",
		`span(name = longer_than("1s"))`:                        "a duration compares only with",
		`span(duration = "soon")`:                               `a duration is text such as "200ms", not "soon"`,
		`span(duration = 5)`:                                    "want a duration",
		`log(severity = "high")`:                                "want a number",
		`span(attrs = {"k": gt(True)})`:                         "cannot order a bool",
		`span(attrs = {"k": 1 << 70})`:                          "",
		`span(service = "a", resource = {"service.name": "a"})`: "give one of them",

		// A bare bool is a mistake for ~ or eq.
		`span(name = not match("x"))`: "~match(\"x\")",
		`span(attrs = {"k": True})`:   "eq(True)",
		`log(body = False)`:           "eq(False)",

		// There is one negation of a matcher.
		`ne(1)`:          "undefined: ne",
		`not_match("x")`: "undefined: not_match",

		`count(span())`: "needs a bound",
		`count(span(), at_least = 3, at_most = 2)`:        "no number is at least 3 and at most 2",
		`count(span(), exactly = 3, at_most = 2)`:         "exactly is a bound on its own",
		`count(span(), at_least = -1)`:                    "a count is from 0",
		`count(span(), at_least = "2")`:                   "want int",
		`count(match("x"), exactly = 1)`:                  "want a selection such as span(",
		`span().child_of(1)`:                              "child_of: want a selection",
		`span() & 1`:                                      "unknown binary op",
		`match("x") & span()`:                             "does not join with a selection",
		`span() & match("x")`:                             "does not join with a selection",
		`span(attrs = {"o": var("x") * "a"})`:             "needs a number or a variable",
		`span(attrs = {"o": var("bad name")})`:            "a name is letters",
		`span(attrs = {"o": var("x") / 0})`:               "division by zero",
		`span(attrs = {"o": match(var("x"))})`:            "match",
		`span(name = "\xff")`:                             "",
		`[s for s in [span()] for i in range(9)][0].nope`: "no .nope",
	}
	for src, want := range cases {
		_, err := run(src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want it to contain %q", src, err, want)
		}
	}
}

// A selection cannot grow without a limit: doubling one in a loop would
// make a tree too large to write or evaluate in very few steps.
func TestASelectionHasALimitedSize(t *testing.T) {
	for _, value := range []string{`span()`, `match("x")`, `var("x")`} {
		op := map[string]string{`var("x")`: "+"}[value]
		if op == "" {
			op = "|"
		}
		src := "def f():\n  s = " + value + "\n  for i in range(60):\n    s = s " + op + " s\n  return s\nf()\n"
		_, err := sl.ExecFileOptions(&syntax.FileOptions{}, &sl.Thread{}, "t", src, selection.NewEnv().Builtins())
		if err == nil || !strings.Contains(err.Error(), "more than") {
			t.Errorf("doubling %s: %v", value, err)
		}
	}
}

// calls writes the builder calls that make a tree, as a person might: the
// arguments in any order, a bare value or eq(value), brackets that need
// not be there. It is not the canonical text; it shows that each tree has
// a builder form.
type calls struct{ t *rapid.T }

func (c calls) coin(what string) bool { return rapid.Bool().Draw(c.t, what) }

func (c calls) expr(e query.Expr) string {
	switch e := e.(type) {
	case query.Select:
		return c.selector(e)
	case query.Both:
		return "both(" + c.expr(e.L) + ", " + c.expr(e.R) + ")"
	case query.Either:
		return "(" + c.expr(e.L) + " | " + c.expr(e.R) + ")"
	case query.Inter:
		return "(" + c.expr(e.L) + " & " + c.expr(e.R) + ")"
	case query.Not:
		return "(~" + c.expr(e.X) + ")"
	case query.Child:
		return c.expr(e.Kid) + ".child_of(" + c.expr(e.Parent) + ")"
	case query.After:
		return c.expr(e.Next) + ".after(other = " + c.expr(e.Prev) + ")"
	case query.Above:
		return "(" + c.expr(e.X) + " << " + c.expr(e.Below) + ")"
	case query.Before:
		return c.expr(e.X) + ".before(" + c.expr(e.Later) + ")"
	case query.Within:
		return "within(" + c.expr(e.X) + ")"
	case query.Path:
		return "path(" + c.expr(e.X) + ")"
	case query.Between:
		return "between(end = " + c.expr(e.To) + ", start = " + c.expr(e.From) + ")"
	case query.Desc:
		return "(" + c.expr(e.Anc) + " >> " + c.expr(e.Kid) + ")"
	case query.Count:
		arg := map[query.Op]string{query.Ge: "at_least", query.Le: "at_most", query.Eq: "exactly"}[e.Op]
		return "count(" + c.expr(e.X) + ", " + arg + " = " + strconv.FormatInt(e.N, 10) + ")"
	}
	c.t.Fatalf("no builder call for %T", e)
	return ""
}

func (c calls) selector(e query.Select) string {
	args := map[string][]string{}
	var add func(p query.Pred)
	add = func(p query.Pred) {
		if and, ok := p.(query.PAnd); ok && fieldOf(and.L) != fieldOf(and.R) {
			add(and.L)
			add(and.R)
			return
		}
		f := fieldOf(p)
		v := c.matcher(p, true)
		switch {
		case f.Scope == "trace":
			args["trace_id"] = append(args["trace_id"], v)
		case f.Intrinsic:
			args[f.Name] = append(args[f.Name], v)
		case f.Scope == "resource":
			args["resource"] = append(args["resource"], strconv.Quote(f.Name)+": "+v)
		default:
			args["attrs"] = append(args["attrs"], strconv.Quote(f.Name)+": "+v)
		}
	}
	if e.Pred != nil {
		add(e.Pred)
	}
	var out []string
	for name, vs := range args {
		if name == "attrs" || name == "resource" {
			out = append(out, name+" = {"+strings.Join(rapid.Permutation(vs).Draw(c.t, "keys"), ", ")+"}")
			continue
		}
		if len(vs) != 1 {
			c.t.Fatalf("two conditions on %s", name)
		}
		out = append(out, name+" = "+vs[0])
	}
	slices.Sort(out)
	return e.Kind.String() + "(" + strings.Join(rapid.Permutation(out).Draw(c.t, "arguments"), ", ") + ")"
}

// fieldOf is the one field of a matcher's tree, and an empty field for a
// join of two fields.
func fieldOf(p query.Pred) query.Field {
	switch p := p.(type) {
	case *query.Cmp:
		return p.Field
	case query.Exists:
		return p.Field
	case query.PNot:
		return fieldOf(p.P)
	case query.PAnd:
		if l := fieldOf(p.L); l == fieldOf(p.R) {
			return l
		}
	case query.POr:
		return fieldOf(p.L)
	}
	return query.Field{}
}

func (c calls) matcher(p query.Pred, alone bool) string {
	switch p := p.(type) {
	case query.Exists:
		return "exists()"
	case query.PNot:
		if c.coin("three ~") {
			return "~~~(" + c.matcher(p.P, false) + ")"
		}
		return "~(" + c.matcher(p.P, false) + ")"
	case query.PAnd:
		return "(" + c.matcher(p.L, false) + " & " + c.matcher(p.R, false) + ")"
	case query.POr:
		return "(" + c.matcher(p.L, false) + " | " + c.matcher(p.R, false) + ")"
	case *query.Cmp:
		v := c.value(p.Value)
		switch p.Op {
		case query.Eq:
			if alone && p.Value.Kind != query.Bool && c.coin("a bare value") {
				return v
			}
			return "eq(" + v + ")"
		case query.Gt:
			if p.Value.Kind == query.Duration && c.coin("longer_than") {
				return "longer_than(" + v + ")"
			}
			return "gt(" + v + ")"
		case query.Ge:
			return "ge(" + v + ")"
		case query.Lt:
			return "lt(" + v + ")"
		case query.Le:
			return "le(" + v + ")"
		case query.Re:
			return "match(" + v + ")"
		case query.Contains:
			return "contains(" + v + ")"
		}
	}
	c.t.Fatalf("no matcher for %#v", p)
	return ""
}

func (c calls) value(v query.Value) string {
	switch v.Kind {
	case query.String, query.Ident:
		return strconv.Quote(v.S)
	case query.Int:
		return strconv.FormatInt(v.I, 10)
	case query.Float:
		return fmt.Sprintf("float(%q)", strconv.FormatFloat(v.F, 'g', -1, 64))
	case query.Bool:
		return map[bool]string{true: "True", false: "False"}[v.B]
	case query.Duration:
		return fmt.Sprintf("%q", fmt.Sprintf("%dns", v.I))
	}
	return c.arith(v.E)
}

func (c calls) arith(e *query.Expression) string {
	switch {
	case e.Var != "":
		return fmt.Sprintf("var(%q)", e.Var)
	case e.Num != nil:
		return c.value(*e.Num)
	}
	return "(" + c.arith(e.L) + " " + string(e.Op) + " " + c.arith(e.R) + ")"
}

type aTreeAndItsCalls struct {
	tree  query.Expr
	calls string
}

func anyTreeAndItsCalls(t *rapid.T) aTreeAndItsCalls {
	e := proptest.Query(t, proptest.Queries{Vars: true})
	return aTreeAndItsCalls{e, calls{t}.expr(e)}
}

// Each tree has a builder form: the calls written for a random tree make
// that tree, whatever the order of their arguments.
func TestPropEachTreeHasABuilderForm(t *testing.T) {
	proptest.Check(t, anyTreeAndItsCalls, func(t *rapid.T, g aTreeAndItsCalls) {
		got, err := tree(g.calls)
		if err != nil {
			t.Fatalf("%s: %v", g.calls, err)
		}
		if !proptest.SameQuery(got, g.tree) {
			t.Fatalf("%s made another tree:\n%#v\nwant\n%#v", g.calls, got, g.tree)
		}
	})
}

// aMatcher is a matcher on a field, and a run.
type aMatcherAndARun struct {
	kind   query.Kind
	field  string // name = or attrs = {"k": , up to the matcher
	close  string
	text   string
	events []domain.Event
}

func anyMatcherAndRun(t *rapid.T) aMatcherAndARun {
	pickOne := func(label string, vs ...string) string { return rapid.SampledFrom(vs).Draw(t, label) }
	arg := []struct{ open, close, class string }{
		{`span(name = `, `)`, "text"}, {`span(component = `, `)`, "text"},
		{`span(status = `, `)`, "status"}, {`span(duration = `, `)`, "duration"},
		{`span(attrs = {"k": `, `})`, "any"}, {`span(attrs = {"n": `, `})`, "any"},
		{`span(attrs = {"none": `, `})`, "any"}, {`span(resource = {"svc": `, `})`, "any"},
		{`log(body = `, `)`, "text"}, {`log(severity = `, `)`, "number"},
		{`log(severity_text = `, `)`, "text"}, {`log(attrs = {"n": `, `})`, "any"},
	}
	a := arg[rapid.IntRange(0, len(arg)-1).Draw(t, "field")]
	leaves := map[string][]string{
		"text":     {`eq("GET")`, `match("q.*")`, `contains("o")`, `glob("*o*")`, `ge("b")`, `exists()`},
		"status":   {`eq("ok")`, `eq("error")`, `exists()`},
		"duration": {`longer_than("100ms")`, `le("300ms")`, `eq("50ms")`, `exists()`},
		"number":   {`eq(9)`, `ge(10)`, `lt(9.5)`, `exists()`},
		"any":      {`eq("a")`, `eq(2)`, `gt(1)`, `eq(True)`, `match("[a-z]")`, `le(1.5)`, `exists()`},
	}[a.class]
	m := pickOne("matcher", leaves...)
	switch rapid.IntRange(0, 3).Draw(t, "joined") {
	case 0:
		m = "(" + m + " & " + pickOne("other", leaves...) + ")"
	case 1:
		m = "(" + m + " | " + pickOne("other", leaves...) + ")"
	case 2:
		m = "~" + m
	}
	kind := query.KindSpan
	if strings.HasPrefix(a.open, "log") {
		kind = query.KindLog
	}
	return aMatcherAndARun{kind: kind, field: a.open, close: a.close, text: m, events: proptest.Events(t, proptest.Shape{Awkward: true})}
}

// "~m matches each record that m does not match", also one that does not
// have the field; and ~~m is m.
func TestPropNotAMatcherHoldsWhereTheMatcherDoesNot(t *testing.T) {
	proptest.Check(t, anyMatcherAndRun, func(rt *rapid.T, g aMatcherAndARun) {
		m := mustTree(t, g.field+g.text+g.close)
		notM := mustTree(t, g.field+"~"+g.text+g.close)
		notNotM := mustTree(t, g.field+"~~"+g.text+g.close)

		if !proptest.SameQuery(m, notNotM) {
			rt.Fatalf("~~%s is another tree", g.text)
		}
		forest := proptest.Forest(g.events)
		one := func(what string, with, without bool) {
			if with == without {
				rt.Fatalf("%s: %s is %t, and with ~ %t\nevents:\n%s", what, g.text, with, without, proptest.Describe(g.events))
			}
		}
		if g.kind == query.KindLog {
			for l := range forest.Logs() {
				one("log "+l.ID, query.MatchesLog(m, l), query.MatchesLog(notM, l))
			}
			return
		}
		for sp := range forest.Spans() {
			one("span "+sp.ID, query.Matches(m, sp), query.Matches(notM, sp))
		}
	})
}

// The fields of a run that the builders name, one record each: a check
// that each keyword reads its own field.
func TestKeywordsReadTheirFields(t *testing.T) {
	str := domain.StringValue
	sp := &projection.Span{TraceID: "T", ID: "s", Name: "N", Component: "C", Kind: domain.SpanKindServer, Status: domain.SpanStatusError,
		Start: proptest.T0, End: proptest.T0.Add(time.Second),
		Attributes: []domain.Attr{{Key: "a", Value: str("A")}},
		Resource:   []domain.Attr{{Key: "service.name", Value: str("S")}, {Key: "r", Value: str("R")}}}
	l := &projection.Log{ID: "l", TraceID: "T", Body: "B", Source: domain.SourceOTLP, SeverityNumber: 17, SeverityText: "ERROR",
		Attributes: []domain.Attr{{Key: "a", Value: str("A")}}}
	for _, src := range []string{
		`span(name = "N")`, `span(component = "C")`, `span(kind = "server")`, `span(status = "error")`, `span(duration = "1s")`,
		`span(trace_id = "T")`, `span(service = "S")`, `span(resource = {"r": "R"})`, `span(attrs = {"a": "A"})`,
	} {
		if !query.Matches(mustTree(t, src), sp) {
			t.Errorf("%s does not match", src)
		}
	}
	for _, src := range []string{
		`log(body = "B")`, `log(source = "otlp")`, `log(severity = 17)`, `log(severity_text = "ERROR")`, `log(trace_id = "T")`, `log(attrs = {"a": "A"})`,
	} {
		if !query.MatchesLog(mustTree(t, src), l) {
			t.Errorf("%s does not match", src)
		}
	}
}
