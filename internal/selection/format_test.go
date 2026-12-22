package selection_test

import (
	"maps"
	"math"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

func TestFormat(t *testing.T) {
	cases := map[string]string{ // as written → canonical; "" means as written
		`span()`: "", `log()`: "",
		`span(status = eq("ok"), name = "a")`:                               `span(name = "a", status = "ok")`,
		`span(attrs = {"b": 1, "a": eq(True)}, service = "s")`:              `span(service = "s", attrs = {"a": eq(True), "b": 1})`,
		`span(resource = {"service.name": "s"})`:                            `span(service = "s")`,
		`span(resource = {"z": 1.0, "service.name": "s"}, kind = "server")`: `span(service = "s", kind = "server", resource = {"z": 1.0})`,
		`span(attrs = {"k": ~(ge(1) & lt(5)) | exists()})`:                  "",
		`span(attrs = {"k": ge(1) & (lt(5) & exists())})`:                   "",
		`span(attrs = {"k": ~~match("a")})`:                                 `span(attrs = {"k": match("a")})`,
		`span(name = glob("a*"))`:                                           `span(name = match("a.*"))`,
		`span(duration = gt("1m"))`:                                         `span(duration = longer_than("1m0s"))`,
		`span(duration = shorter_than("1.5s"))`:                             "",
		`span(duration = "200ms")`:                                          "",
		`span(attrs = {"k": eq(-1.5e300) | gt(1e21) | eq(-7)})`:             `span(attrs = {"k": eq(-1.5e+300) | gt(1e+21) | eq(-7)})`,
		`span(attrs = {"k": float("inf")})`:                                 `span(attrs = {"k": float("+Inf")})`,
		`span(attrs = {"a\n\"b": "é\t\\"})`:                                 "",
		`span() | span() & span()`:                                          "",
		`(span() | span()) & span()`:                                        "",
		`span() & (span() & span())`:                                        "",
		`~span() >> ~~log()`:                                                "",
		`~(span() >> log())`:                                                "",
		`span() >> (span() >> span())`:                                      "",
		`(~span()).child_of(span() | log())`:                                "",
		`span().after(span()).child_of(span())`:                             "",
		`both(span(), log()) & count(log(), exactly = 0)`:                   "",
		`count(span(), at_most = 3, at_least = 1)`:                          `count(span(), at_least = 1, at_most = 3)`,
		`count(span(), at_least = 1) & count(span(), at_most = 3)`:          `count(span(), at_least = 1, at_most = 3)`,
		`count(span(), at_least = 3) & count(span(), at_most = 1)`:          "",
		`count(span(), at_least = 1) & count(log(), at_most = 3)`:           "",
		`span(attrs = {"k": var("x")}) >> span(attrs = {"k": -var("x")})`:   `span(attrs = {"k": var("x")}) >> span(attrs = {"k": 0 - var("x")})`,
		`span(attrs = {"k": (var("x") + 1) * 2 - (var("y") - 3)})`:          "",
		`span(attrs = {"k": gt(var("x") / (2 * var("y")) + "1s")})`:         "",
	}
	for src, want := range cases {
		if want == "" {
			want = src
		}
		e := mustTree(t, src)
		if got := selection.Format(e); got != want {
			t.Errorf("%s\n got %s\nwant %s", src, got, want)
		}
		back, err := selection.Parse(selection.Format(e))
		if err != nil || !proptest.SameQuery(e, back) {
			t.Errorf("%s: %s parses to another tree: %v", src, selection.Format(e), err)
		}
	}
}

// Strings and floats at their edges survive the text.
func TestPropValuesSurviveTheText(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, key := rapid.String().Draw(t, "s"), "k"+rapid.String().Draw(t, "key")
		f, i := rapid.Float64().Draw(t, "f"), rapid.Int64().Draw(t, "i")
		if math.IsNaN(f) {
			f = 0
		}
		cond := func(k string, op query.Op, v query.Value) query.Pred {
			return &query.Cmp{Field: query.Field{Scope: "span", Name: k}, Op: op, Value: v}
		}
		var e query.Expr = query.Desc{
			Anc: spans(cond(key, query.Eq, text(s))),
			Kid: query.Both{
				L: spans(cond(key, query.Lt, query.Value{Kind: query.Float, F: f})),
				R: query.Either{
					L: spans(cond(key, query.Ge, num(i))),
					R: spans(&query.Cmp{Field: builtin("span:duration"), Op: query.Le, Value: query.Value{Kind: query.Duration, I: i}}),
				},
			},
		}
		back, err := selection.Parse(selection.Format(e))
		if err != nil || !proptest.SameQuery(e, back) {
			t.Fatalf("%s: %v", selection.Format(e), err)
		}
	})
}

func anyQueryWithVariables(t *rapid.T) query.Expr {
	return proptest.Query(t, proptest.Queries{Vars: true})
}

// "Evaluation of the canonical text must give the same query tree", and
// one tree has one text.
func TestPropCanonicalTextMakesTheTree(t *testing.T) {
	proptest.Check(t, anyQueryWithVariables, func(t *rapid.T, e query.Expr) {
		canonical := selection.Format(e)
		back, err := selection.Parse(canonical)

		if err != nil {
			t.Fatalf("%s: %v", canonical, err)
		}
		if !proptest.SameQuery(e, back) {
			t.Fatalf("%s makes another tree, written %s", canonical, selection.Format(back))
		}
		if again := selection.Format(back); again != canonical {
			t.Fatalf("the text is not stable: %s, then %s", canonical, again)
		}
	})
}

type aQueryAndARun struct {
	query  query.Expr
	events []domain.Event
}

func anyQueryAndRun(t *rapid.T) aQueryAndARun {
	return aQueryAndARun{proptest.AnyQuery(t), proptest.Events(t, proptest.Shape{Awkward: true})}
}

// The tree from the canonical text also selects the same: the parts that
// SameQuery cannot see, such as a compiled pattern, are there.
func TestPropCanonicalTextSelectsTheSame(t *testing.T) {
	proptest.Check(t, anyQueryAndRun, func(t *rapid.T, g aQueryAndARun) {
		canonical, err := selection.Parse(selection.Format(g.query))
		if err != nil {
			t.Fatal(err)
		}
		for id, tr := range query.TracesOf(proptest.Forest(g.events)) {
			a, b := query.Eval(canonical, tr), query.Eval(g.query, tr)
			if !maps.Equal(a.Spans, b.Spans) || !maps.Equal(a.Logs, b.Logs) {
				t.Fatalf("%s in trace %s: %v, before %v", selection.Format(g.query), id, a, b)
			}
		}
	})
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		``:                                "1:1: ",
		`span(`:                           "1:6: ",
		`span() span()`:                   "1:12: ",
		`load("x.star", "x")`:             "1:1: ",
		`output(span())`:                  "1:1: undefined: output",
		`never(span())`:                   "1:1: undefined: never",
		`where(span())`:                   "1:1: undefined: where",
		`s = span()`:                      "1:4: ",
		"span()\nspan()":                  "2:5: ",
		`span() & teapot`:                 "1:10: undefined: teapot",
		`span() >> span(status = "nope")`: "1:15: span: status: ",
		"(span() >>\n  span(kind = 5))":   "2:7: span: kind: ",
		`span() & 5`:                      "1:8: unknown binary op",
		`match("x")`:                      "1:1: a matcher is not a selection",
		`span() and span(name = "b")`:     "1:5: the selection span() is used as a boolean: and, or, not and if do not work on it; use &, | and ~",
		`span(name = "a") & (not log())`:  "1:21: the selection log() is used",
		`span(name = exists() or "x")`:    "1:19: the matcher exists() is used",
		`5`:                               "1:1: a int is not a selection",
		`[s for s in range(1000000)][0]`:  "too many steps",
		`(lambda: [0 for a in range(1000) for b in range(1000)])()`: "too many steps",
	}
	for src, want := range cases {
		_, err := selection.Parse(src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want it to contain %q", src, err, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`span()`, `span(name = "a", attrs = {"k": ge(5) & ~eq(1.5)}) >> log(body = contains("x"))`,
		`count(both(span(), ~log()), at_least = 1, at_most = 2).after(span())`,
		`span(attrs = {"i": var("x")}) >> span(attrs = {"o": -var("x") * 2 / 3 + "1s"})`,
		`span(duration = longer_than("1h")) | span(kind = "server").child_of(span(name = glob("[a-c]*")))`,
		`[span(name = str(i)) for i in range(3)][1]`, `(lambda s: s & s)(span())`, `span(name = "\u00e9" + 'b')`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		e, err := selection.Parse(src)
		if err != nil {
			return
		}
		canonical := selection.Format(e)
		back, err := selection.Parse(canonical)
		if err != nil {
			t.Fatalf("%q is %q, which does not parse: %v", src, canonical, err)
		}
		if again := selection.Format(back); again != canonical {
			t.Fatalf("%q: the text is not stable: %q then %q", src, canonical, again)
		}
	})
}
