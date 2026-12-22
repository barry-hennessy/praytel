package starlark_test

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/syntax"
	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/selection"
)

func TestCompilePane(t *testing.T) {
	p, err := starlark.CompilePane("bad = span(status = \"error\")\nseen = bad\nwhere(seen) | tree()", ".", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Outputs) != 1 || p.Outputs[0].Stages[0].Query != `span(status = "error")` {
		t.Fatalf("outputs %+v", p.Outputs)
	}
	if got := p.Names(); !slices.Equal(got, []string{"bad", "seen"}) {
		t.Fatalf("names %q", got)
	}
	if e, err := p.Filter("bad & span()"); err != nil || selection.Format(e) != `span(status = "error") & span()` {
		t.Fatalf("%v, %v", e, err)
	}
	p, err = starlark.CompilePane("for n in [\"a\", \"b\"]:\n    every(span(name = n), has = span())", ".", io.Discard)
	if err != nil || len(p.Outputs) != 2 {
		t.Fatalf("%+v, %v", p, err)
	}
}

// load() gives two panes the same names, and a search can use them.
func TestCompilePaneLoads(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"lib.star":   "bad = span(status = \"error\")\ndef broken():\n    return span(nope = 1)\n",
		"twice.star": "x = 1\nx = 2\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := starlark.CompilePane("load(\"lib.star\", \"bad\")\nwhere(bad) | tree()", dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Filter("bad"); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"load(\"lib.star\", \"broken\")\nwhere(broken()) | tree()": "lib.star:3:16: span: unexpected keyword argument \"nope\"",
		"load(\"twice.star\", \"x\")\ntree()":                      "twice.star:2:1: cannot reassign global x",
	} {
		_, err = starlark.CompilePane(text, dir, io.Discard)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %s", err, want)
		}
	}
}

// The value of a pane program is what output() of the same text declares.
func TestPropAPaneShowsWhatAFileDeclares(t *testing.T) {
	given := func(t *rapid.T) string {
		sel := selection.Format(proptest.AnyQuery(t))
		return rapid.SampledFrom([]string{
			"never(" + sel + ")\nsome(" + sel + ")",
			"where(" + sel + ") | tree()",
			"where(" + sel + ") | graph()",
			"where(" + sel + ") | table(span(), columns = [\"name\"])",
		}).Draw(t, "program")
	}
	proptest.Check(t, given, func(t *rapid.T, text string) {
		pane, err := starlark.CompilePane(text, ".", io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		file := text
		if !strings.Contains(text, "\n") {
			file = "output(" + text + ` | tick | pane("p"))`
		}
		p, err := starlark.Compile(file, ".", io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if len(pane.Outputs) != len(p.Outputs) {
			t.Fatalf("%s: %d outputs, the file has %d", text, len(pane.Outputs), len(p.Outputs))
		}
		for i, o := range pane.Outputs {
			if !reflect.DeepEqual(o.Stages, p.Outputs[i].Stages) || !reflect.DeepEqual(o.View, p.Outputs[i].View) {
				t.Fatalf("%s: the pane shows %+v, the file declares %+v", text, o, p.Outputs[i])
			}
		}
	})
}

func TestNeedsMore(t *testing.T) {
	for text, want := range map[string]bool{
		"":                         false,
		"tree()":                   false,
		"tree(":                    true,
		"tree() # (":               false,
		`x = "("`:                  false,
		`x = "\"("`:                false,
		`x = '('`:                  false,
		`x = """a`:                 true,
		"x = \"\"\"a\n(\"\"\"":     false,
		`x = "a`:                   false, // an error, which more lines do not mend
		"def f():":                 true,
		"def f(): # why":           true,
		"def f():\n    return 1":   false,
		"x = 1 + \\":               true,
		"[1, {2: (3,":              true,
		"tree())":                  false,
		`span(attrs = {"a": 1})`:   false,
		"span(attrs = {\"a\": 1},": true,
	} {
		if got := starlark.NeedsMore(text); got != want {
			t.Errorf("%q: %t, want %t", text, got, want)
		}
	}
}

// FuzzPaneProgram types any text: it gives a program or an error of one
// line, and a complete program is never taken for one that goes on.
func FuzzPaneProgram(f *testing.F) {
	for _, s := range []string{
		"tree()", "x = span()\nwhere(x) | tree()", "never(span())", "for x in [1]:\n  never(span())",
		"span() and span()", "output(tree())", "def f():\n  return (\n1)\ntree()", `x = r"\""`, "'''a'''",
		"x = '\\\n'\ntree()", "tree(\\\n)", "tree(]",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if strings.Contains(text, "load") {
			t.Skip("load reads files")
		}
		if strings.Contains(text, "\x00") {
			t.Skip("the scanner takes it for the end")
		}
		if typed, words := starlark.Complete(text, text, nil, starlark.Keys{Attrs: []string{"é", text}}); typed > len(text) {
			t.Fatalf("%q: completes %d bytes: %q", text, typed, words)
		}
		opts := &syntax.FileOptions{TopLevelControl: true, Set: true, While: true, Recursion: true}
		if _, err := opts.Parse("", text, 0); err == nil && starlark.NeedsMore(text) {
			t.Fatalf("%q is complete", text)
		}
		p, err := starlark.CompilePane(text, ".", io.Discard)
		if err != nil {
			if strings.Contains(err.Error(), "\n") {
				t.Fatalf("%q: the error is more than one line: %q", text, err)
			}
			return
		}
		if len(p.Outputs) == 0 {
			t.Fatalf("%q shows nothing", text)
		}
		if file, err := p.File("p", "."); err != nil {
			// A program that runs is refused only for a value of one run.
			if !strings.HasSuffix(err.Error(), "another run has another one") {
				t.Fatalf("%q: %v", text, err)
			}
		} else if _, err := starlark.Compile(file, ".", io.Discard); err != nil {
			t.Fatalf("%q: the file\n%s\n%v", text, file, err)
		}
	})
}
