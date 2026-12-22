package starlark_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/syntax"
	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// One output of each stage and each view, and its text.
func TestFormatOutput(t *testing.T) {
	const q = `span(name = "a") >> span()`
	check := func(c plan.Check) plan.View { return plan.View{Kind: plan.ViewCheck, Check: &c} }
	stage := func(s ...plan.Stage) plan.Output {
		return plan.Output{Stages: s, View: plan.View{Kind: plan.ViewTree}}
	}
	for want, o := range map[string]plan.Output{
		`attrs("db.*,-db.password") | tree()`:        stage(plan.Stage{Kind: plan.StageAttrs, Globs: "db.*,-db.password"}),
		`attrs() | tree()`:                           stage(plan.Stage{Kind: plan.StageAttrs}),
		`no_attrs() | tree()`:                        stage(plan.Stage{Kind: plan.StageNoAttrs}),
		`where(` + q + `) | tree()`:                  stage(plan.Stage{Kind: plan.StageWhere, Query: q}),
		`where(` + q + `) | no_attrs() | tree()`:     stage(plan.Stage{Kind: plan.StageWhere, Query: q}, plan.Stage{Kind: plan.StageNoAttrs}),
		`stream()`:                                   {View: plan.View{Kind: plan.ViewStream}},
		`tree()`:                                     {View: plan.View{Kind: plan.ViewTree}},
		`graph()`:                                    {View: plan.View{Kind: plan.ViewGraph}},
		`snapshot("tree", "graph")`:                  {View: plan.View{Kind: plan.ViewSnapshot, Sections: []string{"tree", "graph"}}},
		`snapshot("tree", logs = True)`:              {View: plan.View{Kind: plan.ViewSnapshot, Sections: []string{"tree"}, Logs: true}},
		`table(` + q + `, columns = ["name", "id"])`: {View: plan.View{Kind: plan.ViewTable, Select: q, Columns: []string{"name", "id"}}},

		`never(` + q + `)`:                                      {View: check(plan.Check{Kind: plan.CheckNever, Select: q, Name: `never(` + q + `)`})},
		`some(` + q + `, name = "it \"runs\"")`:                 {View: check(plan.Check{Kind: plan.CheckSome, Select: q, Name: `it "runs"`})},
		`at_most(3, ` + q + `)`:                                 {View: check(plan.Check{Kind: plan.CheckCount, Select: q, Count: &plan.Count{Op: "at_most", N: 3}})},
		`always(span(), ` + q + `, name = "n")`:                 {View: check(plan.Check{Kind: plan.CheckAlways, Anchor: "span()", Select: q, Name: "n"})},
		`every(span(), has = ` + q + `)`:                        {View: check(plan.Check{Kind: plan.CheckEvery, Anchor: "span()", Select: q})},
		`every(span(), has = exactly(1, ` + q + `))`:            {View: check(plan.Check{Kind: plan.CheckEvery, Anchor: "span()", Select: q, Count: &plan.Count{Op: "exactly", N: 1}})},
		`every(span(), has = exactly(1, span()), name = "one")`: {View: check(plan.Check{Kind: plan.CheckEvery, Anchor: "span()", Select: "span()", Count: &plan.Count{Op: "exactly", N: 1}, Name: "one"})},
	} {
		if got := starlark.FormatOutput(o); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// remake compiles the text of an output with the trigger and the sink of
// the output, as a pane gives them.
func remake(o plan.Output) (plan.Output, string, error) {
	text := starlark.FormatOutput(o)
	src := text
	if o.View.Kind != plan.ViewCheck {
		src += " | " + string(o.Emit)
		if o.Sink.Kind == plan.SinkTUI {
			src += ` | pane("p")`
		} else {
			src += " | stdout"
		}
	}
	p, err := starlark.Compile(src, ".", io.Discard)
	if err != nil {
		return plan.Output{}, text, err
	}
	return p.Outputs[0], text, nil
}

func sameProgram(t fataler, o plan.Output) {
	got, text, err := remake(o)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	if !reflect.DeepEqual(got.Stages, o.Stages) || !reflect.DeepEqual(got.View, o.View) {
		t.Fatalf("%s makes %+v %+v,\nwant %+v %+v", text, got.Stages, got.View, o.Stages, o.View)
	}
}

// anyText is a string that a user can give: quotes, newlines, other
// scripts.
func anyText(t *rapid.T, label string) string {
	return rapid.OneOf(rapid.String(), rapid.SampledFrom([]string{`"`, `\`, "a\nb", `", exit)`, "é…", "and", "x or y"})).Draw(t, label)
}

// anyOutput is a valid output of any stages and any view.
func anyOutput(t *rapid.T) plan.Output {
	q := func() string { return selection.Format(proptest.AnyQuery(t)) }
	o := plan.Output{Emit: plan.Final, Sink: plan.Sink{Kind: plan.SinkStdout}}
	for range rapid.IntRange(0, 3).Draw(t, "stages") {
		o.Stages = append(o.Stages, rapid.SampledFrom([]func() plan.Stage{
			func() plan.Stage { return plan.Stage{Kind: plan.StageNoAttrs} },
			func() plan.Stage { return plan.Stage{Kind: plan.StageWhere, Query: q()} },
			func() plan.Stage {
				return plan.Stage{Kind: plan.StageAttrs, Globs: rapid.SampledFrom([]string{"", "db.*", "a,-b", "k\"x", "**"}).Draw(t, "globs")}
			},
		}).Draw(t, "stage")())
	}
	switch o.View.Kind = rapid.SampledFrom([]string{plan.ViewTree, plan.ViewGraph, plan.ViewStream, plan.ViewSnapshot, plan.ViewTable, plan.ViewCheck}).Draw(t, "view"); o.View.Kind {
	case plan.ViewSnapshot:
		o.View.Sections = rapid.SampledFrom([][]string{{"tree"}, {"graph"}, {"tree", "graph"}}).Draw(t, "sections")
		o.View.Logs = rapid.Bool().Draw(t, "logs")
	case plan.ViewTable:
		o.View.Select = q()
		o.View.Columns = rapid.SliceOfN(rapid.SampledFrom([]string{"name", "duration", "trace_id", "attrs.a b", `attrs.k"`, "resource.host.name"}), 1, 4).Draw(t, "columns")
	case plan.ViewCheck:
		o.Stages = nil // a check has none
		p, err := starlark.Compile(anyCheckCall(t), ".", io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		o = p.Outputs[0]
		if name := anyText(t, "name"); name != "" && rapid.Bool().Draw(t, "named") {
			o.View.Check.Name = name
		}
	}
	switch o.View.Kind {
	case plan.ViewTree, plan.ViewGraph:
		o.Emit, o.Sink = plan.Tick, plan.Sink{Kind: plan.SinkTUI, Pane: "p"}
	case plan.ViewStream:
		if rapid.Bool().Draw(t, "in a pane") {
			o.Emit, o.Sink = plan.Tick, plan.Sink{Kind: plan.SinkTUI, Pane: "p"}
		} else {
			o.Emit = plan.Each
		}
	}
	return o
}

// "For a random valid output, the text from FormatOutput compiles to the
// same stages and view."
func TestPropAnOutputIsItsText(t *testing.T) {
	proptest.Check(t, anyOutput, func(t *rapid.T, o plan.Output) {
		if err := (plan.Plan{Outputs: []plan.Output{o}}).Validate(); err != nil {
			t.Skip(err)
		}
		sameProgram(t, o)
	})
}

// Each output of the plan goldens, those of the flags included, has a
// program that makes it.
func TestThePlanGoldensHavePrograms(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json")
	flags, _ := filepath.Glob("../../../cmd/praytel/internal/args/testdata/plans/*.json")
	if len(files) == 0 || len(flags) == 0 {
		t.Fatal("no goldens")
	}
	for _, f := range slices.Concat(files, flags) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var p plan.Plan
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		for _, o := range p.Outputs {
			sameProgram(t, o)
		}
	}
}

// FuzzFormatOutput gives the parts of an output any text: what
// FormatOutput writes is one expression without and, or and not.
func FuzzFormatOutput(f *testing.F) {
	f.Add("db.*", "a check", "attrs.k", `span(name = "a")`)
	f.Add(`") or tree("`, "not \"x\" and y", "attrs.a or b", `~span() | log(body = "x and y")`)
	f.Add("0", "\x94", "0", "log()") // not UTF-8
	f.Fuzz(func(t *testing.T, globs, name, column, query string) {
		e, err := selection.Parse(query)
		if err != nil {
			t.Skip()
		}
		q := selection.Format(e)
		for _, o := range []plan.Output{
			{Stages: []plan.Stage{{Kind: plan.StageAttrs, Globs: globs}, {Kind: plan.StageWhere, Query: q}}, View: plan.View{Kind: plan.ViewTree}},
			{View: plan.View{Kind: plan.ViewTable, Select: q, Columns: []string{column}}},
			{View: plan.View{Kind: plan.ViewCheck, Check: &plan.Check{Kind: plan.CheckNever, Select: q, Name: name}}},
			{View: plan.View{Kind: plan.ViewCheck, Check: &plan.Check{Kind: plan.CheckEvery, Anchor: q, Select: q, Name: name, Count: &plan.Count{Op: "at_least", N: 1}}}},
		} {
			text := starlark.FormatOutput(o)
			expr, err := (&syntax.FileOptions{}).ParseExpr("program", text, 0)
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			syntax.Walk(expr, func(n syntax.Node) bool {
				switch n := n.(type) {
				case *syntax.BinaryExpr:
					if n.Op == syntax.AND || n.Op == syntax.OR {
						t.Fatalf("%s has %s", text, n.Op)
					}
				case *syntax.UnaryExpr:
					if n.Op == syntax.NOT {
						t.Fatalf("%s has not", text)
					}
				}
				return true
			})
			if strings.Contains(text, "\n") {
				t.Fatalf("%q is more than one line", text)
			}
		}
	})
}
