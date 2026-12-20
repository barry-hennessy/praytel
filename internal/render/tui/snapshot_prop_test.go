package tui_test

import (
	"time"

	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/domain"

	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/render/tui"
)

// These property tests state what the reference manual promises of a
// snapshot ("Snapshots"), and check it on generated runs. Each is written
// as proptest.Check(t, setup, test): the setup function above a test draws
// its case, and the test runs the code and then checks the result.

func anySnapshotOptions(t *rapid.T) tui.SnapshotOptions {
	return tui.SnapshotOptions{
		Tree:  true,
		Graph: rapid.Bool().Draw(t, "graph"),
		Logs:  rapid.Bool().Draw(t, "logs"),
	}
}

// oneRunTwice is a complete run, and the same run with its events in
// another order.
type oneRunTwice struct {
	run, sameRun proptest.Run
	options      tui.SnapshotOptions
}

func aCompleteRunInTwoOrders(t *rapid.T) oneRunTwice {
	run := proptest.CompleteRun(t)
	return oneRunTwice{run: run, sameRun: run.InAnotherOrder(t), options: anySnapshotOptions(t)}
}

// A snapshot is "ordered by content rather than arrival, so the same run
// produces the same bytes".
func TestPropASnapshotDoesNotDependOnArrivalOrder(t *testing.T) {
	proptest.Check(t, aCompleteRunInTwoOrders, func(t *rapid.T, g oneRunTwice) {
		one := tui.Snapshot(g.run.Feed(), g.options).Text
		other := tui.Snapshot(g.sameRun.Feed(), g.options).Text

		if one != other {
			t.Fatalf("one order:\n%s\nanother order:\n%s\nevents:\n%s\nin the other order:\n%s", one, other, g.run, g.sameRun)
		}
	})
}

// aRunToSnapshot is any run, awkward shapes included.
type aRunToSnapshot struct {
	run     proptest.Run
	options tui.SnapshotOptions
}

func anyRunToSnapshot(t *rapid.T) aRunToSnapshot {
	return aRunToSnapshot{run: proptest.AnyRun(t), options: anySnapshotOptions(t)}
}

// "Praytel prints a snapshot only when the run is provably complete: …
// no span is unclosed, declared but unseen, missing its parent or in a
// parent cycle, and at least one span arrived."
func TestPropASnapshotHasNoProblemsOnlyWhenNothingIsMissing(t *testing.T) {
	proptest.Check(t, anyRunToSnapshot, func(t *rapid.T, g aRunToSnapshot) {
		problems := tui.Snapshot(g.run.Feed(), g.options).Problems

		if complete := len(problems) == 0; complete != g.run.NothingMissing() {
			t.Fatalf("problems %q, but nothing missing is %t\nevents:\n%s", problems, g.run.NothingMissing(), g.run)
		}
	})
}

// A snapshot with logs shows the span that stands in for untraced output,
// which never ends. Its marker must not be the spinner's frame for the
// time of day (found by TestPropASnapshotDoesNotDependOnArrivalOrder).
func TestASnapshotOfUntracedOutputDoesNotDependOnTheTime(t *testing.T) {
	events := []domain.Event{
		domain.SpanUpserted{TraceID: "t1", SpanID: "s1", Name: "GET"},
		domain.SpanClosed{TraceID: "t1", SpanID: "s1"},
		domain.SpanUpserted{TraceID: proptest.StandInTrace, SpanID: proptest.StandInSpan, Name: "process", Synthetic: true},
		domain.LogReceived{ID: "l1", TraceID: proptest.StandInTrace, SpanID: proptest.StandInSpan, Synthetic: true, Body: "hello"},
		domain.DrainComplete{},
	}
	snapshot := func() string {
		feed := make(chan domain.Event, len(events))
		for _, ev := range events {
			feed <- ev
		}
		close(feed)
		return tui.Snapshot(feed, tui.SnapshotOptions{Tree: true, Logs: true}).Text
	}

	first := snapshot()
	for range 4 { // the spinner has four frames of 150ms
		time.Sleep(150 * time.Millisecond)
		if later := snapshot(); later != first {
			t.Fatalf("first:\n%s\nlater:\n%s", first, later)
		}
	}
}
