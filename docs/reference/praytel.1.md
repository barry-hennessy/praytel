---
title: praytel(1)
summary: Run a command and print its logs and OpenTelemetry traces as one joined view.
weight: 10
---

# praytel(1)

## Synopsis

```
praytel [flags] -- command [args ...]
```

## Description

`praytel` runs `command` to completion, forwards signals to it, captures its
stdout and stderr, receives the OTLP traces and logs it exports, joins them and
prints a unified view. The `--` separator is required.

By default the output is an append-only stream. `--tui` renders a live
trace/span tree instead.

## Flags

### Rendering

| Flag | Default | Meaning |
|---|---|---|
| `--tui` | off | Render an interactive live trace tree. |
| `--snapshot="tree graph"` | off | Print one deterministic plain-text snapshot of the trace tree and/or component graph (see [Snapshots](#snapshots)). No default: give at least one view, with `=`. Cannot be combined with `--tui`. |
| `--snapshot-attrs="GLOBS"` | none | Span attributes to show in a snapshot: whitespace-separated key globs, `-` excludes (excludes win). Bare `--snapshot-attrs` shows all; `"-c"` shows all but `c`. Always give a selection with `=`. |
| `--snapshot-logs` | off | Include log lines (and captured stdout/stderr) in a snapshot. |
| `-e`, `--execute=CODE\|FILE.star` | none | Declare the outputs in Starlark instead (see [Plans](#plans)). A value ending in `.star` is a file. Given once. Cannot be combined with `--snapshot`. With `--tui`, adds the default panes if the code declares none. |
| `--print-plan` | off | Print the plan the other flags make, as JSON, and exit. Needs no command. |
| `--format=text\|ndjson` | `text` | How [checks](#checks) and tables report. |

### Ingest and drain

| Flag | Default | Meaning |
|---|---|---|
| `--grpc-port PORT` | `4317` | OTLP gRPC listen port. |
| `--http-port PORT` | `4318` | OTLP HTTP listen port. |
| `--drain-idle DURATION` | `250ms` | Idle time with no OTLP after child exit before drain completes. |
| `--drain-timeout DURATION` | `2s` | Hard cap on drain after child exit. |
| `--settle-after DURATION` | `500ms` | Quiet time before a trace whose spans have all ended counts as settled (see [Plans](#plans)). |

### Memory limits

| Flag | Default | Meaning |
|---|---|---|
| `--max-spans N` | `1000000` | Maximum retained spans, including pending and orphans. |
| `--max-log-lines N` | `1000000` | Maximum retained log lines, including pending and orphans. |

When a limit is reached praytel evicts the oldest closed traces, then sheds the
newest data. It reports both on stderr.

## Environment

Praytel sets these variables for the child so its OpenTelemetry SDK exports to
the in-process receiver. Any `OTEL_EXPORTER_OTLP_*` variables inherited from
the caller's environment are replaced.

| Variable | Value |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The gRPC receiver. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` |
| `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` | The HTTP receiver's `/v1/logs` path. |
| `OTEL_EXPORTER_OTLP_LOGS_PROTOCOL` | `http/protobuf` |

## TUI keys

Typing edits the search. Trace search is a subsequence match over span names
and attributes; a single matching span surfaces its whole trace. A search
that starts with `/` is a [query](#queries) instead: the tree and graph show
what it selects, in place, and the footer shows a query that does not parse.

| Key | Action |
|---|---|
| `:` | With an empty search, edit the [program of the pane](#pane-programs). |
| any other character | Insert into the search at the cursor. |
| Backspace | Delete the character before the cursor. |
| Esc | Clear the search. |
| Tab | Switch between searching traces and searching log bodies. |
| Ctrl-G | Show the next pane: with `--tui`, switch between the tree view and the call graph view. |
| Ctrl-W, then `n` | Open a new pane after this one, with a copy of its program, and edit it. |
| Ctrl-W, then `c` | Close this pane. If its program changed and is not in a file, choose to write it, lose it or keep the pane. The last pane cannot be closed. |
| Ctrl-W, then `w` / `p` | Go to the next / previous pane. |
| Ctrl-S | [Write the program](#writing-a-pane-to-a-file) of this pane to a file. |
| ↑ / ↓ (or Ctrl-K / Ctrl-J) | Scroll one line. |
| PgUp / PgDn | Scroll one page. |
| ← / → (or Ctrl-B / Ctrl-F) | Move the cursor in the search; with no search, scroll horizontally. |
| Shift-← / Shift-→ | Scroll horizontally, even during a search. |
| Home | Return to the left edge. |
| Ctrl-C, Ctrl-Q | Quit. |

The TUI stays open after the child exits, until you quit.

### Pane programs

Each pane shows the result of a Starlark program: stages and a view, or
checks. `:` opens that program. When it runs, the pane shows its result over
everything the run has sent so far, and goes on from there.

```python
bad = span(status = "error")
where(path(bad)) | tree()
```

The value of the last line is what the pane shows. The builtins are those of
[plans](#plans), with these differences:

- The pane gives the trigger and the sink, so leave out `output(...)`, `tick`
  and `pane(...)`.
- A program makes one view (`tree()`, `graph()`, `stream()`, `snapshot(...)`
  or `table(...)`) or one or more checks, not both.
- Each pane has its own names. A search with `/` can use the names of the pane
  on show.

A pane of checks judges a trace when it settles (see `--settle-after`) and
again if the trace changes. Until the run ends a check can fail, but it cannot
pass: it is `INCOMPLETE`. A search does not filter a pane of checks or a
stream.

| Key in the editor | Action |
|---|---|
| Enter | Run the program. If a bracket is open or a block starts, add a line. |
| Alt-Enter, Ctrl-J | Add a line. |
| Tab | Complete the word: a builtin, a name of the program or, in a string, an attribute key that the run sent. |
| Ctrl-S | Write the program to a file; it runs first. |
| Esc | Close the editor. The pane keeps the last program that ran. |

An error shows in the footer with its line and column, and the pane keeps the
last program that ran.

### Writing a pane to a file

Ctrl-S asks for a name: `w calls.star`. The file does what the pane does:

| Pane | The file | Run it with |
|---|---|---|
| A view | The program, with its last expression in `output(... \| tick \| pane("NAME"))` | `praytel --tui -e calls.star -- COMMAND` |
| Checks | The program as it is | `praytel -e checks.star -- COMMAND` |

`w` leaves a file alone that this pane did not write; `w!` replaces it. The
name must end in `.star`.

A program with a value that the next run does not have is not written, and the
message names the value: a trace ID, a span ID or another UUID, a timestamp
(also as a Unix time from 2020 to 2035), or any value of `trace_id` or of an
attribute such as `process.pid`, `thread.id`, `service.instance.id`,
`container.id`, `k8s.pod.name` or `network.peer.port`. `exists()` and `var()`
work on those attributes.

## Snapshots

`--snapshot` runs the child to completion, waits for the drain and prints a
golden-file rendering of the run to stdout, ordered by content rather than
arrival, so the same run produces the same bytes:

```
# praytel-snapshot v1
## tree
...
## graph
...
```

The tree is the TUI's, without durations, colour or synthetic spans; rules are
80 columns wide and long content is never wrapped. Attributes are sorted by
key. Update a golden with a redirect and check one with a diff:

```sh
praytel --snapshot=tree -- go test -count=1 . > testdata/trace.golden
praytel --snapshot=tree -- go test -count=1 . | diff -u testdata/trace.golden -
```

Praytel prints a snapshot only when the run is provably complete: the drain
finished, no data was evicted or shed, no span is unclosed, declared but unseen,
missing its parent or in a parent cycle, and at least one span arrived. Otherwise stdout stays
empty (see the exit status below).

Attribute values that change between runs (ports, temp paths, ids) make a
snapshot unstable; hide them with `--snapshot-attrs="-key"`.

For a test suite, praytel cannot do these for you:

- Run with `-count=1`; a cached `go test` emits no spans.
- Flush the tracer in `TestMain`; a binary that exits without flushing loses
  its last spans.
- Wrap each test in a root span carrying `test.name`, or tests cannot be told
  apart in one golden.
- Produce one golden per package, from the package directory.

## Plans

Every run follows a plan: a list of outputs, each made of stages, one view,
one trigger and one sink. The mode flags are shorthand for plans;
`--print-plan` shows the plan as JSON. `-e` declares outputs in
[Starlark](https://github.com/google/starlark-go/blob/master/doc/spec.md),
joining the parts of an output with `|`:

```sh
praytel -e '[ snapshot("tree") | final | file("tree.txt") | exit,
              stream() | each | stdout ]' -- go test -count=1 .
```

`-e` is given once, but a plan can hold more than one output: give a **list** of
outputs (above), or a script that calls `output(...)` several times. praytel
runs the command once and feeds that one run's spans and logs to all of the
outputs together; they are not separate runs. The example above runs `go test`
once and produces both the file snapshot and the stdout stream from it.

A snippet is an expression (an output, or a list of outputs) or statements
that call `output(...)`. A `.star` file is statements, and may `load()` other
`.star` files below the current directory. Scripts run once, before the child
starts; they cannot read files, the time or random values.

A global name is assigned once: `x = 1` and later `x = 2` (or `x += 1`) at the
top level is an error. The variable of a top-level loop is a global name too, so
two top-level loops need two names. In a function, names can be assigned again.

| Part | Builtins |
|---|---|
| Views | `stream()`, `snapshot("tree", "graph", logs=False)`, `tree()`, `graph()`, `table(SELECTION, columns=[...])` (see [Checks](#checks)) |
| Stages | `attrs("GLOBS")` (as `--snapshot-attrs`), `no_attrs()`, `where(SELECTION)` (see [Queries](#queries)) |
| Triggers | `each` (per event: the stream), `tick` (TUI panes), `settled` (per trace, when it settles), `final` (once the run drains) |
| Sinks | `stdout`, `stderr`, `file("PATH")`, `pane("NAME")`; add `exit` to let the output decide the exit code as `--snapshot` does |

Away from the TUI, `tree()` and `graph()` print as a snapshot prints them.

A trace is **settled** when every span it has ended and nothing new arrived
for `--settle-after` (default 500ms). OTLP never says a trace is complete,
so a late span makes it live again; a `settled` output then sends it again,
with a higher revision. Each trace a `settled` output sends starts with
`# trace ID revision N STATE`, where STATE is `settled`, or `final` for a
trace still open when the run drained:

```sh
praytel -e 'tree() | settled | stderr' -- ./server
```

A file path may name the trace: `{trace_id}`, `{name}` (the root span's
name) or `{KEY}` (an attribute of the root span). The output then writes one
file per trace, with `final` or `settled`. Characters that would leave the
directory are replaced:

```sh
praytel -e 'attrs("test.name") | snapshot("tree") | final | file("testdata/{test.name}.golden")' \
  -- go test -count=1 .
```

A plan may have more than one `exit` sink. If the child succeeded, praytel
exits with the highest code from its sinks and checks: `4` if a check fails,
`3` if an output is incomplete, and `0` if not. A failed child's code still
wins.

More than one output may sink to the same stream. If two outputs both write to
`stdout` (or both to `stderr`), their lines interleave in arrival order; this is
allowed, not an error. The per-trace `# trace …` header tells traces apart, not
which output wrote a line, so send outputs to separate files or panes — or one
to `stdout` and the other to `stderr` — when you need them kept apart.

The mode flags as `-e`:

| Flags | `-e` |
|---|---|
| (none) | `stream() \| each \| stdout` |
| `--tui` | `[tree() \| tick \| pane("tree"), graph() \| tick \| pane("graph")]` |
| `--snapshot=tree` | `no_attrs() \| snapshot("tree") \| final \| stdout \| exit` |
| `--snapshot="tree graph" --snapshot-attrs="G" --snapshot-logs` | `attrs("G") \| snapshot("tree", "graph", logs=True) \| final \| stdout \| exit` |

Outputs with `pane("NAME")` are the TUI's panes, in order: `tree()`,
`graph()`, `stream()`, `snapshot()` or `table()` with `tick`, and any stages. Ctrl-G moves to the next
pane. Other outputs can run beside the TUI, but only to files, since the TUI
owns the terminal:

```sh
praytel -e '[ tree()   | tick  | pane("calls"),
              stream() | tick  | pane("logs"),
              snapshot("tree") | final | file("trace.txt") ]' -- ./server
```

## Queries

A query selects spans and logs within one trace at a time. It is Starlark,
made with two builders and joined with operators:

```python
span(service = "checkout", status = "error")
log(body = contains("connection refused"), severity = ge(17))
span(component = "frontend") >> span(status = "error")
```

Every condition of one builder holds on the same record:

| Builder | Keywords |
|---|---|
| `span(...)` | `name`, `service`, `component`, `kind`, `status`, `duration`, `trace_id`, `attrs = {...}`, `resource = {...}` |
| `log(...)` | `body`, `source`, `severity`, `severity_text`, `trace_id`, `attrs = {...}` |

`status` is `unset`, `ok` or `error`; `kind` is `unspecified`, `internal`,
`server`, `client`, `producer` or `consumer`; `source` is `stdout`, `stderr`
or `otlp`. `service` is the resource attribute `service.name`, and `attrs` and
`resource` take any key. Types do not convert: `500` is not `"500"`. A
duration is text such as `"200ms"`, `"1.5s"` or `"1h30m"`. A condition is a string or
a number, which the field equals, a variable `var("x")`, or a matcher:

| Matcher | Holds when the field |
|---|---|
| `eq(V)` | equals `V`; the form for a bool, `eq(True)` |
| `gt(V)`, `ge(V)`, `lt(V)`, `le(V)` | is above, at least, below or at most `V` |
| `match("RE")` | matches the anchored regular expression |
| `glob("GLOB")` | matches the glob |
| `contains("TEXT")` | contains the text |
| `longer_than("200ms")`, `shorter_than("1s")` | is a longer or shorter duration |
| `exists()` | is there |
| `~M` | does not match `M`, or is not there |
| `M & N`, `M \| N` | matches both, or either |

`and`, `or`, `not` and `if` work on booleans only: Starlark would take
`a and b` as `b`, so using them on a selection, a matcher, a check or an output
is an error that names `&`, `|` and `~`. These make a new selection from
others:

| Selection | Selects |
|---|---|
| `A & B`, `A \| B` | the items in both, or in either |
| `~A` | the spans not in `A` |
| `A >> B` | the items of `B` below one of `A` |
| `B.child_of(A)` | the items of `B` whose parent is in `A` |
| `B.after(A)` | the items of `B` with an earlier sibling in `A` |
| `A << B` | the items of `A` with an item of `B` below them |
| `A.before(B)` | the items of `A` with a later sibling in `B` |
| `within(A)` | the items of `A` and the spans below them |
| `path(A)` | the items of `A` and the spans below and above them |
| `between(A, B)` | the spans from an item of `A` down to an item of `B`, both ends included |
| `both(A, B)` | the items of both, if the trace has items of each |
| `count(A, at_least = N)` | the items of `A`, if the trace has that many; also `at_most` and `exactly` |

A variable binds to the value it first meets on the upper or earlier side of a
relation (`A` in `A >> B`, `A << B`, `B.child_of(A)`, `B.after(A)` and
`A.before(B)`), once per span there, and the other side can use it in
arithmetic (`+ - * /`). Only a field equal to it in a single `span(...)` binds
it, and the other side must use what is bound; any other variable is an error
(`nothing binds var("x")`), since it would match every value:

```python
x = var("x")
span(attrs = {"test.name": "TestDouble", "input": x}) >> span(attrs = {"output": x * 2})
```

`--print-plan` writes a selection as the calls that make it, so it can be
copied from a plan into `-e`:

```sh
praytel -e 'where(path(span(service = "checkout") >> span(status = "error"))) | tree() | settled | stderr' -- ./server
```

`where` shows the selected spans and no others, each with its logs (a query
that single logs answer keeps only the logs it selects). A span whose parent
is not selected shows below its nearest selected ancestor, with `…` before
its name. To see more of the tree, select more of it: `where(path(A))` shows
each match in its place, and `where(between(A, B))` one part of a run, which
makes a golden that a new span elsewhere does not change
([an example](../../demo/checks/charge.star)). A function from a selection to
a larger one is a lens of your own, and a script can `load()` it:

```python
def with_callers(m):
    return m | span() << m

output(where(with_callers(span(status = "error"))) | tree() | final | stdout)
```

On the stream, which prints each line as it comes, `where` takes only a query
that one log decides, such as `log(source = "stderr")`.

## Checks

A check is a statement about selections, declared in `-e` with a call:

| Statement | Holds when |
|---|---|
| `never(S)` | nothing matches `S` |
| `some(S)` | something in the run matches `S` |
| `every(A, has = S)` | each span of `A` has an item of `S` below it |
| `every(A, has = at_most(N, S))` | … at most `N` of them (also `at_least`, `exactly`) |
| `always(A, S)` | each item of `A` is also in `S` |
| `at_least(N, S)`, `at_most(N, S)`, `exactly(N, S)` | the run has that many items of `S` |

Each check judges a trace when it settles, again if a late span gives it a
new revision, and the whole run when it drains; it reports to stderr at the
end, and gives `name = "..."` or its own text as its name:

```sh
praytel -e demo/checks/shop.star -- sh -c 'cd demo/workloads/shop && go run .'
```

The **anchor rule**: the left side of each `>>` and `<<`, the argument of `child_of`,
`within` and `path`, both ends of `between`, and the first
argument of `every` and `always`, must match at least once in the run, or the check fails
with `check never exercised`. A span renamed in the code then fails the
check instead of passing it with nothing to judge. To say something never
happens, write `never(S)`.

A trace with something missing (a span that named a parent that never
arrived, a span that logs named but that never arrived, a span that never
ended, telemetry dropped under memory pressure, a trace evicted before it
was judged) never passes: its result is `incomplete`. Nor does a check pass
a run it did not see whole: one cut short by a signal, or whose telemetry
was not all read. `--format=ndjson` reports one JSON object per judged trace
(`check`, `trace_id`, `revision`, `outcome`, `evidence`,
`incomplete_reasons`) and one for the run.

A check that found too few spans says which spans came close. A near miss has
the name, service and component that the check asks for, and differs in
another field:

```
praytel: check exactly(1, span(name = "Gateway.Charge", status = "error")): FAIL
  0 matched, want exactly 1
  near miss payments/Gateway.Charge in trace web/Orders.Create{order.id="A-1001"}
    status: want "error", got "ok"
```

At most three are shown, the closest first; `no candidate` means that no span
has that name, or that the selection gives none. NDJSON has them as
`near_misses` on the record of the run. Traces that were evicted are not
searched.

Loops and functions make table tests:

```python
for x in [0, 1, 2]:
    every(span(attrs = {"test.name": "TestDouble", "input": x}),
          has = span(attrs = {"output": x * 2}))
```

A variable makes the same check for inputs not known before the run, each
test with its own:

```python
x = var("x")
every(span(attrs = {"test.name": "TestDouble", "input": x}),
      has = span(attrs = {"output": x * 2}))
```

And a count bounds each anchor, such as an N+1 query:

```python
every(span(kind = "server"), has = at_most(10, span(attrs = {"db.system": "postgresql"})))
```

`table(SELECTION, columns = [...])` writes one row per selected span, with
the fields of its columns: tab-separated under a header, or JSON objects
with `--format=ndjson`. A column is a keyword of `span(...)` (`name`,
`service`, `component`, `kind`, `status`, `duration`, `trace_id`), `id`,
`parent_id`, `trace_duration`, or a key as `attrs.KEY` or `resource.KEY`. Rows
are sorted, so a table can be a golden:

```sh
praytel -e 'table(span(name = "test.TestDouble"), columns = ["attrs.input", "attrs.output"]) | final | file("testdata/double.tsv")' -- go test -count=1 .
```

## Exit status

If the child started, praytel exits with the child's exit code. If the child
never started (it could not be executed, a port could not be bound, or the TUI
could not start) or the invocation is malformed, praytel exits with `1`.
Warnings and praytel's own logs go to stderr.

With `--snapshot`:

| Case | Stdout | Stderr | Exit |
|---|---|---|---|
| Child exits 0, snapshot complete | the snapshot | | `0` |
| Child exits non-zero | nothing | the child's captured output, then any problems | the child's code |
| Child exits 0, snapshot incomplete | nothing | the problems | `3` |

With [checks](#checks), the report always goes to stderr. If the child
exits non-zero its code wins; otherwise praytel exits `4` if a check fails,
`3` if one is incomplete, and `0` if all pass.

## Examples

```sh
praytel -- go test ./...
praytel --tui -- ./server
praytel --snapshot="tree graph" --snapshot-attrs="http.* -http.url" -- go test -count=1 .
praytel --grpc-port 14317 --http-port 14318 -- ./server
```
