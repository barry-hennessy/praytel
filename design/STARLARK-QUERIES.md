---
title: Starlark queries
summary: The decided alternative to the query text of Phases 7 to 9. Starlark builders are the only query language. Go keeps the query tree and evaluates it. A golden file and the TUI prompt use the same language. The TUI prompt edits the program of the current pane.
weight: 83
---

# Starlark queries

Status: Decided and built. The [pipeline log](PIPELINE-LOG.md) has an entry for
each ticket, with its departures from this document. This design replaced the
query text of [Pipeline](PIPELINE.md) Phases 7, 8 and 9. It did not change the
pipeline itself: the projection, the driver, stages, views, triggers and sinks
stay.

This document is in ASD-STE100 Simplified Technical English. Technical names
and code identifiers are in `code` format.

## Summary

Before this design, praytel had two front-ends for one query tree (`query.Expr`):

- The Starlark builders, for example `span(service = "checkout") >> span(status = "error")`.
- The query text, for example `span{ resource.service.name = "checkout" } >> span{ span:status = error }`.

This design removed the query text. The Starlark builders are the only
language. Go keeps the query tree and the evaluator. Starlark still does not
see events, spans or logs.

The same language then does these jobs:

1. A golden file of a full run.
2. A golden file of part of a run, between two spans.
3. A prompt in the TUI, which edits the program of the current pane.

## Terms

The terms in [Pipeline](PIPELINE.md#terms) keep their meanings. This document
adds these terms.

| Term | Meaning |
|---|---|
| Builder | A Starlark builtin that makes a selection, for example `span(...)` or `log(...)`. |
| Matcher | A Starlark value that compares one field, for example `match(".*DROP.*")` or `gt(499)`. |
| Canonical text | The Starlark source text that praytel writes for a selection or a check. |
| Near miss | A record that matches the identity fields of a selection, but not all of its other fields. |
| Lens | A Starlark function that gets a selection and gives a larger selection, for example `path(m)`. It tells which spans around a match `where` shows. |
| Pane program | The Starlark text that makes the output of one TUI pane. The value of its last expression is the output. |

## Rules

1. Starlark is the only language for selections. Praytel must not parse a
   second query syntax.
2. Starlark must not see events, spans or logs. A script makes plan values
   only.
3. Praytel stores each selection in a plan as canonical text. Evaluation of
   the canonical text must give the same query tree.
4. The current flags must continue to operate. This is Rule 3 of
   [Pipeline](PIPELINE.md#rules).

## Purpose

The query text and the builders do the same work. Two languages cost:

- About 800 lines of lexer, parser and formatter (`internal/query/lex.go`,
  `parse.go`, `format.go`) and their tests.
- Two syntaxes in the documentation, in the plan JSON and in the TUI.
- A check name that is in one syntax, and a script that is in the other.

The builders are already the recommended form on the command line, because
they need fewer quotes. One language also gives these results:

- A plan is Starlark text. You can copy a check from `--print-plan` into a
  script.
- The TUI prompt, a check file and `-e` accept the same text.

## What changes

| Part | Now (Phase 9) | This design |
|---|---|---|
| `internal/query/ast.go`, `eval.go`, `check.go`, `glob.go`, `path.go` | Query tree and evaluator | No change, with the additions in "Selection language" |
| `internal/query/lex.go`, `parse.go`, `format.go` | Query text | Removed |
| `internal/plan` | Stores query text | Stores canonical text |
| `internal/plan/starlark` | Builders, and strings as queries | Builders only. Adds `Format` and `ParseSelection` |
| `internal/filter` | Compiles globs to query trees | No change. It makes the trees directly |
| `internal/stage/where.go` | Path view only | Shows the selected spans only. A lens is a Starlark function that makes a selection |
| TUI `/` search | Query text | Starlark selection. The `:` prompt is added: it edits the pane program |
| TUI panes | Made from the plan one time | Each pane has a pane program. Adds `FormatOutput` in `internal/plan/starlark` |
| `internal/check` | Pass, fail, incomplete | Adds near misses |

The query text is on unmerged branches only. Thus no user has scripts in the
old syntax, and praytel needs no migration path.

## Canonical text

The plan stores canonical text. Example, from `testdata/checks.json`:

```json
{
  "kind": "never",
  "select": "span(service = \"checkout\") >> span(attrs = {\"db.statement\": match(\".*DROP.*\")})",
  "name": "never(span(service = \"checkout\") >> span(attrs = {\"db.statement\": match(\".*DROP.*\")}))"
}
```

Two functions in `internal/plan/starlark` change between text and tree:

- `Format(query.Expr) string` writes canonical text. It writes keyword
  arguments in a fixed order, and dictionary keys in sorted order.
- `ParseSelection(text string) (query.Expr, error)` evaluates one Starlark
  expression. The environment has the builders and matchers only. It has
  no `load`, no outputs and no checks. The step cap is 100 000.

All callers of `query.Parse` use `ParseSelection`: plan validation, the
`where` stage, the table view, `internal/check` and the TUI.

The fuzz test changes. It makes random query trees, formats them, parses the
text and compares the trees. `FuzzParse` is removed.

## Selection language

### Fields and matchers

The builders do not give all functions of the query text now. These
additions close the gap.

| Addition | Example | Query tree |
|---|---|---|
| `exists()` | `span(attrs = {"http.route": exists()})` | `Exists` |
| `gt(v)`, `ge(v)`, `lt(v)`, `le(v)` | `span(attrs = {"http.status_code": ge(500)})` | `Cmp` with `Gt`, `Ge`, `Lt`, `Le` |
| `eq(v)` | `span(attrs = {"cache.hit": eq(True)})` | `Cmp` with `Eq` |
| `~m`, for each matcher `m` | `log(body = ~match("^DEBUG"))`, `span(status = ~eq("ok"))` | `PNot` of the tree of `m` |
| `resource = {...}` | `span(resource = {"host.name": "web-1"})` | `Cmp` with scope `resource` |
| `count(s, at_least =, at_most =, exactly =)` | `count(span(name = "retry"), at_least = 4)` | `Count` |

Starlark does not let a type change the meaning of `==`, `<` or `>=`. A
comparison in Starlark must give a boolean. Thus a count is a function with
keyword arguments, not `count(s) >= 4`.

`~` is the only negation of a matcher. There is no `ne` and no `not_match`.
`~m` matches each record that `m` does not match. Thus `~m` also matches a
record that does not have the field. To get "the field is there and is not
`v`", add `exists()`:
`span(attrs = {"k": ~eq("v")}) & span(attrs = {"k": exists()})`.

`span(...)` and `log(...)` refuse a boolean as a value. `not match("x")` is
a boolean in Starlark, so a bare boolean is almost always this error. The
message names `~`. To compare a boolean attribute, use `eq(True)` or
`eq(False)`.

### Structure

| Operator | Result | Status |
|---|---|---|
| `a >> b` | The items in `b` below an item in `a` | Exists |
| `b.child_of(a)` | The items in `b` whose parent is in `a` | Exists |
| `b.after(a)` | The items in `b` with an earlier sibling in `a` | Exists |
| `a << b` | The items in `a` with an item of `b` below them | New |
| `a.before(b)` | The items in `a` with a later sibling in `b` | New |
| `within(a)` | `a \| a >> span()` | New, shorthand |
| `between(a, b)` | `(a \| a >> span()) & (b \| span() << b)`: the chain from `a` down to `b` | New, shorthand |
| `path(a)` | `a \| a >> span() \| span() << a`: each item, its ancestors and its descendants | New, shorthand |

### Checks

The checks of Phase 8 stay: `never`, `some`, `every`, `at_least`, `at_most`
and `exactly`. This design adds one shorthand:

| Check | Meaning |
|---|---|
| `always(a, s)` | Each item in `a` is also in `s`. It is `never(a & ~s)`, with `a` as the anchor. |

### `and`, `or` and `not`

Starlark does not let a type change `and`, `or` or `not`. A selection is
always true. Thus `a and b` gives `b`, and Starlark shows no error. Use `&`,
`|` and `~`.

Praytel does not refuse the words `and`, `or` and `not`. They are correct on
booleans, for example `if verbose and not quiet:`. Praytel refuses a
selection, a matcher, a check or an output that Starlark uses as a boolean.
`if s:` is such a use too. The value records the use, and praytel stops with
an error. The message names the value and `&`, `|` and `~`.

There is one check. It is the same in a file, in an `-e` snippet, in a pane
program and in the `/` search. `:w` writes a program only if the program
runs with no error. Thus `:w` needs no check of its own.

## Near misses

A declarative check does not have a "want X, got Y" message. Example:
`exactly(1, span(name = "Gateway.Charge", status = "error"))` fails with
"0 items matched". The cause can be a missing span, or a span with the
status `ok`.

Praytel finds near misses in the query tree:

1. Find the `Select` nodes of the failed selection.
2. Divide the comparisons of each node into identity fields and other
   fields. The identity fields are `name`, `service` and `component`.
3. A near miss is a record that matches all identity fields and fails one or
   more other fields.
4. For each near miss, show each failed field, the value in the check and
   the value in the record.

Example output:

```
FAIL exactly(1, span(name = "Gateway.Charge", status = "error")): 0 matched
  near miss payments/Gateway.Charge in trace web/Orders.Create{order.id="A-1001"}
    status: want "error", got "ok"
```

Praytel shows a maximum of three near misses for each check.

## Scenario 1: a golden file of a full run

The `--snapshot` flag already compiles to a plan
(`cmd/praytel/internal/args/testdata/plans/snapshot-tree.json`). The
Starlark form is the same plan:

```sh
praytel -e 'snapshot("tree", logs = True) | final | file("testdata/run.golden")' -- go test ./...
```

As a file:

```python
# golden.star
output(snapshot("tree", logs = True) | final | file("testdata/run.golden"))
```

This design changes only the text of a `where` stage in the plan. The plan
goldens change one time.

## Scenario 2: a golden file between two spans

`where(s)` now shows the path view: each match, its ancestors and its
descendants (`internal/query/path.go`). The ancestors are not "between" two
spans. Thus a golden of part of a run needs a `where` that adds no spans.

This design changes `where`. `where(s)` shows the spans in `s` only. A lens
is not a setting of `where`. A lens is a Starlark function that gets a
selection and gives a larger selection. Starlark calls it one time, when it
makes the plan. The plan stores the result as canonical text. Go evaluates
it. Starlark still does not see spans.

```python
decode = span(name = "Handler.Decode")
encode = span(name = "Handler.Encode")

output(
    where(between(decode, encode))
    | snapshot("tree")
    | final
    | file("testdata/handler.golden"),
)
```

"Between" has three meanings. Use the selection for the meaning that you
need:

| Meaning | Selection |
|---|---|
| All work below the input span | `within(decode)` |
| The call chain from the input span down to the output span | `between(decode, encode)` |
| The siblings after the input span and before the output span | `within(span().after(decode) & span().before(encode))` |

Praytel gives these lenses. Each is a shorthand for structure operators:

| Lens | The selection | Shows |
|---|---|---|
| `path(m)` | `m \| m >> span() \| span() << m` | Each match, its ancestors and its descendants. `where(path(m))` is the `where(m)` of Phase 7. |
| `within(m)` | `m \| m >> span()` | Each match and its descendants. |
| none | `m` | Each match only. |

You can write a lens in a script, and `load()` it from a file:

```python
def with_parents(m):
    return m | span().parent_of(m)

output(where(with_parents(span(status = "error"))) | tree() | final | stdout)
```

A lens can use the structure operators only. If a lens needs a relation
that no operator gives, praytel gets a new operator. `parent_of` in the
example is such an operator: it does not exist now. Selections and checks
can then use it too.

A kept span can have a parent that is not in the selection. `where` then
connects the span to its nearest kept ancestor. The tree view writes `…` on
that line. Thus a new span between two kept spans adds no line to the
golden.

`where(path(m))` must not be slower than the path view of Phase 7. A
benchmark compares them. Praytel can evaluate `path(m)` with the code of
`internal/query/path.go`.

If the input span occurs two times in a run, the golden shows two parts. The
order of the parts is the sibling order. Current goldens use the same rule.

## Scenario 3: the TUI prompt edits the pane

Each pane of the TUI has a pane program. The pane program is the Starlark
text that makes the output of that pane. The default panes have the
programs `tree()` and `graph()`.

The key `:` opens the program of the current pane in an editor. When you
run the program, praytel evaluates it against the projection of the run and
the pane shows the new result. The prompt changes the current pane only.

```python
slow = span(duration = longer_than("200ms"))
charge = span(name = "Gateway.Charge")

table(charge & slow, columns = ["service", "attrs.card.type", "duration"])
```

Praytel puts the value of the last expression in `output(...)`. The pane
gives the trigger and the sink. A file does not change: a file calls
`output(...)`, and praytel compiles it as before.

The value of a pane program tells praytel what the pane shows.

| Pane program | Value | The pane shows |
|---|---|---|
| `where(path(span(status = "error"))) \| tree()` | Stages and a view | The view. |
| `table(span(name = "Gateway.Charge"), columns = ["service", "duration"])` | A view | The view. |
| `never(span(service = "payments") >> span(service = "inventory"))` | One or more checks | Each check: pass, fail or incomplete, and the items that failed. |
| `span(service = "payments")` | A selection | An error. The message names `/` and `where(...) \| tree()`. |
| `output(tree() \| final \| stdout)` | A call of `output` | An error. A pane shows one output. |
| `42` | Other values | An error. The message tells which values a pane can show. |

The rules of a pane program:

- A pane program makes one view, or one or more checks. It cannot make
  both.
- A second assignment to a name is an error, as in a file. In a function,
  a second assignment is permitted.
- Each pane has its own names. A name from one pane is not available in a
  different pane. To use the same names in two panes, `load()` them from a
  file.
- Starlark does not see spans in a pane program (rule 2). The step cap
  applies.
- A pane of checks evaluates a check again only when a trace settles or
  gets a new revision. It does not evaluate on each tick (refer to the
  Phase 8 log).

The editor:

- The editor starts as one line. With one line, Enter runs the program.
- Enter runs the program when the text is a complete program. If a bracket
  is open, Enter adds a line. `alt+enter` and `ctrl+j` always add a line.
- When the program has more than one line, the editor shows all the lines.
- Esc closes the editor and the pane keeps its program.
- An error shows in the footer, with its line and column. The pane keeps
  the last program that had no error.
- The editor completes builder names, matcher names, the names in the
  program and the attribute keys in the projection.

Because a pane is the result of its program, these questions have simple
answers:

| Question | Answer |
|---|---|
| How do I undo a line? | Change the program back. Lines do not add up. |
| What occurs if I run a program two times? | The pane shows the same result. There is no second pane. |
| How do I see the names that I made? | They are in the program of the pane. |
| How do I get a new pane? | `ctrl+w n` opens a new pane with a copy of the current program. `ctrl+w c` closes the current pane. |

A pane from a plan also has a program. Praytel writes the stages and the
view of the output as Starlark text, in the same manner as canonical text.
Thus a pane from `-e FILE.star` shows the text of its selections, not the
names in the file.

Other functions:

- The `/` search is the filter. It accepts a Starlark selection and puts it
  in `path(...)`, so that a match shows with its ancestors and its
  descendants. The filter applies on top of the pane program and does not
  change it. The names of the pane program are available in `/`. Fuzzy
  search does not change.
- `ctrl+s` opens the command `w FILE.star`, which writes the program of the
  current pane as a file. This document calls it `:w`. It
  writes a view in `output(...)` with a trigger and a `pane(...)` sink. It
  writes checks as they are. It writes a program only if the program runs
  with no error. The writer refuses IDs, timestamps and values on the
  volatile list.

The volatile list has the fields `trace_id`, `span_id` and `parent_id`, and
attributes that identify a process, a host, a container, a message, a session
or the port of a client. The list is `volatileKeys` in
`internal/plan/starlark/write.go`.

## Limitations

- **The prompt is not a data REPL.** Starlark does not see spans. Thus
  `for s in spans: print(s.duration)` is not possible. Use `table(...)` and
  counts to see values.
- **No arbitrary predicates.** A comparison of two fields of two spans
  needs `var`. An aggregate, for example "the sum of the child durations",
  is not possible. The section "Items that we do not do now" of
  [Pipeline](PIPELINE.md) still applies. There is no check that is a
  Starlark function now. We add one only when a real check cannot use the
  builders.
- **`and`, `or` and `not`.** Starlark gives no error for a selection.
  Praytel finds the error when the program runs, not when it parses the
  text.
- **The TUI search is longer.** `span(status = "error")` has more characters
  than `{ span:status = error }`. Completion decreases this cost.
- **No TraceQL text.** A user cannot paste a Tempo query. There is no
  converter now. We can add some TraceQL compatibility later.
- **Large integers.** An integer attribute and a number compare as
  `float64`. Values above 2^53 can compare equal. This does not change.

## Plan

Each phase keeps the golden files and the benchmarks, as in
[Pipeline](PIPELINE.md). Each phase records its checks, departures and notes
in a log, as in [Pipeline log](PIPELINE-LOG.md).

| Phase | Work | Checks |
|---|---|---|
| S1 | Canonical text: `Format`, `ParseSelection`, plan stores Starlark text, callers use `ParseSelection` | Fuzz: random trees round-trip. Plan goldens regenerated one time. `--print-plan` output evaluates in `-e`. |
| S2 | Builder parity: the matchers, `resource`, `count`. Strings are no longer queries. Remove `lex.go`, `parse.go`, `format.go` | Each query of the Phase 7 and Phase 9 tests has a builder form with the same result. Filter benchmarks do not change. |
| S3 | Structure and lens: `<<`, `before`, `within`, `between`, `path`, `where` shows the selection only, connection to the nearest kept ancestor | A golden of part of a `shop` run. A new span between two kept spans does not change it. `where(path(m))` equals the Phase 7 path view, and a benchmark shows no slowdown. |
| S4 | Near misses | Golden tests of failure output. Each failure about a span has a near miss or "no candidate". |
| S5 | Pane programs: `FormatOutput`, the `:` editor, pane values, new and closed panes, `:w`, completion | Random outputs round-trip through `FormatOutput`. TUI tests for each pane value. A program that runs two times gives the same pane. |

S5 needs S1 only.

## Decisions

- **D1. No TraceQL converter now.** There is no converter from TraceQL text
  to Starlark, for example `praytel query convert`. We can add some TraceQL
  compatibility later.
- **D2. No check that is a Starlark function now.** We add one only when a
  real check cannot use the builders. This agrees with "Items that we do not
  do now" of [Pipeline](PIPELINE.md).

- **D3. `~` is the only negation of a matcher.** `~m` operates on each
  matcher. There is no `ne` and no `not_match`. `!` is not Starlark, and
  `not` cannot give a matcher.
- **D4. A selector refuses a bare boolean.** `span(...)` and `log(...)`
  give an error for a boolean value. Use `eq(True)` or `eq(False)` for a
  boolean attribute.

- **D5. A lens is code.** `where(s)` shows the spans in `s` only. A lens is
  a Starlark function from a selection to a selection. `where` has no
  `context` setting. The Phase 7 behaviour is `where(path(s))`.

- **D6. The prompt edits a pane program.** The `:` prompt is not a REPL
  with a session. Each pane has a Starlark program, and `:` edits the
  program of the current pane. Praytel puts the value of the last
  expression in `output(...)`. Files do not change. A REPL with a session
  cannot undo a line, makes a second pane when a line runs two times, and
  hides its names.
- **D7. `/` is the filter and `:` makes the pane.** A pane program whose
  value is a selection is an error. An `output(...)` call in a pane program
  is an error. Other values that a pane cannot show are errors.
- **D8. Scripts use the Starlark rule for assignment.** A second assignment
  to a global name is an error. A second assignment to a local name, in a
  function, is permitted. This is the same in a file, in an `-e` snippet
  and in a pane program. A loop variable at the top level is a global name.
  Thus two loops at the top level cannot use the same variable name.
- **D9. `:w` writes the current pane only.** A file of all panes is not in
  the first version.
- **D10. The editor uses `bubbles` v1.** The v1 line of `bubbles` and
  Bubble Tea had releases on 2026-11-30. If v1 gets no more corrections,
  praytel moves to v2.

- **D14. The pane keys are as in Vim.** `ctrl+w` starts a pane command:
  `ctrl+w n` opens a pane, `ctrl+w c` closes it, `ctrl+w w` goes to the
  next pane and `ctrl+w p` goes to the pane before. A plain letter cannot
  be a key, because the TUI puts each typed letter in the search.
  The new pane goes after the current pane, has its own name and opens
  with the editor. A close loses the program. Later, when `:w` exists, a
  close of a changed program asks: write it or lose it.

- **D11. No refusal of the words `and`, `or` and `not`.** Praytel refuses a
  selection, a matcher, a check or an output that Starlark uses as a
  boolean. There is one check for files, `-e`, pane programs, `/` and `:w`.

- **D12. Documents and code change together.** [Pipeline](PIPELINE.md)
  describes the query text as a front-end. It changes when phase S2
  removes the query text, not before.

- **D13. This design is decided.** Cases, property tests of a command,
  table tests and shrinking are not in this design. They get a decision of
  their own.

Two decisions about the pipeline came from the review of this design. They
are in [Pipeline](PIPELINE.md) and in the
[Pipeline log](PIPELINE-LOG.md#review-decisions):

- A plan can have more than one `exit` sink. The highest code is the exit
  code.
- `-e` is given one time. A second `-e` is a usage error.
