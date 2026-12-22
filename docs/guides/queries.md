---
title: Filter with queries
summary: One Starlark query language selects spans and logs within a trace. Narrow the live TUI to what you are chasing, keep only the spans that matter in a snapshot, and reuse the same selection in checks, tables and goldens.
weight: 36
---

# Filter with queries

Search finds a trace. A query says exactly which spans and logs you mean:
every erroring span, the ones in one service, the slow calls, the logs under
a failing component. The same query narrows the live TUI, prunes a snapshot,
and drives a [check](../reference/praytel.1.md#checks) or a
[table](../reference/praytel.1.md#checks).

A query works one trace at a time. It never joins two traces together.

Praytel has one query language: Starlark builders such as `span(...)` and
`log(...)`. There is no second query syntax to learn, and the same text works
on the command line, in a `.star` file and in the TUI prompt.

> **Status.** This guide describes the Starlark-only query language of
> [design/STARLARK-QUERIES.md](../../design/STARLARK-QUERIES.md). The design
> replaces the earlier `span{ ... }` query text. It is decided and not yet
> built.
>
> **Demos (planned).** `demo/scenarios/starlark-queries` and
> `demo/scenarios/golden-between` will record the two walkthroughs below. They
> are outlined, not yet built: the feature is not built, so there is no running
> build to capture.

## Find out why a component is erroring

Run the shop from [View traces](traces.md#try-it-yourself) under `--tui` and
press `:`. A line that you type at the `:` prompt is a query: the tree and
graph show only what it selects, in place, and the footer shows the error if
it does not parse. Build the query up as you narrow in.

**1. Every trace with an error.** Start wide:

```python
span(status = "error")
```

Only the orders that failed are left. For the shop that is the one `gift`
order, with its error carried all the way up to `Orders.Create`.

**2. The component you suspect.** Add where the error is:

```python
span(service = "payments", status = "error")
```

Now a trace shows only if `payments` itself erred, not if it merely passed an
error along. Keyword arguments on one `span(...)` all hold on the same span.

**3. The attribute that marks it.** Pin it to the data:

```python
span(service = "payments", status = "error") & span(attrs = {"card.type": "gift"})
```

A key under `attrs` is an attribute of the span. The match is on value and
type: `"gift"` is the string, and `500` would not equal `"500"`. `&` keeps the
spans that are in both selections.

## Reproduce it without the TUI

`where(...)` is the query as a pipeline stage. Away from the TUI it prunes a
snapshot the same way the TUI prunes the tree, so you can pin a finding in a
script or a pull request:

```sh
praytel --tui -- shop                     # then type the query after :
praytel -e 'where(path(span(service = "payments", status = "error"))) \
             | snapshot("tree") | final | stdout' -- shop
```

```
# praytel-snapshot v1
## tree
× payments.Gateway.Charge
┃    unsupported card type: gift
┃    card.type │ gift
```

`where(s)` keeps the spans in `s` and nothing else. `path(s)` is a **lens**:
it widens a selection to each match with its ancestors and descendants, so you
still see where in the trace a match sits. The TUI prompt wraps what you type
in `path(...)` for you. See "Keep a golden of part of a run" below for other
lenses and how to write your own.

## What a query can test

A `span(...)` or `log(...)` builder holds conditions on one record. The
keywords:

| Builder | Keywords |
|---|---|
| `span(...)` | `name`, `service`, `component`, `kind`, `status`, `resource = {...}`, `attrs = {...}` |
| `log(...)` | `body`, `source`, `severity`, `attrs = {...}` |

A value is a literal (a string or a number) or a **matcher**:

| Matcher | Holds when |
|---|---|
| `match("RE")` | an anchored regular expression matches |
| `glob("GLOB")` | a glob matches |
| `contains("TEXT")` | the text contains the value |
| `eq(v)` | equal to `v`; the form for a bool: `eq(True)` |
| `~m` | the matcher `m` does not hold: `~match("RE")`, `~eq(v)`, `~exists()` |
| `gt(v)`, `ge(v)`, `lt(v)`, `le(v)` | ordered (numbers, durations) |
| `exists()` | the field is present, any value |
| `longer_than("200ms")`, `shorter_than("1s")` | span duration |
| `var("x")` | binds or reuses a value across a structural step |

So a span in `payments` whose status is not `ok`, and that has a `card.type`:

```python
span(service = "payments", status = ~eq("ok"), attrs = {"card.type": exists()})
```

A comparison on a field that is not there does not match. `~` turns that
around: `~m` holds on every record where `m` does not, so
`attrs = {"card.type": ~eq("gift")}` also matches a span with no `card.type`.
Add `exists()` in a second `span(...)` joined with `&` when the field must be
present.

`~` is the only way to negate a matcher. `not match("RE")` is plain Starlark
and gives `False`, so `span(...)` and `log(...)` refuse a bare bool and point
you to `~`; compare a bool attribute with `eq(True)` or `eq(False)`.

## Relate spans to each other

Between selections, operators describe the shape of the trace:

| Query | Keeps |
|---|---|
| `a \| b` | spans in either selection |
| `a & b` | spans in both selections |
| `~a` | spans not in `a` |
| `a >> b` | each `b` somewhere below an `a` |
| `a << b` | each `a` with a `b` somewhere below it |
| `b.child_of(a)` | each `b` whose parent is an `a` |
| `b.after(a)` | each `b` with an earlier sibling in `a` |
| `a.before(b)` | each `a` with a later sibling in `b` |
| `within(a)` | `a` and everything below it |
| `between(a, b)` | the call chain from `a` down to `b` |
| `count(a, at_least = N)` | `a`, only in a trace that has at least `N` (`at_most =`, `exactly =`) |

So "a payments span, somewhere under it a log that says refused" is:

```python
span(service = "payments") >> log(body = contains("refused"))
```

`>>`, `<<` and `child_of` need the whole trace to decide, because a child can
arrive before its parent. That is why they work in the TUI and in a snapshot,
but not on the append-only stream, which prints each line as it comes.

Starlark evaluates `and`, `or` and `not` itself and cannot overload them for a
selection, so use `&`, `|` and `~`. The TUI prompt and a one-expression `-e`
snippet refuse `and`, `or` and `not` with an error rather than do the wrong
thing; inside a `.star` file they keep their normal Starlark meaning.

## Turn a selection into a check

A check wraps a selection and sets the exit code. The checks are `never`,
`some`, `every`, `at_least`, `at_most`, `exactly` and `always`:

```python
never(span(service = "payments") >> span(service = "inventory"))
every(span(name = "Orders.Place"), has = exactly(1, span(name = "Gateway.Charge")))
exactly(1, span(name = "Gateway.Charge", status = "error"))
```

When a count check fails, praytel shows **near misses**: records that match the
identity fields (`name`, `service`, `component`) of the selection but fail one
other field, with the wanted and the actual value. A `Gateway.Charge` that
passed instead of erroring reads:

```
FAIL exactly(1, span(name = "Gateway.Charge", status = "error")): 0 matched
  near miss payments/Gateway.Charge in trace web/Orders.Create{order.id="A-1001"}
    status: want "error", got "ok"
```

That tells a missing span apart from a present span with the wrong value.

## Edit a pane with the prompt

Every pane of the TUI is the result of a small Starlark program. The default
panes are `tree()` and `graph()`. Press `:` to edit the program of the pane
you are looking at; when you run it, that pane shows the new result.

```python
slow = longer_than("200ms")
charge = span(name = "Gateway.Charge")

table(charge & slow, columns = ["service", "attrs.card.type", "duration"])
```

The value of the last expression is what the pane shows:

| The program ends with | The pane shows |
|---|---|
| A view, with or without stages: `where(path(span(status = "error"))) \| tree()` | That view. |
| One or more checks: `never(span(service = "payments") >> span(service = "inventory"))` | Each check: pass, fail or incomplete, with the items that failed. |
| A selection on its own: `span(service = "payments")` | An error. Use `/` to filter, or put the selection in `where(...) \| tree()`. |

The editor starts as one line, and Enter runs it. Enter adds a line instead
while a bracket is open; `alt+enter` and `ctrl+j` always add one. With more
than one line you see the whole program. Esc leaves the pane as it was.

Because the pane is the result of its program, nothing piles up: to undo a
line, change the program back, and running a program twice gives the same
pane. The names you assign are in the program in front of you. They belong
to that pane, and a name can be assigned once. `ctrl+w n` opens a new pane with
a copy of the current program, and `ctrl+w c` closes the pane you are in.

The `/` search is the quick filter. It accepts a Starlark selection, can use
the names of the pane's program, and does not change the program; fuzzy
search is unchanged.

`:w findings.star` writes the program of the current pane to a file,
refusing volatile values (ids, timestamps). The editor completes builder
names, matcher names, the program's names and the attribute keys in the run.

## Keep a golden of part of a run

A golden of a whole run is in [Keep a golden of your tests'
traces](golden-traces.md). To golden only the work between two spans, select
the range with `between(...)`. `where` keeps only what you select, so a new
span on either side does not change the file:

```python
decode = span(name = "Handler.Decode")
encode = span(name = "Handler.Encode")

output(
    where(between(decode, encode))
    | snapshot(sections = ["tree"])
    | final
    | file("testdata/handler.golden"),
)
```

A lens is a function from a selection to a wider selection. praytel has these:

| Lens | Keeps |
|---|---|
| `path(m)` | Each match, its ancestors and descendants. |
| `within(m)` | Each match and its descendants. |
| (none) | Each match only. |

A lens is ordinary Starlark, so you can write your own from the structure
operators and `load()` it wherever you need it:

```python
def with_callers(m):
    return m | span() << m          # each match and its ancestors

output(where(with_callers(span(status = "error"))) | tree() | final | stdout)
```

A kept span can have a parent that is not selected; the tree view writes `…`
on that line and joins it to the nearest kept ancestor. Thus a new span between
two kept spans adds no line to the golden.

## Where else queries go

| Place | What the query does |
|---|---|
| TUI `:` and `/` | Narrows the tree and graph live; type over it to re-narrow. |
| `where(...)` stage | Prunes `tree()`, `graph()` or a `snapshot()` output. |
| `where(...)` on the stream | Keeps matching lines; only a query one log can decide, such as `log(source = "stderr")`. |
| [Checks](../reference/praytel.1.md#checks) | `never`, `some`, `every` and the rest take selections and set the exit code. |
| [Tables](../reference/praytel.1.md#checks) | `table(selection, columns = [...])` writes one sorted row per selected span. |

## Next

[Keep a golden of your tests' traces](golden-traces.md).
