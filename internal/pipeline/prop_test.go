package pipeline_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// These property tests state rules of design/PIPELINE.md and the
// reference manual about a whole run, and check them by driving generated
// plans over generated runs. Each is written as proptest.Check(t, setup,
// test): the setup function above a test draws its case, and the test
// runs the code and then checks the result.

// aFailedChild is a run of any plan whose child exits non-zero.
type aFailedChild struct {
	run       proptest.Run
	plan      plan.Plan
	childCode int
}

func anyRunOfAnyPlanWhoseChildFails(t *rapid.T) aFailedChild {
	return aFailedChild{
		run:       proptest.AnyRun(t),
		plan:      proptest.AnyPlan(t),
		childCode: rapid.IntRange(1, 255).Draw(t, "the child's exit code"),
	}
}

// Rule 1: "If the child process fails, praytel must use the exit code of
// the child."
func TestPropAFailedChildsExitCodeWins(t *testing.T) {
	proptest.Check(t, anyRunOfAnyPlanWhoseChildFails, func(rt *rapid.T, g aFailedChild) {
		code := drive(t, g.plan, g.run.Events, g.childCode, context.Background()).code

		if code != g.childCode {
			rt.Fatalf("exit code %d, want the child's %d\nplan: %s\nevents:\n%s", code, g.childCode, g.plan.Explain(), g.run)
		}
	})
}

// theSnapshot is the plan of --snapshot=tree: one output that decides the
// exit code.
func theSnapshot() plan.Plan {
	return plan.Plan{Outputs: []plan.Output{{
		View: plan.View{Kind: plan.ViewSnapshot, Sections: []string{plan.SectionTree}},
		Emit: plan.Final,
		Sink: plan.Sink{Kind: plan.SinkStdout, Exit: true},
	}}}
}

// With --snapshot: "Child exits 0, snapshot complete: the snapshot, exit
// 0. Child exits 0, snapshot incomplete: nothing on stdout, exit 3."
func TestPropASnapshotRunExitsThreeUnlessNothingIsMissing(t *testing.T) {
	proptest.Check(t, proptest.AnyRun, func(rt *rapid.T, run proptest.Run) {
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

// aRunWithPauses is a run in which, after some events, nothing arrives
// for the settle time.
type aRunWithPauses struct {
	run        proptest.Run
	pauseAfter []bool // one per event
}

func anyRunWithPauses(t *rapid.T) aRunWithPauses {
	g := aRunWithPauses{run: proptest.AnyRun(t)}
	for range g.run.Events {
		g.pauseAfter = append(g.pauseAfter, rapid.IntRange(0, 2).Draw(t, "pause for the settle time") == 0)
	}
	return g
}

// revisionsSent reads, from what a per-trace output wrote, the revisions
// each trace was sent at, in order.
func revisionsSent(output string) map[string][]int {
	sent := map[string][]int{}
	for _, h := range header.FindAllStringSubmatch(output, -1) {
		revision, _ := strconv.Atoi(h[2])
		sent[h[1]] = append(sent[h[1]], revision)
	}
	return sent
}

// "A late span makes it live again; a settled output then sends it again,
// with a higher revision." And at the end every trace has been sent at its
// last revision, so a consumer that keeps the highest revision of each
// trace has the whole run.
func TestPropASettledOutputSendsEachTraceAtRisingRevisions(t *testing.T) {
	proptest.Check(t, anyRunWithPauses, func(rt *rapid.T, g aRunWithPauses) {
		r := newRig(t, treeSettled())
		now := t0
		for i, ev := range g.run.Events {
			if _, drain := ev.(domain.DrainComplete); drain {
				continue
			}
			r.send(ev)
			if g.pauseAfter[i] {
				now = now.Add(settleAfter)
				r.at(now)
			}
		}
		r.send(domain.DrainComplete{})
		r.end(t)
		sent := revisionsSent(r.out.String())

		atTheEnd := g.run.Forest()
		for _, trace := range g.run.TraceIDs() {
			revisions := sent[trace]
			for i := 1; i < len(revisions); i++ {
				if revisions[i] <= revisions[i-1] {
					rt.Fatalf("trace %s was sent at revisions %v, which do not rise\nevents:\n%s", trace, revisions, g.run)
				}
			}
			if len(revisions) == 0 || revisions[len(revisions)-1] != atTheEnd.Revision(trace) {
				rt.Fatalf("trace %s was sent at revisions %v, but its last revision is %d\nevents:\n%s", trace, revisions, atTheEnd.Revision(trace), g.run)
			}
		}
	})
}

// aCheck is an output that judges one check and decides the exit code.
func aCheck(c plan.Check) plan.Output {
	return plan.Output{
		View: plan.View{Kind: plan.ViewCheck, Check: &c},
		Emit: plan.Settled,
		Sink: plan.Sink{Kind: plan.SinkStderr, Exit: true},
	}
}

// aPlanOfChecks is a run, and a plan of one to four checks of it.
type aPlanOfChecks struct {
	run    proptest.Run
	checks []plan.Output
}

func anyPlanOfChecks(t *rapid.T) aPlanOfChecks {
	g := aPlanOfChecks{run: proptest.AnyRun(t)}
	n := rapid.IntRange(1, 4).Draw(t, "checks")
	for i := range n {
		g.checks = append(g.checks, aCheck(plan.Check{
			Kind:   rapid.SampledFrom([]string{plan.CheckNever, plan.CheckSome}).Draw(t, "check"),
			Name:   "check " + strconv.Itoa(i+1),
			Select: selection.Format(proptest.AnyQuery(t)),
		}))
	}
	return g
}

// The exit codes of a run whose child exits 0, from the best to the worst.
const (
	allPass       = 0
	oneIncomplete = plan.IncompleteExit // 3
	oneFails      = 4
)

func worst(codes []int) int {
	switch {
	case slices.Contains(codes, oneFails):
		return oneFails
	case slices.Contains(codes, oneIncomplete):
		return oneIncomplete
	}
	return allPass
}

// "If the child exits non-zero its code wins; otherwise praytel exits 4
// if a check fails, 3 if one is incomplete, and 0 if all pass." So a plan
// of several checks exits as the worst of them would alone.
func TestPropAPlanOfChecksExitsAsItsWorstCheck(t *testing.T) {
	proptest.Check(t, anyPlanOfChecks, func(rt *rapid.T, g aPlanOfChecks) {
		together := drive(t, plan.Plan{Outputs: g.checks}, g.run.Events, 0, context.Background()).code
		var alone []int
		for _, c := range g.checks {
			alone = append(alone, drive(t, plan.Plan{Outputs: []plan.Output{c}}, g.run.Events, 0, context.Background()).code)
		}

		if together != worst(alone) {
			rt.Fatalf("the plan exits %d, but its checks alone exit %v\nplan: %s\nevents:\n%s",
				together, alone, plan.Plan{Outputs: g.checks}.Explain(), g.run)
		}
	})
}
