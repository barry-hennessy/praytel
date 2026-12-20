package pipeline_test

import (
	"context"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/proptest"
)

// These property tests state rules of design/PIPELINE.md and the
// reference manual about a whole run, and check them by driving generated
// plans over generated runs (see internal/proptest).

// theSnapshot is the plan of --snapshot=tree: one output that decides the
// exit code.
func theSnapshot() plan.Plan {
	return plan.Plan{Outputs: []plan.Output{{
		View: plan.View{Kind: plan.ViewSnapshot, Sections: []string{plan.SectionTree}},
		Emit: plan.Final,
		Sink: plan.Sink{Kind: plan.SinkStdout, Exit: true},
	}}}
}

// Rule 1: "If the child process fails, praytel must use the exit code of
// the child."
func TestPropAFailedChildsExitCodeWins(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		run := proptest.AnyRun(rt)
		p := proptest.AnyPlan(rt)
		childCode := rapid.IntRange(1, 255).Draw(rt, "the child's exit code")

		got := drive(t, p, run.Events, childCode, context.Background()).code

		if got != childCode {
			rt.Fatalf("exit code %d, want the child's %d\nplan: %s\nevents:\n%s", got, childCode, p.Explain(), run)
		}
	})
}

// With --snapshot: "Child exits 0, snapshot complete: the snapshot, exit
// 0. Child exits 0, snapshot incomplete: nothing on stdout, exit 3."
func TestPropASnapshotRunExitsThreeUnlessNothingIsMissing(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		run := proptest.AnyRun(rt)

		r := drive(t, theSnapshot(), run.Events, 0, context.Background())

		if run.NothingMissing() {
			if r.code != 0 || r.stdout == "" {
				rt.Fatalf("nothing is missing, but exit %d and stdout %q\nevents:\n%s", r.code, r.stdout, run)
			}
		} else if r.code != plan.IncompleteExit || r.stdout != "" {
			rt.Fatalf("something is missing, but exit %d and stdout %q\nevents:\n%s", r.code, r.stdout, run)
		}
	})
}

// "A late span makes it live again; a settled output then sends it again,
// with a higher revision." And at the end every trace has been sent at its
// last revision, so a consumer that keeps the highest revision of each
// trace has the whole run.
func TestPropASettledOutputSendsEachTraceAtRisingRevisions(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		run := proptest.AnyRun(rt)
		r := newRig(t, treeSettled())
		now := t0

		for _, ev := range run.Events {
			if _, drain := ev.(domain.DrainComplete); drain {
				continue
			}
			r.send(ev)
			if rapid.IntRange(0, 2).Draw(rt, "let traces settle") == 0 {
				now = now.Add(settleAfter)
				r.at(now)
			}
		}
		r.send(domain.DrainComplete{})
		r.end(t)

		sent := map[string][]int{} // trace → the revisions it was sent at, in order
		for _, h := range header.FindAllStringSubmatch(r.out.String(), -1) {
			revision, _ := strconv.Atoi(h[2])
			sent[h[1]] = append(sent[h[1]], revision)
		}
		last := run.Forest()
		for _, trace := range run.TraceIDs() {
			revisions := sent[trace]
			for i := 1; i < len(revisions); i++ {
				if revisions[i] <= revisions[i-1] {
					rt.Fatalf("trace %s was sent at revisions %v, which do not rise\nevents:\n%s", trace, revisions, run)
				}
			}
			if len(revisions) == 0 || revisions[len(revisions)-1] != last.Revision(trace) {
				rt.Fatalf("trace %s was sent at revisions %v, but its last revision is %d\nevents:\n%s", trace, revisions, last.Revision(trace), run)
			}
		}
	})
}
