package starlark_test

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/selection"
)

func fileOf(text, name string) (string, error) {
	p, err := starlark.CompilePane(text, ".", io.Discard)
	if err != nil {
		return "", err
	}
	return p.File(name, ".")
}

func TestFile(t *testing.T) {
	for text, want := range map[string]string{
		"tree()": "output(tree() | tick | pane(\"p\"))\n",
		"# Why.\nbad = span(status = \"error\")\n\nwhere(bad) | tree()  # shown": "# Why.\nbad = span(status = \"error\")\n\noutput(where(bad) | tree() | tick | pane(\"p\"))  # shown\n",
		"table(\n    span(),\n    columns = [\"name\"],\n)":                      "output(table(\n    span(),\n    columns = [\"name\"],\n) | tick | pane(\"p\"))\n",
		"x = 'é'; tree() if x else graph()":                                      "x = 'é'; output((tree() if x else graph()) | tick | pane(\"p\"))\n",
		"never(span())\nsome(log(), name = \"logs\")":                            "never(span())\nsome(log(), name = \"logs\")\n",
		"[never(span(name = n)) for n in [\"a\", \"b\"]]":                        "[never(span(name = n)) for n in [\"a\", \"b\"]]\n",
	} {
		got, err := fileOf(text, "p")
		if err != nil || got != want {
			t.Errorf("%s: %v\n%s\nwant\n%s", text, err, got, want)
		}
	}
}

func TestFileRefusesWhatOneRunHas(t *testing.T) {
	const (
		trace = "4bf92f3577b34da6a3ce929d0e0e4736"
		uuid  = "123e4567-e89b-12d3-a456-426614174000"
	)
	refused := map[string]string{
		`where(span(trace_id = "abc")) | tree()`:                                      `"abc" is a value of trace_id`,
		`where(span(attrs = {"t": "` + trace + `"})) | tree()`:                        `"` + trace + `" is a trace ID`,
		`where(span(attrs = {"t": "00-` + trace + `-00f067aa0ba902b7-01"})) | tree()`: `"` + trace + `" is a trace ID`,
		`where(log(body = contains("span 00F067AA0BA902B7"))) | tree()`:               `"00F067AA0BA902B7" is a span ID`,
		`never(span(name = "GET /users/` + uuid + `"))`:                               `"` + uuid + `" is an ID`,
		`never(log(body = contains("2026-12-22T10:11:12.5Z")))`:                       `"2026-12-22T10:11:12.5Z" is a timestamp`,
		`never(log(body = contains("at 1766398272")))`:                                `"1766398272" is a timestamp`,
		`never(span(attrs = {"at": ge(1766398272123)}))`:                              `1766398272123 is a timestamp`,
		`never(span(attrs = {"process.pid": 42}))`:                                    `42 is a value of process.pid`,
		`never(span(resource = {"service.instance.id": contains("a")}))`:              `"a" is a value of service.instance.id`,
		"id = \"4bf92f3577b34da6\" + \"a3ce929d0e0e4736\"\nnever(span(name = id))":    `"4bf92f3577b34da6" is a span ID`,
		"id = \"4bf92f35\" * 4\nnever(span(name = id))":                               `"4bf92f354bf92f354bf92f354bf92f35" is a trace ID`,
	}
	for text, want := range refused {
		if got, err := fileOf(text, "p"); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %q, %v; want %s", text, got, err, want)
		}
	}
	for _, text := range []string{
		`never(span(attrs = {"process.pid": exists()}))`,
		`every(span(attrs = {"process.pid": var("p")}), has = span(attrs = {"process.pid": var("p")}))`,
		`never(span(attrs = {"size": 1073741824}))`,
		`never(span(attrs = {"size": 2147483648}))`,
		`never(span(name = "deadbeef"))`,
		`never(log(body = "version 2026-12-22"))`,
	} {
		if _, err := fileOf(text, "p"); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// A module that changed since the program ran makes something else.
func TestFileAfterAModuleChanged(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.star")
	write := func(text string) {
		if err := os.WriteFile(lib, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`s = span(name = "a")`)
	p, err := starlark.CompilePane("load(\"lib.star\", \"s\")\nnever(s)", dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.File("p", dir); err != nil {
		t.Fatal(err)
	}
	write(`s = span(name = "b")`)
	if _, err := p.File("p", dir); err == nil {
		t.Fatal("wrote a program that shows something else")
	}
}

// aProgram is the text of a random pane program: names, comments, and
// layouts of its last expression.
func aProgram(t *rapid.T) string {
	sel := selection.Format(proptest.AnyQuery(t))
	last := rapid.SampledFrom([]string{
		"where(s) | tree()", "(where(s)\n  | graph())", "where(s) | snapshot(\"tree\", logs = True)",
		"table(s, columns = [\n  \"name\", \"attrs.k\"])", "tree() if s == 1 else where(s) | graph()",
		"no_attrs() | tree()", "never(s)", "some(s, name = \"é\")\nevery(span(), has = at_most(2, s))", "[never(s), exactly(1, s)]",
		"def f(x):\n    x = x & span()\n    return where(x) | tree()\nf(s)",
	}).Draw(t, "last")
	return rapid.SampledFrom([]string{"", "# é\n", "\n\n", "x = 'é'; "}).Draw(t, "head") + "s = " + sel + "\n" + last +
		rapid.SampledFrom([]string{"", "\n", "  # (", " ;", "\n\n# end\n"}).Draw(t, "tail")
}

// "For a random pane program, the file from :w compiles to a plan with the
// same stages and view, or the same checks."
func TestPropAFileIsItsPane(t *testing.T) {
	proptest.Check(t, aProgram, func(t *rapid.T, text string) {
		pane, err := starlark.CompilePane(text, ".", io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		file, err := pane.File("a \"pane\"", ".")
		if err != nil && strings.HasSuffix(err.Error(), "another run has another one") {
			t.Skip(err)
		}
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		p, err := starlark.Compile(file, ".", io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if !slices.EqualFunc(p.Outputs, pane.Outputs, func(a, b plan.Output) bool {
			return reflect.DeepEqual(a.Stages, b.Stages) && reflect.DeepEqual(a.View, b.View)
		}) {
			t.Fatalf("the pane shows %+v, the file\n%s\ndeclares %+v", pane.Outputs, file, p.Outputs)
		}
		if v := p.Outputs[0].View; v.Kind != plan.ViewCheck && (p.Outputs[0].Sink.Pane != "a \"pane\"" || p.Outputs[0].Emit != plan.Tick) {
			t.Fatalf("output %+v", p.Outputs[0])
		}
	})
}

func TestComplete(t *testing.T) {
	keys := starlark.Keys{Attrs: []string{"card.type", "card.brand", "http.route"}, Resource: []string{"host.name"}}
	for _, c := range []struct {
		before string // the cursor is at its end
		after  string
		typed  int
		want   []string
	}{
		{"tab", "", 3, []string{"table"}},
		{"where(wit", ")", 3, []string{"within"}},
		{"where(span(name = matc", "))", 4, []string{"match"}},
		{"where(span(name = con", "))", 3, []string{"contains"}},
		{"slow = span()\nwhere(sl", ") | tree()", 2, []string{"slow"}},
		{"def slower(x):\n    return x\nfor slot in []:\n    pass\nsl", "", 2, []string{"slot", "slower"}},
		{"where(bef", ") | tree()\n", 3, []string{"before_run"}},
		{"where(span(attrs = {\"card", "", 4, []string{"card.brand", "card.type"}},
		{"where(span(attrs = {\"a\": 1, 'h", "", 1, []string{"http.route"}},
		{"where(span(resource={\"", "", 0, []string{"host.name"}},
		{"where(span(attrs = {\"card.type\": \"ca", "", 2, nil}, // a value
		{"where(span(name = \"ta", "", 2, nil},
		{"attrs(\"http.route -card.t", "", 6, []string{"card.type"}},
		{"table(span(), columns = [\"name\", \"attrs.c", "", 7, []string{"attrs.card.brand", "attrs.card.type"}},
		{"table(span(), columns = [\"trace_d", "", 7, []string{"trace_duration"}},
		{"tree() # tab", "", 0, nil},
		{"x.tab", "", 0, nil},
		{"", "", 0, nil},
		{"outp", "", 4, nil},
		{"tree", "", 4, nil},
	} {
		typed, words := starlark.Complete(c.before, c.before+c.after, []string{"before_run"}, keys)
		if typed != c.typed || !slices.Equal(words, c.want) {
			t.Errorf("%q: %d %q, want %d %q", c.before, typed, words, c.typed, c.want)
		}
	}
}
