---
title: Pipeline log
summary: What each phase of the pipeline change did, the checks that ran, where the work departed from the plan, and what to know.
weight: 82
---

# Pipeline log

One section for each phase of [Pipeline](PIPELINE.md). Each section has the
checks that ran, the departures from the plan and the items to know.

## Phase 1: `internal/projection`

Branch `pipeline-phase1-projection`.

Checks:
- `go test ./...`: pass. New tests in `internal/projection`: one per event
  type, arrival-order convergence (child before parent, log before span,
  late assignment, eviction of another trace), eviction, clone
  independence, version, revision and `SetNow`.
- `scripts/golden`: no golden changed.
- TUI benchmarks, 3 runs before and after (`benchstat`): no significant
  change. Geomean time −0.58 %; memory and allocations flat.
- `golangci-lint run` on the changed packages: 0 issues.

Departures:
- No `Children` or `Roots` accessors. No code uses them yet. Phase 3 adds
  them with the views that need them.
- `canonicalise` changes a clone of the forest instead of making a separate
  canonical order. The forest it was given does not change, which is the
  purpose of the step, with much less change to the render code.
- `spanView` and `logView` stay as type aliases of `projection.Span` and
  `projection.Log`, to keep the diff small.
- One test line changed (`tui_test.go`): it read the old `m.spans` map.

To know:
- Behaviour kept from the old reducer: if a declared (pending) log arrives
  after its real span, the span becomes a placeholder again. The correlator
  does not send events in that order. The tests use the real order.
- The status message is raw in the projection. The TUI sanitises it where
  it shows it.

## Phase 2: Plan types, stages, flags to plan

Branch `pipeline-phase2-plan`.

Checks:
- `go test ./...`: pass. New tests: plan validation (each rule), JSON round
  trip, one plan golden per flag set
  (`cmd/praytel/internal/args/testdata/plans`, `-update` rewrites them),
  `--print-plan` without a command, stage forms agree (`OnEvent` and `Lens`
  give the same spans), control events pass every stage.
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.
- No benchmark run: the TUI hot paths did not change. The snapshot now runs
  each event through one stage.

Departures:
- Stages are in `internal/stage`, not `internal/pipeline`. The pipeline will
  import the views, and the views use stages, so a separate leaf package
  prevents an import cycle.
- `logs` is a view option (`View.Logs`), not a stage. The snapshot needs
  the captured log lines to replay a failed child's output, so a stage must
  not remove them. Phase 4's `tree(logs=)` builtin agrees with this.
- The snapshot is one view, `snapshot`, with `sections` (`tree`, `graph`).
  The plan said views `tree` and `graph`. One document with one header and
  one exit decision is simpler as one view, and the golden format does not
  change. `tree` and `graph` remain the live views for TUI panes.
- No `--snapshot-attrs` is the stage `no_attrs`. The glob `-*` does not
  match keys that contain `/`, so it is not the same.
- The exit rule is `Sink.Exit`: the output decides the exit code (3 if
  incomplete; replay and the child's code if the child failed).
- `tui.SnapshotOptions.Attrs` stays. `tui.Snapshot` runs events through the
  `attrs` stage. Phase 3 removes the option when the snapshot view takes
  its stages from the plan.

To know:
- `--tui` is now a plan with two panes (`tree`, `graph`). The TUI renderer
  does not change until Phase 5.
- `--print-plan` prints JSON for any flag set and exits 0.

## Phase 3: Driver, views, triggers, sinks

Branch `pipeline-phase3-driver`.

Checks:
- `go test ./...`: pass. New tests in `internal/pipeline`: the snapshot
  through the driver is byte-equal to `tui.Snapshot` on the same events;
  fan-out to two outputs (a snapshot to a file and the stream to stdout) in
  one run; the exit sink's three rules (failed child, incomplete,
  interrupted); compile rejects an invalid plan, a TUI sink and an exit
  sink on a view that cannot report.
- The current `cmd/praytel` tests (stream, snapshot, failed-child replay,
  incomplete snapshot, signals) pass through the driver without change.
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- The end-to-end test with two outputs is in `internal/pipeline`, not
  `cmd/praytel`. The `cmd` tests run the built binary, and no flag makes
  two outputs before `-e` (Phase 4). Phase 4 adds the `cmd` test.
- The view contract is in a leaf package, `internal/view` (`View`,
  `Viewport`, `Reporter`, `Interrupter`). The views and the driver both
  use it without an import cycle.
- `Render` takes a viewport but no dirty set yet. Phase 6 adds the dirty
  set with the trigger `settled`.
- The driver runs the triggers `each` and `final`. `tick` stays with the
  TUI until Phase 5; `settled` comes in Phase 6. Compile rejects them.
- The stream view logs pressure warnings to the praytel logger, as before.
  `stream.Stream` stays as a thin wrapper on the view for its tests, whose
  span goldens name `stream.New` and `stream.Stream.Run`.
- `tui.SnapshotOptions.Attrs` stays for the `tui.Snapshot` helper that the
  tests use. The snapshot view ignores it: its attributes come from the
  output's stages.
- `internal/render/snapshot` is removed. The exit sink in
  `internal/pipeline` has its rules.

To know:
- The snapshot is built from the shared projection through the output's
  lens. Component colors decide where the tree draws its gutters and rules,
  so the snapshot view rebuilds them from the settled forest
  (`Model.recolor`): a component has a color when one of its real spans is
  a parent. Only "color or no color" shows in the ASCII snapshot.
- On an interrupt the driver keeps reading events until the channel
  closes, so the correlator never blocks. Before, the snapshot renderer
  returned at once and a goroutine read the rest.
- The incomplete message comes from the output's name:
  `praytel: snapshot incomplete: …` for the flag plan, as before.

## Phase 4: `--execute` (Starlark)

Branch `pipeline-phase4-execute`.

Checks:
- `go test ./...`: pass. New tests in `internal/plan/starlark`: each
  `testdata/*.star` (statements, a helper function, a loop, `load()` of a
  library) compiles to its JSON golden; a snippet table (expressions,
  lists, statements, two snippets, every join and validation error, the
  error position, a runtime error inside a function, an endless loop);
  `load()` rules (inside the directory, `.star` only, no cycles, no
  outputs while a module loads); `print()`.
- `cmd/praytel/internal/args`: each mode flag set and its documented `-e`
  form make byte-equal plans; `-e` with `--tui` or `--snapshot` is a
  usage error.
- `cmd/praytel` with the built binary: two outputs in one run (a snapshot
  to a file and the stream to stdout); a `.star` file; a bad snippet fails
  with its position before the child starts.
- `go test -fuzz FuzzSnippet -fuzztime 30s`: 1.6 M inputs, no panic, no
  invalid plan returned.
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- `go.starlark.net` has no release tags. The module is the pseudo-version
  `v0.0.0-20261021141710-4f4267fb140d` (2026-10-21).
- `exit` is a value that marks the output's sink, not `exit(code)`. The
  incomplete code is 3 for now; Phase 8 adds the check code.
- `tree()` and `graph()` take no arguments; `logs=` is on `snapshot()`
  only, the one view that has the option.
- The snapshot is `snapshot("tree", "graph", logs=False)`, as in Phase 2.
  Its sections render tree first, whatever order they are given in, so
  the plan matches `--snapshot`.
- An output's name is its pane name, or else its view kind. This makes
  the `-e` forms equal to the flag plans.
- `settled` is defined but the driver rejects it until Phase 6.
- A plan with TUI panes and other outputs is an error until Phase 5.
- A script's work is capped (10 M Starlark steps), because the scripts
  may use `while` loops and run before the child starts.
- Plan errors print as `praytel: plan: <file>:<line>:<col>: …` and exit 1,
  for `--print-plan` too.

To know:
- The reference page (`docs/reference/praytel.1.md`) has a Plans section:
  the builtins and the `-e` form of each mode flag.
- `print()` in a script writes to stderr.
- Commit signing (1Password) failed for this phase's commit with "failed
  to fill whole buffer". The work stays staged; see the note at the end
  of this log.

## Phase 5: The TUI as panes

Branch `pipeline-phase5-panes`.

Checks:
- `go test ./...`: pass. New TUI tests: three panes cycle with ctrl+g in
  plan order; a stream pane shows the stream's lines and the footer names
  the pane; a pane's stages (`attrs("-secret")`) hide attributes in that
  pane only and do not change the forest; the default panes are tree then
  graph. New driver tests: TUI outputs compile into panes in plan order;
  a plan with panes rejects stdout and stderr outputs; the TUI gets every
  event while a file output runs beside it; a TUI that ends does not block
  the driver.
- The current TUI tests pass without change (ctrl+g still toggles tree and
  graph with the default panes).
- Pseudo-terminal smoke test of the built binary: three panes (`calls`,
  `map`, `logs`) and a snapshot to a file; ctrl+g showed `map 2/3` then
  `logs 3/3`; ctrl+q exited 0; the file held the child's span.
- TUI benchmarks, 3 runs against the Phase 0 baseline: no significant
  change (geomean −0.04 %; memory and allocations flat).
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- The TUI keeps its own projection and its interactive loop. The driver
  passes it every event and runs every other output. The plan wanted the
  driver to own one projection and render the panes each tick. That needs
  either a lock on the TUI's hot path (Bubble Tea reads the model on its
  own goroutine) or most of the 1,400-line TUI model rewritten; both put
  the tuned search, scroll and graph layout at risk. Panes, their stages,
  tabs and sharing a run work without it.
- The search box is not a stage. Fuzzy search stays view state, so a query
  change does not recompile the pane's plan. Phase 7 adds a query mode.
- Panes cycle with ctrl+g; the footer shows `name i/n`. There is no tab bar.
- A plan with panes can only send other outputs to files: the TUI owns the
  terminal, and a stdout or stderr output would write over it.

To know:
- When the TUI quits early, the driver stops passing it events, so the
  correlator never blocks. Before, nothing read the events after a quit.
- `stream()` can now be a pane (`stream() | tick | pane("logs")`).

## Phase 6: Trace state (live, settled, final)

Branch `pipeline-phase6-settle`.

Checks:
- `go test ./...`: pass. New projection tests (a fake clock through
  `SetNow`): settled, live again on a late span with a higher revision,
  settled again; an open real span keeps a trace live while synthetic and
  declared spans do not; an evicted trace is forgotten; a drain finalizes
  everything; the incomplete reasons; the one-trace lens.
- New driver tests (an injected clock and tick channel, no sleeps): a
  settled output sends a trace once it settles, again with a new revision
  after a late span, and a still-open trace as `final` at the drain; an
  evicted trace is never sent; a file per trace from `{test.name}`, with an
  attribute of `../escape` kept inside the directory and no file for a
  trace without the attribute.
- `go test -race -count=5 ./internal/pipeline/`: pass.
- `cmd/praytel` with the built binary: `tree() | settled | stderr` with
  `--settle-after=50ms` sends the trace once; `file("out/{name}.txt")`
  writes the trace's file.
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- The revision is the count of events that touched the trace (it was
  already in the projection). It only grows, so `(trace, revision)` stays
  unique; it does not count "settles".
- `drain_timeout` is not an incomplete reason. No event says the drain hit
  its hard cap; the reasons are `missing_span`, `unknown_parent`,
  `open_span` (only once final) and `shed`.
- Away from the TUI, `tree()` and `graph()` print as the snapshot does
  (plain, order-independent). Their header is the snapshot header.
- A per-trace output sent to stdout, stderr or one file gets a line
  `# trace ID revision N STATE` before each trace. A file per trace gets
  no header, so it can be a golden.
- An exit sink needs the trigger `final` and one file: the exit code is a
  decision about the whole run.
- `scripts/golden` is unchanged, as the plan says. It could now stamp a
  package's goldens in one praytel run with
  `file("testdata/{test.name}.golden")`; that change is for later.

To know:
- Per-trace files are written with mode 0600 in directories of 0750
  (gosec). Git keeps only the executable bit.
- A placeholder value is one path element: `/`, `\` and NUL become `_`,
  control characters go, and a leading `.` gets a `_` in front. The traced
  program sets these values, so it must not choose where praytel writes.

## Phase 7: Query language and the `where` stage

Branch `pipeline-phase7-query`.

Checks:
- `go test ./...`: pass. New tests in `internal/query`: parse and format
  (17 cases, each round-trips), parse and type errors (18 cases, with the
  column), evaluation on an asymmetric trace (32 queries: intrinsics,
  attributes, resource, types that do not convert, missing fields, `>`
  against `>>`, a log selector inside structure, `&&` across records,
  `&`, `||`, `!`), log evidence, the path view, record-local
  classification, glob to regexp.
- `go test -fuzz FuzzParse -fuzztime 30s`: 2.9 M inputs; every query that
  parses formats to text that parses back to the same text.
- `internal/filter` now matches with compiled queries; its randomised
  reference test (the old `path.Match` rules, 7 queries × 25 seeds × 300
  events) and its other tests pass unchanged.
- Filter benchmarks, 3 runs before and after: time −14 % (geomean; one
  regexp instead of up to two `path.Match` calls), memory +2.5 %,
  allocations +2.6 %.
- `internal/stage`: the `where` lens is the path view; it follows the
  forest as it changes; on events it keeps only the selected logs and
  passes everything else.
- `internal/plan/starlark`: 14 builders each equal their query string;
  builder errors; piping a selection into an output asks for `where()`;
  the stream accepts only a single-log query.
- TUI: a `/` search shows the path of the query and replaces an older
  query; a bad query shows its error in the footer and hides nothing;
  fuzzy search is unchanged.
- `cmd/praytel` with the built binary: `where(span(name = …))` keeps the
  span; a query string that selects nothing drops it.
- TUI benchmarks (tree and graph), 3 runs against the Phase 0 baseline:
  no significant change (geomean −1.3 %).
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- `internal/filter` keeps its incremental engine (live admission with
  counts above and below each span). It compiles its globs to queries and
  matches with them; its own glob matcher is gone. Replacing the engine
  with whole-trace evaluation would lose live admission and its
  performance work.
- Query syntax beyond `design/IDEAS.md`: `&` (items in both) and `!` on a
  selection (spans not in it), so the Starlark operators `&` and `~` have
  a text form. Single-quoted strings work too, for shell quoting.
- The search box is not a stage: `/` turns on query mode in the TUI's own
  search, as Phase 5 noted.
- `span:duration` and `trace:duration` wait for Phase 9; `query check`,
  `fmt` and `explain` subcommands and NDJSON output are not part of this
  plan.

To know:
- The projection now keeps a span's kind and resource attributes, and a
  log's source, severity and attributes, for queries.
- Synthetic spans (praytel's orphan holders) and placeholders (spans logs
  named that never arrived) cannot be selected.
- An integer attribute and a number literal compare as float64, so values
  above 2^53 can compare equal when they are not.

## Phase 8: Checks and the exit sink

Branch `pipeline-phase8-checks`.

Checks:
- `go test ./...`: pass. New tests in `internal/check` on hand-built
  traces: `never` (pass, fail, with structure), `every` (pass, an anchor
  without an item, `at_most`, `at_least`), `some`, a count on its own,
  the anchor rule ("check never exercised", for `never` and `every`), an
  incomplete trace that never passes, a late span that turns a failure
  into a pass at a new revision, a judgement kept after its trace is
  evicted, NDJSON records.
- `internal/plan/starlark`: `testdata/checks.star` (the design document's
  checks and its table test) compiles to its golden: 8 checks, the
  `at_most` inside `every` taken over and not declared twice.
- `cmd/praytel` with the built binary: `some` passes (exit 0); `never`
  fails (exit 4); an anchor that never matched fails; a named count;
  `--format=ndjson`; a failed child's code (7) wins over a failing check.
- The demo shop, for real (`demo/checks/shop.star`, 5 checks over the
  shop's traces and logs): all pass, exit 0. With a sixth check for a
  span the shop never makes (`Orders.Ship`): exit 4, and the report names
  each `Orders.Create` span without one.
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- Every check uses the trigger `settled`: it judges each trace as it
  settles and reports once, at the end. `never` on a single record does
  not fail at the moment the bad record arrives; the exit code comes at
  the end either way.
- The plan's `Check` holds `kind`, `select`, `anchor`, `count` and `name`;
  the anchors are found when the check is compiled, not stored.
- Starlark counts declare themselves when they are made; `every(has =
  count)` takes the count back. This is how `at_most(...)` works both on
  its own and inside `every`.
- `never` fails on an incomplete trace when it finds a bad item (the item
  is there whatever else is missing); every other check gives
  `incomplete` for an incomplete trace.
- No check pane in the TUI. The TUI runs its panes on its own projection
  (Phase 5); a check pane would judge the whole run on every tick.
- No tests added inside `demo/workloads/shop`: it is a program, not a
  test package. `demo/checks/shop.star` checks it from outside instead,
  as a user would.

To know:
- Exit codes: a failed child's code, else 4 for a failed check, 3 for an
  incomplete one (or an incomplete snapshot), else 0.
- `Plan.Explain` no longer escapes `<`, `>` and `&`, so queries read as
  written in `--print-plan` and the plan goldens.
- Common real-world traces are incomplete: a span whose parent lives in a
  service that does not export to praytel gives `unknown_parent`, and the
  check reports `incomplete` (exit 3) for that trace.

## Phase 9: Variables, counts, order, duration, table

Branch `pipeline-phase9-expressions`.

Checks:
- `go test ./...`: pass. New query tests: parse and format of variables,
  arithmetic with precedence, `count(…)`, `~>`, durations (11 cases, each
  round-trips); errors (9 cases); evaluation (13 queries): a variable bound
  per test and used below it (two right, one wrong), arithmetic, span and
  trace durations, counts in a trace and under an anchor, sibling order;
  `BindSpan` and `Vars`.
- `go test -fuzz FuzzParse` with the new syntax in the seeds: 6.5 M inputs,
  no round-trip failure. (A first run seemed to stall; it was the fuzzer
  minimizing new inputs: with `-fuzzminimizetime 0` it runs steadily.)
- `internal/check`: a property over unknown inputs (`every` with `$x`)
  passes when every output is double its input and fails on exactly the
  wrong test; the N+1 check (`at_most(3, …)` under a server span) fails
  with "GET /orders (r) has 4".
- `internal/table`: TSV with a header, sorted rows, missing fields empty,
  tabs replaced; NDJSON; a bad column is rejected.
- `internal/plan/starlark`: 6 expression builders equal their query text
  (`longer_than`, `shorter_than`, `after`, `var` with arithmetic and unary
  minus); builder errors; a property check and a table in one script.
- `cmd/praytel` with the built binary: `table(…) | final | stdout` writes
  the header and the child's span.
- Filter benchmarks against the Phase 0 baseline: still −13.6 % time
  (the evaluator rewrite did not change it).
- `scripts/golden`: no golden changed.
- `golangci-lint run ./...`: 0 issues.

Departures:
- A count in query text is `count(X) OP N`: it keeps the items of X when
  the trace has that many. The `at_least` / `at_most` / `exactly` checks
  stay as they were (Phase 8); they do not compile to `count(…)`.
- Sibling order is `A ~> B` (B with an earlier sibling in A) in text and
  `b.after(a)` in Starlark. TraceQL's `~` (any sibling) is not added.
- Variables bind on the left of `>`, `>>` and `~>`, and in the anchor of
  `every`; elsewhere an unbound `$x` matches any value and binds nothing.
- The table's columns are span fields, not variables: a row is one span.
  To see an input and an output side by side, select the spans that hold
  both, or use a check with a variable.
- Durations are Go durations (`1h30m` formats as `1h30m0s`).

To know:
- An `every` with a count fails even on an incomplete trace when the count
  is over its upper bound: missing data can only add items. A count under
  its bound on an incomplete trace is `incomplete`, as before.
- Arithmetic on two integers stays an integer, except `/`; anything else
  is float64.

## Starlark-only queries (milestone 2)

These sections record the tickets under #62. The design is in
[STARLARK-QUERIES.md](STARLARK-QUERIES.md). Each ticket has one commit on top of
Phase 9.

### #63: A reference evaluator

Checks:
- `proptest.Reference` is a second evaluator. It decides one record at a time
  from the text of the design, with no index and no sets. The properties
  compare it with `query.Eval` on generated runs and queries, awkward runs
  included. 20 000 cases pass.
- New set laws (De Morgan, distribution, idempotence), independence from the
  order of arrival, and a slow model of the path view: 20 000 cases pass.
- Seventeen deliberate mistakes in `eval.go` and `path.go`, one at a time:
  the properties found each one.

Departures:
- The ticket asks for `math/rand` generators with a seed. The stack already has
  `internal/proptest`, which uses `pgregory.net/rapid`: it gives a seed and also
  makes a failing case small. The new code uses it. There is no new dependency.
- The reference is in `internal/proptest`, not in a package below
  `internal/query`, because the generators are there.

To know:
- The comparison found no mistake in the evaluator of Phase 9.

### #64: `-e` is given one time

Checks:
- A second `-e` or `--execute` prints the message of the ticket and is a usage
  error. One `-e` with a list declares each output. Each mode flag gives the
  same plan as its one `-e` form.
- No plan golden changed.

Departures:
- An empty `-e` is a usage error too. Before, it failed later with "declared no
  outputs".

### #78: No global reassignment

Checks:
- Seven programs, each as `-e`, as a file and as a loaded module: a second
  assignment, `+=`, two loops with one variable and an assignment in a loop are
  errors with the two positions. Local names change freely.

### #65: A builder form for each tree

Checks:
- For a random tree, a test writes the builder calls in any order, runs them
  and gets the same tree (5 000 cases). The writer is in the test. It does not
  use the code that it checks.
- Each query of the Phase 7 and Phase 9 tests has a builder form with the same
  result.
- `~m` holds on a record if and only if `m` does not, also when the record does
  not have the field; `~~m` makes the tree of `m` (5 000 cases).
- `always(a, s)` has the verdict of `never(a & ~s)` when `a` matches, and is
  "never exercised" when it does not (3 000 cases, with incomplete runs).

Departures:
- The builders are in a new package, `internal/selection`, from this ticket on.
  #66 asks for a package that the plan can import.
- The trees have one normal form. A selector has one condition for each field.
  The conditions are in a fixed order, whatever the order of the arguments. An
  `and`, `or` or `not` across two fields of one record has no tree of its own:
  use `&`, `|` and `~` on selections. The generator of the property tests
  makes this form. As a result the order of the attributes in
  `testdata/checks.json` changed here.
- Three additions that the ticket does not list: `both(a, b)` for the node
  that the text wrote as `a && b`; `m & n` and `m | n` for two matchers on one
  field; and `var("x") + "200ms"`. Without them some trees have no builder form.
- `log(...)` accepts `severity_text`.
- `span:id`, `span:parent_id` and `trace:duration` have no keyword. #67 makes
  them columns only. A structural selection does their work.
- `always` refuses `a` and `s` that both select logs. `~s` gives spans, so
  `a & ~s` would accept a wrong log on a span that also has a correct log.
- A selection has a maximum of 10 000 parts. A loop that doubles a selection
  makes a very large tree in few steps, and the step cap does not stop it.

### #66: Canonical text

Checks:
- `Parse(Format(tree))` gives the tree back, and the text is stable, for random
  trees and for strings, floats, integers and durations at their edges (5 000
  cases each). The tree from the text and the tree from the query text select
  the same on random runs.
- `FuzzParse` of `internal/selection`: 815 000 inputs in 40 s, no failure.
- `load`, `output`, a check, a statement and an assignment are errors. Each
  error starts with the line and the column.

Departures:
- The two functions are `selection.Format` and `selection.Parse`, in
  `internal/selection`. This is the package that the ticket asks for: the plan,
  the checks, the stages, the table and the TUI can import it.
- A glob becomes its regular expression in canonical text: `glob("a*")` is
  `match("a.*")`. The tree has no glob.

To know:
- For an error of syntax the column can be that of the end of the wrong word.
  Starlark reports it so.

### #67: The plan stores canonical text

Checks:
- Each selection and each check name in a plan, copied into `-e`, makes the
  same plan: for the plan goldens and for random checks (100 cases on each
  run).
- `testdata/checks.json` changed only in its selections and check names. No
  rendering golden changed (`scripts/golden`, then `git diff`). `make
  golden-check` needs `dagger`, which the machine did not have.
- The checks of `demo/checks/shop.star` pass against the `shop` demo.
- The reference test of the filter passes with no change. For the benchmarks,
  refer to #68.
- Each field that `ParseField` accepts has a column name. A name in the old
  form, such as `span:name` or `input`, gives an error with the new form.

To know:
- The TUI evaluates the text after `/` one time for each change, not for each
  frame.

### #68: Remove the query text

Checks:
- The evaluator agrees with the reference of #63. The reference lost only the
  cases that the tree cannot make now: `!=`, `!~`, and a comparison of a span
  ID, a parent ID or the duration of a trace.
- Coverage of `eval.go` from the tests of `internal/query` is 93.5% (319 of 341
  statements). Before this ticket it was 90.7% (311 of 343).
- Benchmarks against `49fbd46`, six runs of each side in turn: the allocations
  of the filter and TUI benchmarks are the same. The times are in the noise of
  the machine (2 of 17 differ, by 7% and 10%, with equal allocations, in code
  that this work does not change). `make bench-diff` needs `dagger`.

Departures:
- Errors name a field as the builders do (`attrs["k"]`, `service`).
- `query.Check` permits only at least, at most and exactly for a count, because
  the builders make no others.
- `design/IDEAS.md` still shows the old text. It is a list of ideas from before
  the design, and it tells agents to ignore it.

### #69: Refuse `and`, `or` and `not`

Checks:
- `and`, `or`, `not`, `if`, `bool()`, `any()` and the `if` of a comprehension
  on a selection, a matcher, a variable, a check and an output give the error.
  Snippets, files, modules, functions from a module, and `selection.Parse` are
  tested.
- `Parse` rejects each text that makes such a record, so the property of #66
  (canonical text makes its tree) also shows that canonical text makes none.

Notes:
- The message has the line and the column. The frame of the running thread
  gives them. The column is that of the last call or name in the value, for
  example the `(` of `span(...)`, because that is the last instruction that
  Starlark did.
- If the use causes a different error, a script gives the two errors. `Parse`
  gives only the use.
- `never`, `some`, `every` and `always` now return a check, not `None`. A check
  that a module makes with `at_least`, `at_most` or `exactly` joins the plan
  when the script gives it to `output`. Before, it was lost with no error.

### #70: Structure operators

Checks:
- The generator makes the new nodes, and the evaluator agrees with the
  reference (3 000 cases). The reference evaluates `within` and `between` as
  their long forms, and `a << b` and `a.before(b)` one pair of spans at a time.
- Properties: `a << b` against `a >> b` for each item of `a`; `before` against
  `after` for each parent; the two shorthands against their long forms.
- Incomplete traces: the runs of these properties have parents that never
  arrived, parent cycles and placeholders, as for `>>`.

Decisions:
- Canonical text keeps the shorthand. The tree has nodes for `within` and
  `between`. Thus a plan is short, and praytel evaluates the inner selection
  one time.
- In `a << b` and `a.before(b)`, `a` binds a variable and `b` uses it. The rule
  is the same for each relation: the upper or the earlier side binds.
- Anchors of a check: the left side of `<<`, the argument of `within`, and the
  two ends of `between`. The long form of `between(a, b)` has only `a` as an
  anchor. We add `b`, because a check in a scope with no end also examines
  nothing.

Departure:
- The anchor rule now also finds the relations inside `after` and `count`.
  Before, `never(count(a >> b, at_least = 2))` passed if `a` never matched.

### #71: A lens that adds no spans

Checks:
- Properties: `where(s)` shows what the reference evaluator selects and no
  other span; `where(path(m))` shows the path view of the reference; a mark is
  where spans are hidden, below the nearest ancestor on show, and nowhere else;
  an extra span between two spans adds no line; the arrival order has no effect.
- A lens from a module gives the same plan as the lens in place.
- `demo/checks/charge.golden` is a golden of part of a `shop` run. Three runs
  gave the same bytes.
- The rendering goldens do not change (`scripts/golden`, then `git diff`).

Benchmarks (ten runs of each side in turn, against `49fbd46`):

| Benchmark | Before | `path(m)` | `m \| span() << m` |
|---|---|---|---|
| TUI tree, 100 traces of 50 spans | 10.5 ms | 10.7 ms (p = 0.80) | 6.2 ms |
| TUI tree, 400 traces of 50 spans (median of 5) | 60 ms | 55 ms | 29 ms |
| TUI tree, 10 traces of 50 spans | 0.62 ms | 0.58 ms (p = 0.48) | 0.37 ms |
| Snapshot of a match, 100 traces | 173 ms | 162 ms (p = 0.06) | not measured |

The lens of a user shows fewer spans than `path(m)`, so it takes less time.

Decisions:
- Canonical text keeps `path(m)`, for the same reasons as in #70.
- If the way up from a kept span meets a span that never arrived, or a cycle,
  the span keeps its parent. The snapshot then reports the missing parent.
  A span with no kept ancestor is a root and has no mark.
- Two `where` stages: the second one sees the tree of the first one, with its
  connections.
- `where(log(...))`, and `path` or `within` of it, show only the logs that the
  query selects. A span that stands in for an unknown span stays, to hold them.

Departure:
- The metamorphic property holds, but for one mark. If the two spans were
  parent and child, the child gets a `…`. This is necessary: the property of the
  marks demands it. In a snapshot, a mark is the last thing that sets the order
  of spans, so a new mark does not move a line.

### #72: Near misses in check failures

Checks:
- Golden files of 14 checks, as text and as NDJSON
  (`internal/check/testdata/nearmiss.txt` and `.ndjson`).
- `TestPropNearMisses` reads the NDJSON report and tests each near miss with
  the reference evaluator: its identity fields hold, the fields that it shows
  are the fields that fail, and the selection does not match it. The property
  also finds candidates in a slow way, so "no candidate" is correct. 6,000
  cases pass.
- The order of near misses does not change with the arrival order.
- Ten runs of a check that passes on 200 traces of 40 spans:
  49.6 ms before, 43.8 ms after (p = 0.68). 141 more allocations of 3,300, all
  in the parser of the selection, and none for each trace.
- 13 of 14 deliberate faults make a test fail. The other one removes an early
  return that only saves time.

Decisions:
- A near miss explains a check that has too few spans: `some`, a count that is
  too low, `every`, `always`, and an anchor that never matched. A check that
  fails because it found too much (`never`, `at_most`) shows the spans it
  found, and has no near miss.
- Log selectors have no identity field. A check of logs only has no near miss
  and no "no candidate" line.
- `~eq("x")` and `exists()` on a name do not identify a span: almost all spans
  match them.
- `every` looks first below the anchor that failed, and with the values that
  the anchor gives to variables. `always` looks only at the spans that break
  the rule.
- A selector below `~` is not used. The check does not want a match of it.
- The trace label uses the attribute of the first span whose key ends in `id`
  (`order.id`), and the start of the trace ID if there is none.

Departure:
- The header of the report does not change (`praytel: check NAME: FAIL`). The
  design shows `FAIL NAME: 0 matched` on one line.

Repaired:
- An anchor inside `has` that uses a variable of the first argument of `every`
  was judged without the value of the variable. The check then failed with
  "check never exercised" although the anchor matched. This fault was there
  before this milestone (`TestAnAnchorSeesTheVariables`).

### #77: The text of an output

Checks:
- Property: the text from `FormatOutput` of a random valid output compiles to
  the same stages and the same view.
- One golden text for each stage and each view, and for each check with and
  without a name.
- Each output in the plan goldens, also those of the flags, has a text that
  makes it again.
- `FuzzFormatOutput`: 20 seconds, no failure. The text is one line and has no
  `and`, `or` or `not`.

Decisions:
- The description in error messages is the same text. It now has the parts in
  a fixed order: stages, view, trigger, sink, `exit`.
- The name of a check that has no `name` argument comes from the same function.
  Thus the name and the program cannot be different.
- `tui.Pane` holds the program. `internal/pipeline` sets it for the panes of a
  plan.

### #73: The program of a pane

Checks:
- A TUI test for each row of the table in the ticket, and for the other
  errors: no view, a trigger or a sink, a view and checks together, an empty
  program, a syntax error, an unknown name.
- Tests for each key, for a program that runs two times, and for a change and
  a change back.
- Property: a selection in `/` shows the same spans as `where(path(s))` after
  the stages of the pane, on random forests. The selections include `path` and
  `within`.
- Property: a pane of checks gives at the end the same report as `-e`. The
  pane opens at a random event, and the ticks are random.
- Property: a pane program makes the same stages and view as the same text in
  `output(...)`.
- `FuzzPaneProgram`: 45 seconds, no failure after the repairs. An error is one
  line, and a complete program is never taken for one that continues.
- A test counts how frequently the checks judge: not on a tick with no settled
  or changed trace.

Decisions:
- Praytel runs a program outside the update of the TUI. If the user types or
  presses Esc before the result arrives, praytel ignores the result.
- `table()` and `snapshot()` can have the trigger `tick`, and thus can be a
  pane of a plan. Without this, a pane program could not go in a file (#74).
- Before the end of the run, a check in a pane is `INCOMPLETE` or `FAIL`. It
  is never `PASS`, because a later trace can break it.
- A pane of checks that opens late learns which traces were evicted and
  whether data was shed.
- `/` does not filter a stream or checks. A stream did not have a filter
  before, and a filter must not change a verdict.
- `ctrl+w` in the editor deletes a word. This is the key of the `textarea`.

Departures:
- The property tests use `internal/proptest`, as all tests in this repository
  do now. They do not use `math/rand` directly.

Notes:
- A new stream pane gets the logs that came before it from the projection. A
  log that got its span late has one line there, not two.

Repaired:
- The search ignored a typed space, because Bubble Tea gives it as a different
  key type.
- A slow frame of one pane could show in a different pane with the same view.

### #74: Write a pane, and complete names

Checks:
- Property: for a random pane program, the file from the writer compiles to a
  plan with the same stages and view, or the same checks. The programs have
  comments, names, functions and different layouts of the last expression.
- The writer also makes this check itself before each write.
- A test writes a view, compiles the file and shows it. The screen is the same.
- Tests for each refusal: a run error, an ID, a timestamp and a volatile key.
- Tests for each answer when a pane closes, and for each case with no question.
- Tests for the completion of builders, matchers, names and keys.
- `FuzzPaneProgram` also writes and completes each text.

Decisions:
- The key is `ctrl+s`. It opens a line with `w NAME.star`, as in Vim. `w!`
  replaces a file that the pane did not write, or that changed after that.
- `ctrl+s` in the editor writes the text in the editor. If the text does not
  run, the editor opens again with the error.
- The volatile list is `volatileKeys` in `internal/plan/starlark/write.go`: IDs,
  processes and the ports of clients, with their names from the OpenTelemetry
  conventions. A program can use `exists()` and `var()` on such a key.
- The writer finds IDs and timestamps in the text and in the plan. Thus it also
  finds a value that the program puts together from parts.
- A number is a timestamp if it is a Unix time from 2020 to 2035. This range
  does not have 1073741824 or 2147483648, which are frequent sizes.
- A change of the program and a change back is no change. A copy of a pane
  starts with no change.
- `--tui` and `-e` can be used together now. If the file has no pane, praytel
  shows the default panes.

Limits:
- A text of 16 digits, for example a card number, is refused as a span ID.
- `--tui -e` with a file of checks is an error, because the checks print to the
  terminal. The file of a pane of checks is for `praytel -e`.
- Praytel does not ask when you quit with a changed program.

### #75: Guide, reference and recordings

Checks:
- `TestQueryGuide` runs each block of `docs/guides/queries.md` against the shop
  demo: a selection selects something, a program runs, and a command gives the
  output that the guide shows.
- The commands that open the TUI are in the recording `starlark-queries`.
- `charge.star` in the guide is the same file as in the recording
  `golden-between`. The test compares them.

Decisions:
- The guide came from the branch `design-starlark-queries`. These parts of it
  were not correct: `:` is the editor of a pane and `/` is the filter; the
  example joined a matcher to a selection; the shop gives the status `unset` to
  a payment that did not fail, and not `ok`; the output did not show all the
  selected spans.
- A snippet that continues on a second line needs a bracket around it. The guide
  has it on one line.

Departures:
- The two recordings were not made with Dagger. The machine could not get the
  Dagger engine or the VHS image. They were made from the same tapes with VHS
  v0.10.0 and ttyd 1.7.4. They have no stamp, because a stamp says that
  `make docs` made the recording.
- Thus `make docs-check` does not pass. It did not pass before this milestone:
  the other three recordings have no stamp. `make docs-refresh` on a machine
  with Dagger records all five and writes the stamps.

### Performance review

A review of the milestone for speed. Each change is in the commit of the ticket
that it concerns.

Benchmarks added, each in the commit before the feature it measures where the
code allows, so that `make bench-diff` on that pull request shows the cost:
- `BenchmarkEval` (`internal/query`): one trace indexed and one query evaluated,
  for each relation, on a wide and a deep trace. The new operators join it
  in #70 and `path` in #71.
- `BenchmarkParse` and `BenchmarkFormat` (`internal/selection`).
- `BenchmarkCheck` (`internal/check`): a check that passes, and `some`, `every`
  and `always` that fail. It replaces `BenchmarkPassingCheck`.
  `BenchmarkInterim` is the report of a pane of checks.
- `BenchmarkWhereLens` (`internal/stage`): the where stage without the drawing,
  on many traces and on one deep trace.
- `BenchmarkPaneNewData`, `BenchmarkOpenStreamPane`, `BenchmarkEditorKey` and
  `BenchmarkCompleteKey` (`internal/render/tui`).

Changes (six runs of each side in turn; the same benchmarks without and with
the change):

| Benchmark | Without | With |
|---|---|---|
| `some` that fails, 200 traces | 78 ms, 25 MiB | 48 ms, 7.1 MiB |
| The same check, passing | 34 ms | 34 ms |
| Interim report, 1 of 200 traces failed | 1.43 ms, 784 KiB | 0.66 ms, 49 KiB |
| Interim report, all 200 failed | 51 ms | 16 ms |
| `where(s)`, 2000 spans below a chain of 50 | 12 ms | 2.0 ms |
| `where(s)`, 2000 spans below a chain of 200 | 43 ms | 2.1 ms |
| `where(path(s))`, the same trace, chain of 200 | 2.7 ms, 1.78 MiB | 2.2 ms, 1.58 MiB |

- Near misses (#72): the report keeps the three closest as it reads the
  candidates. It did sort them all, and made the text of both sides for each
  comparison. The label of a trace is made once for the trace.
- Near misses read every trace only for a selection that the whole run has too
  few of. Without one they index the traces that failed, in one pass
  (`query.TracesWhere`).
- `where(s)` (#71) keeps the answer for each hidden span that it passes on the
  way up to a span on show. It did walk up again from every span.
- A trace makes the list of its children once (#70).

To know:
- A failed check still costs more than one that passes (48 ms and 34 ms
  above). What is left is the evaluation of each selector in each trace.
- Judging takes 20 times as long for 4 times the traces (`BenchmarkCheck`,
  never/pass: 1.8 ms for 50 traces, 34 ms for 200). `Forest.Incomplete` reads
  every span of the run for each trace. It is from Phase 6 and is not changed
  here.
- A relation whose upper side gives a variable a value evaluates the lower side
  once for each span of the upper side (`desc-var` and `above-var` in
  `BenchmarkEval`: 16 times the cost for 4 times the spans). Not changed.
- A snapshot pane draws the whole snapshot each time the forest changes: about
  110 ms for 100 traces of 50 spans (`BenchmarkPaneNewData`). Not changed.
- A pane of checks in which every trace failed looks for near misses in all of
  them on each report: 65 ms for 100 traces. Not changed.
- To make a selection from its text takes 8 µs for one selector
  (`BenchmarkParse`). A check with two conditions takes 15 µs to make, and took
  2 µs from the query text. It is done once for a stage or a check, and for
  each key of a search.
- If the way up from a span on show goes through hidden spans back to itself,
  the span is shown as its own parent. A test showed it; it was so before this
  review and is not changed.
- `make bench-diff` was not run: no Dagger on the machine. The comparison was
  made with `benchstat` on runs of both sides in turn.

## Review decisions

These decisions came from the review of
[Starlark queries](STARLARK-QUERIES.md), in December 2026.

Decisions:
- More than one `exit` sink is permitted. The rule stays: a failed child's
  code wins; if not, praytel exits with the highest code from its sinks and
  checks. A plan with more than one `exit` sink is not rejected.
- `-e` is given one time. The code must reject a second `-e` as a usage
  error.

To know:
- When the child fails, each `exit` sink of a snapshot output replays the
  child's captured output to stderr (`exitSink.Close` in
  `internal/pipeline/sink.go`). Thus two such sinks print it two times. A
  check output does not replay. This is from a read
  of the code; no test covers it and it is not fixed.

## Commits

Phases 1, 2 and 3 are commits on their branches, pushed. From Phase 4 on,
commit signing (1Password) failed with "failed to fill whole buffer" on
every try; praytel's signing was not bypassed. The work is kept as
cumulative patches in `.pipeline-patches/` (not committed):
`phase4.patch` (also staged), and `through-phaseN.patch` for N = 5 to 9,
each against the Phase 3 commit. `.pipeline-patches/commit-phases.sh`
makes one signed commit per phase on its own branch and pushes it, once
signing works.
