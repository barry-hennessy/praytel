package args_test

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/cmd/praytel/internal/args"
)

var updatePlans = flag.Bool("update", false, "rewrite the plan goldens in testdata/plans")

// Each flag set compiles to the plan in testdata/plans/<name>.json.
func TestFlagsCompileToPlans(t *testing.T) {
	cases := map[string][]string{
		"stream":                {},
		"tui":                   {"--tui"},
		"snapshot-tree":         {"--snapshot=tree"},
		"snapshot-graph-tree":   {"--snapshot=graph tree"},
		"snapshot-attrs-all":    {"--snapshot=tree graph", "--snapshot-attrs"},
		"snapshot-attrs-select": {"--snapshot=tree", "--snapshot-attrs=http.* -http.port"},
		"snapshot-logs":         {"--snapshot=tree", "--snapshot-logs"},
	}
	for name, flags := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := args.Parse(append(flags, "--", "true"), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			pl, err := cfg.Plan()
			if err != nil {
				t.Fatalf("invalid plan: %v", err)
			}
			got := pl.Explain()

			path := filepath.Join("testdata", "plans", name+".json")
			if *updatePlans {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("plan differs from %s:\n%s", path, got)
			}
		})
	}
}

func TestPrintPlanNeedsNoCommand(t *testing.T) {
	cfg, err := args.Parse([]string{"--print-plan", "--tui"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PrintPlan || !cfg.TUI {
		t.Fatalf("cfg = %+v", cfg)
	}
	if _, err := args.Parse([]string{"--tui"}, io.Discard); err == nil {
		t.Fatal("a run without --print-plan still needs a command")
	}
}

// Each mode flag set and its documented --execute form make the same plan.
func TestFlagsEqualTheirExecuteForms(t *testing.T) {
	cases := []struct {
		flags   []string
		execute string
	}{
		{nil, `stream() | each | stdout`},
		{[]string{"--tui"}, `[tree() | tick | pane("tree"), graph() | tick | pane("graph")]`},
		{[]string{"--snapshot=tree"}, `no_attrs() | snapshot("tree") | final | stdout | exit`},
		{[]string{"--snapshot=tree graph", "--snapshot-attrs"}, `attrs() | snapshot("tree", "graph") | final | stdout | exit`},
		{[]string{"--snapshot=graph", "--snapshot-attrs=a.* -a.b", "--snapshot-logs"},
			`attrs("a.* -a.b") | snapshot("graph", logs = True) | final | stdout | exit`},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.flags, " "), func(t *testing.T) {
			byFlags, err := args.Parse(append(c.flags, "--", "true"), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			byExecute, err := args.Parse([]string{"-e", c.execute, "--", "true"}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			a, err := byFlags.Plan()
			if err != nil {
				t.Fatal(err)
			}
			b, err := byExecute.Plan()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a.Explain(), b.Explain()) {
				t.Fatalf("flags:\n%s\nexecute:\n%s", a.Explain(), b.Explain())
			}
		})
	}
}

func TestExecuteExcludesSnapshot(t *testing.T) {
	if _, err := args.Parse([]string{"--snapshot=tree", "-e", "x", "--", "true"}, io.Discard); err == nil {
		t.Fatal("--snapshot with -e parsed")
	}
}

// --tui with --execute shows the panes of the file, or the default ones if
// it has none.
func TestTUIWithExecute(t *testing.T) {
	const file = `snapshot("tree") | final | file("trace.txt")`
	for execute, same := range map[string]string{
		`graph() | tick | pane("calls")`: `graph() | tick | pane("calls")`,
		file:                             `[tree() | tick | pane("tree"), graph() | tick | pane("graph"), ` + file + `]`,
	} {
		var plans [][]byte
		for _, argv := range [][]string{{"--tui", "-e", execute, "--", "true"}, {"-e", same, "--", "true"}} {
			cfg, err := args.Parse(argv, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			p, err := cfg.Plan()
			if err != nil {
				t.Fatal(err)
			}
			plans = append(plans, p.Explain())
		}
		if !bytes.Equal(plans[0], plans[1]) {
			t.Fatalf("--tui -e %s:\n%s\nwant:\n%s", execute, plans[0], plans[1])
		}
	}
}

// "-e is given one time": a second one, in either spelling, is a usage
// error that says what to do.
func TestExecuteIsGivenOnce(t *testing.T) {
	const a, b = `stream() | each | stdout`, `tree() | final | stderr`
	for _, argv := range [][]string{{"-e", a, "-e", b}, {"-e", a, "--execute", b}, {"--execute=" + a, "--execute=" + a}} {
		var errOut bytes.Buffer
		_, err := args.Parse(append(argv, "--", "true"), &errOut)
		if !errors.Is(err, args.ErrUsage) {
			t.Fatalf("%q: error %v, want the usage error", argv, err)
		}
		if want := "--execute can be given only once; give a list of outputs or a .star file\n"; errOut.String() != want {
			t.Fatalf("%q printed %q, want %q", argv, errOut.String(), want)
		}
	}
	if _, err := args.Parse([]string{"-e", " ", "--", "true"}, io.Discard); !errors.Is(err, args.ErrUsage) {
		t.Fatalf("an empty -e: %v", err)
	}
}

// A list expression declares each of its outputs.
func TestExecuteTakesAListOfOutputs(t *testing.T) {
	cfg, err := args.Parse([]string{"--print-plan", "-e", `[stream() | each | stdout, tree() | final | stderr]`}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := cfg.Plan()
	if err != nil || len(pl.Outputs) != 2 {
		t.Fatalf("%d outputs, %v", len(pl.Outputs), err)
	}
}
