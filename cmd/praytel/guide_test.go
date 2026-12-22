package main_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// guideBlock is a fenced block of a guide. file is the last .star file that
// the text named since the block before it.
type guideBlock struct{ lang, text, file string }

var (
	fence    = regexp.MustCompile("(?ms)^```(\\w*)\n(.*?)^```$")
	starFile = regexp.MustCompile("`([\\w-]+\\.star)`")
)

func guideBlocks(t *testing.T, path string) []guideBlock {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []guideBlock
	at := 0
	for _, m := range fence.FindAllSubmatchIndex(b, -1) {
		block := guideBlock{lang: string(b[m[2]:m[3]]), text: string(b[m[4]:m[5]])}
		if names := starFile.FindAllSubmatch(b[at:m[0]], -1); names != nil {
			block.file = string(names[len(names)-1][1])
		}
		out = append(out, block)
		at = m[1]
	}
	return out
}

// Each block of the query guide runs as it is written, against the shop: a
// selection selects something, a program runs, and a command prints what the
// guide shows. The TUI commands are in demo/scenarios/starlark-queries.
func TestQueryGuide(t *testing.T) {
	const demos = "../../demo"
	bin := t.TempDir()
	if err := os.Symlink(praytelBin, filepath.Join(bin, "praytel")); err != nil {
		t.Fatal(err)
	}
	// By its file: the shop is a module of its own, and praytel has all that
	// it needs.
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "shop"), demos+"/workloads/shop/main.go")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	dir := t.TempDir()
	run := func(t *testing.T, dir, command string) procResult {
		t.Helper()
		command = strings.ReplaceAll(command, "praytel ", "praytel --grpc-port=0 --http-port=0 ")
		command = strings.ReplaceAll(command, "-- shop", "-- shop -pace 10ms")
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		return procResult{exit: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	}
	write := func(t *testing.T, dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var ran procResult
	counts := map[string]int{}
	for _, b := range guideBlocks(t, "../../docs/guides/queries.md") {
		name := strings.SplitN(strings.TrimSpace(b.text), "\n", 2)[0]
		switch {
		case b.lang == "python" && b.file != "":
			counts["file"]++
			write(t, dir, b.file, b.text)
			if demo, err := os.ReadFile(demos + "/scenarios/golden-between/" + b.file); err == nil && string(demo) != b.text {
				t.Errorf("%s of the guide is not that of the demo", b.file)
			}
		case b.lang == "python":
			_, err := selection.Parse(b.text)
			if err == nil {
				counts["selection"]++
			} else {
				counts["program"]++
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if err == nil {
					if r := run(t, dir, "praytel -e 'some("+strings.TrimSpace(b.text)+")' -- shop"); r.exit != 0 {
						t.Fatalf("it selects nothing: exit %d\n%s", r.exit, r.stderr)
					}
					return
				}
				text := b.text
				if p, err := starlark.CompilePane(text, ".", io.Discard); err == nil && p.Outputs[0].View.Kind != plan.ViewCheck {
					// A pane of a view: print what it shows.
					text = strings.ReplaceAll(text, "\ntable(", "\noutput(final | stdout | table(") + ")"
				}
				dir := t.TempDir()
				write(t, dir, "program.star", text)
				if r := run(t, dir, "praytel -e program.star -- shop"); r.exit != 0 || r.stdout+r.stderr == "" {
					t.Fatalf("exit %d\n%s%s", r.exit, r.stdout, r.stderr)
				}
			})
		case b.lang == "sh" && strings.Contains(b.text, "--tui"):
			counts["tui"]++
		case b.lang == "sh":
			counts["command"]++
			ran = run(t, dir, b.text)
			if ran.exit != 0 && ran.exit != 4 {
				t.Errorf("%s: exit %d\n%s", name, ran.exit, ran.stderr)
			}
		default:
			counts["shown"]++
			golden, _ := os.ReadFile(filepath.Join(dir, "charge.golden"))
			if !strings.Contains(ran.stdout+ran.stderr+string(golden), b.text) {
				t.Errorf("the guide shows\n%s\nbut the command gave\n%s%s%s", b.text, ran.stdout, ran.stderr, golden)
			}
		}
	}
	for _, kind := range []string{"file", "selection", "program", "command", "shown", "tui"} {
		if counts[kind] == 0 {
			t.Errorf("found no block of the kind %q: %v", kind, counts)
		}
	}
}
