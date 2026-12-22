package selection_test

import (
	"testing"

	"github.com/barry-hennessy/praytel/internal/selection"
)

// benchTexts are selections as a plan stores them: the least there is, and
// one with relations, matchers and a log.
var benchTexts = []struct{ name, text string }{
	{"one", `span(name = "GET")`},
	{"many", `span(name = "checkout", status = "error") >> span(name = match("db\\..*"), duration = longer_than("200ms")) | log(body = contains("timeout")).child_of(span(attrs = {"tenant": gt(3)}))`},
}

// BenchmarkParse makes the query tree of a selection's text. A stage, a
// table and a check each do it once when they are made, and the TUI does it
// for each key typed into a search.
func BenchmarkParse(b *testing.B) {
	for _, c := range benchTexts {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				if _, err := selection.Parse(c.text); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkFormat writes a query tree as text, as --print-plan and the
// report of a check do.
func BenchmarkFormat(b *testing.B) {
	for _, c := range benchTexts {
		e, err := selection.Parse(c.text)
		if err != nil {
			b.Fatal(err)
		}
		if again := selection.Format(e); again != c.text {
			b.Fatalf("%s is not canonical: it formats as %s", c.text, again)
		}
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				_ = selection.Format(e)
			}
		})
	}
}
