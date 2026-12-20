# Contributing

## Writing the docs

Everything under `docs/` is plain CommonMark with relative `.md` links, so it
reads in a forge, an editor or `less`. Each file starts with three frontmatter
fields: `title`, `summary` (one sentence) and `weight` (sort order within its
directory). Prose goes in `docs/guides/`; `docs/reference/` holds one file per
command or configuration surface, named after its manual page.

The recordings in the guides live in `docs/assets/` and are generated from
scripts by `make docs`; see [demo/README.md](demo/README.md). They are refreshed
by hand before a release is tagged; `make hooks` turns on a pre-push hook that
offers to do it when a release tag's recordings are out of date.

## Tracing

Praytel's tests are read as traces, and their trace trees are kept as goldens
(`make golden`; see `docs/guides/golden-traces.md`). So every exported function
and method starts a span named `package.Struct.Function` (`package.Function`
for a plain function), including exported methods on unexported types. So
does any unexported one that does real work, such as I/O, decoding or
forwarding. Simple helpers do not, and neither does a check like `dropping`:
log it from the function that acts on it, where it lands on that function's
span.

```go
ctx, log, span := s.lt.Name("receiver.ingestTraces.Export").Start(ctx)
defer span.End()
```

Pass the caller's context so the span nests; use `context.Background()` only
when the function takes none. A constructor that starts spans or wires others
takes a context for that reason (`ingest.New`, `receiver.Listen`,
`correlator.New`).

Keep spans off hot paths: anything that runs per event, per line or per frame
(`handleSpan`, `admit`, the stream writers, the TUI model). `LoggingTracer.Start`
allocates a logger on every call, even with no tracer. Check anything borderline
with `make bench-diff`.

`internal/receiver`, `internal/correlator` (drain and eviction only),
`internal/capture`, `internal/render/stream`, `internal/render/tui` (`New`,
`Run`), `internal/ingest` and `cmd/praytel` follow the rule. `internal/filter`,
`internal/attrspec` and `internal/render/snapshot` take no tracer yet.

## Property tests

Tests named `TestProp…` state a law (a query prints as text that parses back
to it; the stream and the other views keep the same logs; what a `where`
stage selects, the tree draws) and check it on generated runs and queries.
The generators are in `internal/proptest`, built on
[rapid](https://pkg.go.dev/pgregory.net/rapid). They draw from one small
vocabulary so that a random query selects something, and they make the awkward
shapes on purpose: logs on no real span, parents that never arrive, parent
cycles, spans that never end.

- `go test ./...` runs 100 cases of each property. For a longer run:
  `go test ./internal/... -run Prop -rapid.checks=20000`.
- A failure prints the query, the events and a seed, shrunk as far as rapid
  can, and writes the case to `testdata/rapid/`, where every later run tries it
  first. Commit that file with the fix: it is the regression test.
- A property that holds because nothing was selected shows nothing.
  `TestPropGeneratorsAreNotVacuous` fails when too few cases select something
  or an operator or shape stops turning up; extend it when you extend a
  generator.
- Prefer a property that makes two parts of praytel agree, or an algebraic law,
  to a second implementation to compare with: a second evaluator written with
  the same idea of the language proves nothing.
- A property test is also documentation. Start it with the sentence of the
  design or the manual that it checks, and name it as that sentence would
  read (`TestPropAFailedChildsExitCodeWins`).
- Keep setup, execution and checking apart, as
  [sweet](https://github.com/barry-hennessy/test/tree/main/sweet) does for
  ordinary tests. `proptest.Check(t, setup, test)` has the shape of
  `sweet.Run`:
  - The setup is a named function above the test
    (`anyRunOfAnyPlanWhoseChildFails`) that draws everything the case needs
    and returns it, as a struct when it is more than one thing. Nothing else
    draws, and a case that does not apply is skipped there.
    `internal/proptest/run.go` has the words for it: `AnyRun`, `CompleteRun`,
    `run.InAnotherOrder`, `AnyQuery`, `QueryOneLogDecides`, `AnyStage`,
    `AnyPlan`.
  - The test gets the case. Its first paragraph runs the code under test and
    keeps what came out; its second paragraph checks that and nothing more.

The documented rules that have a property test:

| Rule | Where it is written | Test |
|---|---|---|
| A failed child's exit code wins | PIPELINE.md, Rule 1 | `pipeline.TestPropAFailedChildsExitCodeWins` |
| No stage removes a control event | PIPELINE.md, Rule 2 | `stage.TestPropNoStageRemovesAControlEvent` |
| The stream takes only a query one log decides | PIPELINE.md, Rule 4 | `plan.TestPropTheStreamRefusesAStructuralQuery`, `plan.TestPropTheStreamTakesAQueryOneLogDecides` |
| Both forms of a stage keep the same data | PIPELINE.md, Stages | `stage.TestPropAttrsStageFormsAgree`, `stage.TestPropWhereStageFormsKeepTheSameLogs` |
| A stage does not change the projection | PIPELINE.md, Stages | `stage.TestPropReadingThroughAStageLeavesTheProjectionAlone` |
| What `where` selects, the tree shows | PIPELINE.md, Stages | `stage.TestPropWhatWhereSelectsTheTreeShows` |
| Live, settled and final traces | PIPELINE.md, Trace state | `projection.TestPropATraceSettlesWhenItsSpansEndedAndItIsQuiet`, `projection.TestPropAnEventMakesASettledTraceLiveAgain`, `projection.TestPropADrainedRunIsFinal` |
| A settled output sends a trace again at a higher revision | PIPELINE.md, Trace state | `pipeline.TestPropASettledOutputSendsEachTraceAtRisingRevisions` |
| A plan is data: it reads back from its JSON | PIPELINE.md, Plan | `plan.TestPropAPlanReadsBackFromItsJSON` |
| Builders and query strings make the same query | PIPELINE.md, Selections | `starlark.TestPropBuildersAndQueryStringsMakeTheSameQuery` |
| A script always gives the same plan | PIPELINE.md, The `--execute` flag | `starlark.TestPropAScriptAlwaysGivesTheSamePlan` |
| `&`, `\|`, `~`, `>>`, `child_of` | PIPELINE.md, Selections | `query.TestPropAndSelectsNoMoreThanEitherSide`, `query.TestPropOrSelectsExactlyWhatEitherSideSelects`, `query.TestPropNotSelectsEachSpanThatTheQueryDoesNot`, `query.TestPropBelowSelectsFromTheRightSideAndIncludesChildren` |
| `never`, `some` and the counts say the same of a selection | PIPELINE.md, Checks | `check.TestPropOnACompleteRunExactlyOneOfNeverAndSomePasses`, `check.TestPropACountAgreesWithNeverAndSome` |
| A report does not depend on when traces were judged | PIPELINE.md, Checks | `check.TestPropAReportDoesNotDependOnWhenTracesWereJudged` |
| The anchor rule | PIPELINE.md, Checks | `check.TestPropACheckWhoseAnchorNeverMatchesFails` |
| An incomplete trace or run never gives a pass | PIPELINE.md, Checks | `check.TestPropLosingDataNeverMakesACheckPass`, `check.TestPropARunWithoutItsEndNeverPasses` |
| With checks: the child's code, else 4, else 3, else 0 | praytel(1), Exit status | `pipeline.TestPropAPlanOfChecksExitsAsItsWorstCheck` |
| A variable that nothing binds is rejected | PIPELINE.md, Table tests | `query.TestPropAVariableThatValidationAcceptsIsAlwaysBound` |
| A variable binds in the anchor and is used below it | PIPELINE.md, Table tests | `query.TestPropAVariableStandsForEachValueItsAnchorHas` |
| `A ~> B` and `count(A) >= N` | praytel(1), Queries | `query.TestPropAfterSelectsFromTheRightSide`, `query.TestPropACountKeepsAllOfTheSelectionOrNone` |
| A table has a row per selected span, sorted | praytel(1), Checks | `table.TestPropATableHasOneRowForEachSelectedSpan`, `table.TestPropATableDoesNotDependOnArrivalOrder` |
| A query prints as text that parses back to it | praytel(1), Queries | `query.TestPropAQueryPrintsAsTextThatParsesBackToIt` |
| The same run gives the same snapshot bytes | praytel(1), Snapshots | `tui.TestPropASnapshotDoesNotDependOnArrivalOrder` |
| A snapshot prints only when nothing is missing, else exit 3 | praytel(1), Snapshots | `tui.TestPropASnapshotHasNoProblemsOnlyWhenNothingIsMissing`, `pipeline.TestPropASnapshotRunExitsThreeUnlessNothingIsMissing` |
