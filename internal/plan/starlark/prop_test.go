package starlark_test

import (
	"fmt"
	"io"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
)

// These property tests state rules of design/PIPELINE.md about --execute,
// and check them on generated scripts. Each is written as
// proptest.Check(t, setup, test): the setup function above a test draws
// its case, and the test runs the code and then checks the result.

// twoSpellings is one selection written both ways a script can write it.
type twoSpellings struct {
	builder string // Starlark builder calls: span(name = "GET") & ~log()
	text    string // the query language:     span{ span:name = "GET" } & !log{}
}

// oneSelector is a single span(...) or log(...) call and its query text.
func oneSelector(t *rapid.T) twoSpellings {
	word := rapid.SampledFrom([]string{"GET", "query", "auth"}).Draw(t, "word")
	return rapid.SampledFrom([]twoSpellings{
		{`span()`, `span{}`},
		{`log()`, `log{}`},
		{fmt.Sprintf(`span(name = %q)`, word), fmt.Sprintf(`span{ span:name = %q }`, word)},
		{fmt.Sprintf(`span(component = match(%q))`, word), fmt.Sprintf(`span{ span:component =~ %q }`, word)},
		{fmt.Sprintf(`span(status = "error", service = %q)`, word), fmt.Sprintf(`span{ span:status = error && resource.service.name = %q }`, word)},
		{fmt.Sprintf(`span(attrs = {"k": %q, "n": 3})`, word), fmt.Sprintf(`span{ span.k = %q && span.n = 3 }`, word)},
		{fmt.Sprintf(`log(body = contains(%q))`, word), fmt.Sprintf(`log{ log:body *= %q }`, word)},
		{`log(severity = 17, attrs = {"flag": True})`, `log{ log:severity = 17 && log.flag = true }`},
	}).Draw(t, "selector")
}

// anySelection joins selectors with every operator the builders have, and
// writes the same thing with the query language's operator.
func anySelection(t *rapid.T, depth int) twoSpellings {
	if depth == 0 || rapid.IntRange(0, 2).Draw(t, "stop here") == 0 {
		return oneSelector(t)
	}
	a, b := anySelection(t, depth-1), anySelection(t, depth-1)
	switch rapid.SampledFrom([]string{"&", "|", "~", ">>", "child_of"}).Draw(t, "operator") {
	case "&":
		return twoSpellings{fmt.Sprintf(`(%s & %s)`, a.builder, b.builder), fmt.Sprintf(`(%s & %s)`, a.text, b.text)}
	case "|":
		return twoSpellings{fmt.Sprintf(`(%s | %s)`, a.builder, b.builder), fmt.Sprintf(`(%s || %s)`, a.text, b.text)}
	case "~":
		return twoSpellings{fmt.Sprintf(`(~%s)`, a.builder), fmt.Sprintf(`!(%s)`, a.text)}
	case ">>":
		return twoSpellings{fmt.Sprintf(`(%s >> %s)`, a.builder, b.builder), fmt.Sprintf(`(%s >> %s)`, a.text, b.text)}
	default: // b.child_of(a) is the query language's a > b
		return twoSpellings{fmt.Sprintf(`%s.child_of(%s)`, b.builder, a.builder), fmt.Sprintf(`(%s > %s)`, a.text, b.text)}
	}
}

func anySelectionOfDepthThree(t *rapid.T) twoSpellings { return anySelection(t, 3) }

// "Queries go into Starlark as strings or as builder calls. Both make the
// same query tree."
func TestPropBuildersAndQueryStringsMakeTheSameQuery(t *testing.T) {
	proptest.Check(t, anySelectionOfDepthThree, func(rt *rapid.T, sel twoSpellings) {
		fromBuilders, buildersErr := whereQuery(t, sel.builder)
		fromString, stringErr := whereQuery(t, fmt.Sprintf("%q", sel.text))

		if buildersErr != nil {
			rt.Fatalf("%s: %v", sel.builder, buildersErr)
		}
		if stringErr != nil {
			rt.Fatalf("%s: %v", sel.text, stringErr)
		}
		if fromBuilders != fromString {
			rt.Fatalf("builders: %s\n  made: %s\nstring:   %s\n  made: %s", sel.builder, fromBuilders, sel.text, fromString)
		}
		if _, err := query.Parse(fromBuilders); err != nil {
			rt.Fatalf("the plan's query %q does not parse: %v", fromBuilders, err)
		}
	})
}

// anyScript is a script of one output: stages, a view, a trigger, a sink.
func anyScript(t *rapid.T) string {
	sel := anySelection(t, 3)
	output := rapid.SampledFrom([]string{
		`snapshot("tree") | final | stdout | exit`,
		`snapshot("tree", "graph", logs = True) | final | stderr`,
		`tree() | tick | pane("left")`,
		`graph() | tick | pane("right")`,
	}).Draw(t, "output")
	return fmt.Sprintf(`no_attrs() | where(%s) | %s`, sel.builder, output)
}

// "A script always gives the same plan": it has no clock, no randomness
// and no I/O to read, so compiling it twice cannot differ.
func TestPropAScriptAlwaysGivesTheSamePlan(t *testing.T) {
	proptest.Check(t, anyScript, func(rt *rapid.T, script string) {
		once, onceErr := starlark.Compile([]string{script}, t.TempDir(), io.Discard)
		again, againErr := starlark.Compile([]string{script}, t.TempDir(), io.Discard)

		if onceErr != nil || againErr != nil {
			rt.Fatalf("%s: %v, %v", script, onceErr, againErr)
		}
		if !reflect.DeepEqual(once, again) {
			rt.Fatalf("%s\nfirst:  %s\nsecond: %s", script, once.Explain(), again.Explain())
		}
	})
}
