package starlark_test

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
)

// whereQuery compiles `where(sel) | snapshot("tree") | final | stdout` and
// returns the where stage's query.
func whereQuery(t *testing.T, sel string) (string, error) {
	t.Helper()
	p, err := starlark.Compile(`where(`+sel+`) | snapshot("tree") | final | stdout`, t.TempDir(), io.Discard)
	if err != nil {
		return "", err
	}
	st := p.Outputs[0].Stages[0]
	if st.Kind != plan.StageWhere {
		t.Fatalf("stage %+v", st)
	}
	return st.Query, nil
}

// The plan holds the canonical text of a selection, however it was written.
func TestThePlanHoldsCanonicalText(t *testing.T) {
	cases := map[string]string{ // as written → in the plan
		`span(name = "GET /")`:                                            `span(name = "GET /")`,
		`span(status = "error", service = "checkout")`:                    `span(service = "checkout", status = "error")`,
		`span(attrs = {"rows": 3, "db.system": "pg"})`:                    `span(attrs = {"db.system": "pg", "rows": 3})`,
		`span(name = glob("orders*"))`:                                    `span(name = match("orders.*"))`,
		`span(name = "a") & (~span(name = "b"))`:                          `span(name = "a") & ~span(name = "b")`,
		`span(name = "q").child_of(other = span())`:                       `span(name = "q").child_of(span())`,
		`[span(name = n) for n in ["a", "b"]][1]`:                         `span(name = "b")`,
		`span(attrs = {"i": var("x")}) >> span(attrs = {"o": -var("x")})`: `span(attrs = {"i": var("x")}) >> span(attrs = {"o": 0 - var("x")})`,
	}
	for src, want := range cases {
		got, err := whereQuery(t, src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if got != want {
			t.Fatalf("%s\n got %s\nwant %s", src, got, want)
		}
	}
}

// The errors of the builders themselves are internal/selection's.
func TestWhereNeedsASelection(t *testing.T) {
	cases := map[string]string{
		`span(status = "broken")`: "want one of",
		`42`:                      "where: want a selection such as span(",
		`"span()"`:                "where: a query is not text: make a selection such as span(name = \"GET\"",
		`span().child_of("x")`:    "child_of: a query is not text",
		`match("x")`:              "where: want a selection such as span(",
	}
	for sel, want := range cases {
		_, err := whereQuery(t, sel)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error %v, want it to contain %q", sel, err, want)
		}
	}
	for _, src := range []string{`span() | stream() | each | stdout`, `stream() | span()`} {
		_, err := starlark.Compile(src, t.TempDir(), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "use where(selection)") {
			t.Fatalf("piping a selection: %v", err)
		}
	}
}

func TestStreamWhereNeedsSingleLogs(t *testing.T) {
	if _, err := starlark.Compile(`where(log(source = "stderr")) | stream() | each | stdout`, t.TempDir(), io.Discard); err != nil {
		t.Fatalf("a log query on the stream: %v", err)
	}
	_, err := starlark.Compile(`where(span(name = "x") >> log()) | stream() | each | stdout`, t.TempDir(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the stream can only keep logs one at a time") {
		t.Fatalf("a structural query on the stream: %v", err)
	}
}

// A lens is a function from a selection to a larger one. From a module it
// makes the same plan as the same lens in place.
func TestALensFromAModuleIsTheLensInPlace(t *testing.T) {
	const lens = "def with_callers(m):\n    return m | span() << m\n"
	const use = "output(where(with_callers(span(status = \"error\"))) | tree() | final | stdout)\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lenses.star"), []byte(lens), 0o600); err != nil {
		t.Fatal(err)
	}
	inPlace, err := starlark.Compile(lens+use, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := starlark.Compile("load(\"lenses.star\", \"with_callers\")\n"+use, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(inPlace, loaded) {
		t.Fatalf("in place %+v\nloaded   %+v", inPlace, loaded)
	}
	if got, want := loaded.Outputs[0].Stages[0].Query, `span(status = "error") | span() << span(status = "error")`; got != want {
		t.Fatalf("the plan holds %s, want %s", got, want)
	}
}
