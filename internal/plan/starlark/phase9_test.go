package starlark_test

import (
	"io"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
)

func TestExpressionBuilderErrors(t *testing.T) {
	cases := map[string]string{
		`span(attrs = {"o": var("x") * 2})`:    `nothing binds var("x")`,
		`span(duration = longer_than("soon"))`: "longer_than",
		`span(attrs = {"o": var("x") * "a"})`:  "needs a number or a variable",
		`span(attrs = {"o": var("bad name")})`: "a name is letters",
	}
	for sel, want := range cases {
		_, err := whereQuery(t, sel)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error %v, want it to contain %q", sel, err, want)
		}
	}
}

func TestPropertyCheckAndTable(t *testing.T) {
	src := `
x = var("x")
every(span(attrs = {"test.name": "TestDouble", "input": x}), has = span(attrs = {"output": x * 2}))
output(table(span(name = "test.TestDouble"), columns = ["attrs.input", "duration"]) | final | stdout)
`
	p, err := starlark.Compile(src, t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Outputs) != 2 {
		t.Fatalf("%d outputs", len(p.Outputs))
	}
	c := p.Outputs[0].View.Check
	if c == nil || c.Kind != plan.CheckEvery || !strings.Contains(c.Select, `var("x") * 2`) || !strings.Contains(c.Anchor, `"input": var("x")`) {
		t.Fatalf("check %+v", c)
	}
	tv := p.Outputs[1].View
	if tv.Kind != plan.ViewTable || len(tv.Columns) != 2 {
		t.Fatalf("table %+v", tv)
	}
	if _, err := starlark.Compile(`table(span(), columns = ["span:name"]) | final | stdout`, t.TempDir(), io.Discard); err == nil || !strings.Contains(err.Error(), `did you mean "name"?`) {
		t.Fatalf("a column in the old form: %v", err)
	}
}
