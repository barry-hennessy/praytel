package starlark_test

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// These property tests state rules of design/PIPELINE.md about --execute,
// and check them on generated scripts. Each is written as
// proptest.Check(t, setup, test): the setup function above a test draws
// its case, and the test runs the code and then checks the result.

// anyCheckCall is a check over any selections, as canonical text.
func anyCheckCall(t *rapid.T) string {
	sel := func() string { return selection.Format(proptest.AnyQuery(t)) }
	n := rapid.IntRange(0, 9).Draw(t, "n")
	switch kind := rapid.SampledFrom([]string{"never", "some", "at_least", "at_most", "exactly", "every", "every count", "always"}).Draw(t, "check"); kind {
	case "never", "some":
		return fmt.Sprintf("%s(%s)", kind, sel())
	case "every":
		return fmt.Sprintf("every(%s, has = %s)", sel(), sel())
	case "every count":
		return fmt.Sprintf("every(%s, has = at_most(%d, %s))", sel(), n, sel())
	case "always":
		return fmt.Sprintf("always(%s, ~%s)", sel(), "span()") // ~ never selects logs
	default:
		return fmt.Sprintf("%s(%d, %s)", kind, n, sel())
	}
}

// "A plan is Starlark text. You can copy a check from --print-plan into a
// script": the name of a check without one of its own is the call that
// makes it, and its selections are expressions.
func TestPropACheckNamesTheCallThatMakesIt(t *testing.T) {
	proptest.Check(t, anyCheckCall, func(rt *rapid.T, call string) {
		p, err := starlark.Compile(call, t.TempDir(), io.Discard)
		if err != nil {
			rt.Fatalf("%s: %v", call, err)
		}
		sameWhenCopied(rt, p)
		if name := p.Outputs[0].View.Check.Name; name != call {
			rt.Fatalf("%s is named %s", call, name)
		}
	})
}

type fataler interface{ Fatalf(string, ...any) }

// sameWhenCopied compiles the selections and check names of a plan and
// wants the plan's own outputs back.
func sameWhenCopied(t fataler, p plan.Plan) {
	compile := func(src string) plan.Output {
		q, err := starlark.Compile(src, ".", io.Discard)
		if err != nil {
			t.Fatalf("%s, copied from a plan: %v", src, err)
		}
		if len(q.Outputs) != 1 {
			t.Fatalf("%s makes %d outputs", src, len(q.Outputs))
		}
		return q.Outputs[0]
	}
	for _, o := range p.Outputs {
		for _, s := range o.Stages {
			if s.Kind != plan.StageWhere {
				continue
			}
			if got := compile("where(" + s.Query + ") | tree() | final | stdout").Stages[0]; got != s {
				t.Fatalf("where(%s) makes %+v", s.Query, got)
			}
		}
		if o.View.Kind == plan.ViewTable {
			if got := compile("table(" + o.View.Select + `, columns = ["name"]) | final | stdout`).View.Select; got != o.View.Select {
				t.Fatalf("table(%s) makes %s", o.View.Select, got)
			}
		}
		c := o.View.Check
		if c == nil {
			continue
		}
		if strings.HasPrefix(c.Name, c.Kind+"(") || (c.Kind == plan.CheckCount && strings.HasPrefix(c.Name, c.Count.Op+"(")) {
			if got := compile(c.Name); !reflect.DeepEqual(got, o) {
				t.Fatalf("%s makes %+v, want %+v", c.Name, got, o)
			}
			continue
		}
		// A check with a name of its own: its selections.
		if got := compile("never(" + c.Select + ")").View.Check.Select; got != c.Select {
			t.Fatalf("never(%s) makes %s", c.Select, got)
		}
	}
}

func TestThePlanGoldensCanBeCopied(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json")
	if len(files) == 0 {
		t.Fatal("no goldens")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var p plan.Plan
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		sameWhenCopied(t, p)
	}
}

// anyScript is a script of one output: stages, a view, a trigger, a sink.
func anyScript(t *rapid.T) string {
	output := rapid.SampledFrom([]string{
		`snapshot("tree") | final | stdout | exit`,
		`snapshot("tree", "graph", logs = True) | final | stderr`,
		`tree() | tick | pane("left")`,
		`graph() | tick | pane("right")`,
	}).Draw(t, "output")
	return fmt.Sprintf(`no_attrs() | where(%s) | %s`, selection.Format(proptest.AnyQuery(t)), output)
}

// "A script always gives the same plan": it has no clock, no randomness
// and no I/O to read, so compiling it twice cannot differ.
func TestPropAScriptAlwaysGivesTheSamePlan(t *testing.T) {
	proptest.Check(t, anyScript, func(rt *rapid.T, script string) {
		once, onceErr := starlark.Compile(script, t.TempDir(), io.Discard)
		again, againErr := starlark.Compile(script, t.TempDir(), io.Discard)

		if onceErr != nil || againErr != nil {
			rt.Fatalf("%s: %v, %v", script, onceErr, againErr)
		}
		if !reflect.DeepEqual(once, again) {
			rt.Fatalf("%s\nfirst:  %s\nsecond: %s", script, once.Explain(), again.Explain())
		}
	})
}
