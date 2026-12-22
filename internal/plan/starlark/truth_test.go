package starlark_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/plan/starlark"
)

const usesBool = "is used as a boolean: and, or, not and if do not work on it; use &, | and ~"

// and, or and not on a value of praytel's is an error, at its place, in a
// snippet, a file and a module that the file loads. The column is that of
// the last call or name in the value, as Starlark counts.
func TestAndOrNotAreRefused(t *testing.T) {
	const out = " | tree() | final | stdout"
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("and.star", "\noutput(where(span(name = \"a\") and span(name = \"b\"))"+out+")\n")
	write("loads.star", "load(\"module.star\", \"s\")\noutput(where(s)"+out+")\n")
	write("module.star", "s = span(name = \"a\") and span(name = \"b\")\n")
	write("helper.star", "load(\"def.star\", \"pick\")\noutput(where(pick(span()))"+out+")\n")
	write("def.star", "def pick(s):\n    return s or span(name = \"b\")\n")

	const s = `s = span(name = "a")` + "\n"
	const end = "\noutput(tree() | final | stdout)"
	cases := map[string]string{ // program → start of the error
		`where(span(name = "a") and span(name = "b"))` + out: `-e:1:11: the selection span(name = "a") `,
		"and.star":    `and.star:2:18: the selection span(name = "a") `,
		"loads.star":  `module.star:1:9: the selection span(name = "a") `,
		"helper.star": `def.star:2:12: the selection span() `,

		s + "if s:\n    pass" + end:                            `-e:2:4: the selection span(name = "a") `,
		s + "x = bool(s)" + end:                                `-e:2:9: the selection span(name = "a") `,
		s + "x = not s" + end:                                  `-e:2:5: the selection span(name = "a") `,
		s + "x = s or span()" + end:                            `-e:2:5: the selection span(name = "a") `,
		s + "x = any([s])" + end:                               `-e:2:8: the selection span(name = "a") `,
		s + "x = [1 for _ in [1] if s]" + end:                  `the selection span(name = "a") `,
		`x = match("b") or 1` + end:                            `-e:1:10: the matcher match("b") `,
		`x = not ge(5)` + end:                                  `-e:1:5: the matcher ge(5) `,
		`x = not var("n")` + end:                               `-e:1:5: the variable var("n") `,
		`x = never(span()) or 1` + end:                         `-e:1:10: the check never(span()) `,
		`x = not every(span(), has = at_most(2, log()))` + end: `the check every(span(), has = at_most(2, log())) `,
		`if at_least(2, span()): pass` + end:                   `the check at_least(2, span()) `,
		`x = not tree()` + end:                                 `-e:1:5: the output tree() `,
		`x = (tree() | final) and stdout` + end:                `the output tree() | final `,
		`x = stderr or stdout` + end:                           `the output stderr `,
		// The use explains an error that it leads to.
		`where(not span())` + out: `the selection span() `,
	}
	for src, want := range cases {
		_, err := starlark.Compile(src, dir, io.Discard)
		if err == nil || !strings.Contains(err.Error(), want+usesBool) {
			t.Errorf("%s\nerror %v\nwant  %s%s", src, err, want, usesBool)
		}
	}
}

func TestAndOrNotWorkOnBooleans(t *testing.T) {
	src := `
verbose, quiet = True, False
if verbose and not quiet:
    output(tree() | final | stdout)
s = [span()]
if s and s[0] != None:
    never(s[0])
`
	p, err := starlark.Compile(src, ".", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Outputs) != 2 {
		t.Fatalf("%d outputs", len(p.Outputs))
	}
}

// A check is a value: a list of them is a program, also from a module.
func TestAModuleCanMakeACountForTheScriptToDeclare(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "m.star"), []byte("few = at_most(2, span())\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for src, want := range map[string]string{
		"load(\"m.star\", \"few\")\noutput(few)":                          "at_most(2, span())",
		"load(\"m.star\", \"few\")\nevery(span(name = \"a\"), has = few)": `every(span(name = "a"), has = at_most(2, span()))`,
	} {
		p, err := starlark.Compile(src, dir, io.Discard)
		if err != nil || len(p.Outputs) != 1 || p.Outputs[0].Name != want {
			t.Errorf("%s: %+v, %v", src, p.Outputs, err)
		}
	}
}
