---
title: Filter with queries
summary: One Starlark query language selects spans and logs within a trace. Narrow the live TUI to what you are chasing, keep only the spans that matter in a snapshot, and reuse the same selection in checks, tables and goldens.
weight: 36
---

# Filter with queries

Search finds a trace. A query says exactly which spans and logs you mean:
every erroring span, the ones in one service, the slow calls, the logs under
a failing component. The same query narrows the live TUI, prunes a snapshot,
and drives a [check or a table](../reference/praytel.1.md#checks).

[![Recording: a query narrows the live tree to the failing order, a pane becomes a table and then a check that shows near misses, and the check is written to a file that runs without the TUI](../assets/starlark-queries.gif)](../assets/starlark-queries.mp4)

A query works one trace at a time. It never joins two traces together.

Queries are Starlark, made with builders such as `span(...)` and `log(...)`.
The same text works on the command line, in a `.star` file and in the TUI.

## Find out why a component is erroring

Run the shop from [View traces](traces.md#try-it-yourself) under the TUI:

```sh
praytel --tui -- shop
```

A search that starts with `/` is a query. The tree and the graph show only
what it selects, in its place in the trace, and the footer shows the error if
it does not parse. Build it up as you narrow in.

**1. Every trace with an error.** Start wide:

```python
span(status = "error")
```

Only the order that failed is left: the `gift` one, with its error carried
all the way up to `Orders.Create`.

**2. The component you suspect.** Add where the error is:

```python
span(service = "payments", status = "error")
```

Now a trace shows only if `payments` itself erred, not if it merely passed an
error along. All the conditions of one `span(...)` hold on the same span.

**3. The attribute that marks it.** Pin it to the data:

```python
span(service = "payments", status = "error", attrs = {"card.type": "gift"})
```

A key under `attrs` is an attribute of the span. The match is on value and
type: `"gift"` is a string, and `500` does not equal `"500"`.

## Reproduce it without the TUI

`where(...)` is the query as a pipeline stage. Away from the TUI it prunes a
snapshot the same way, so you can pin a finding in a script or a pull request:

```sh
praytel -e 'where(span(service = "payments", status = "error")) | snapshot("tree") | final | stdout' -- shop
```

```
# praytel-snapshot v1
## tree
× payments.Gateway.Charge
┃    unsupported card type: gift
┃    card.type │ gift
┃ ──────────────────────────────────────────────────────────────────────────────
┆ × payments.Gateway.Bank.Authorize
┆      unsupported card type: gift
```

`where(s)` keeps the spans in `s` and nothing else. To see where in the trace
a match sits, widen the selection with a **lens**: `where(path(s))` keeps each
match with its ancestors and descendants. A search with `/` does that for you.

## What a query can test

`span(...)` and `log(...)` hold conditions on one record:

| Builder | Keywords |
|---|---|
| `span(...)` | `name`, `service`, `component`, `kind`, `status`, `duration`, `trace_id`, `attrs = {...}`, `resource = {...}` |
| `log(...)` | `body`, `source`, `severity`, `severity_text`, `trace_id`, `attrs = {...}` |

A value is a string or a number, which the field equals, or a **matcher**:

| Matcher | Holds when the field |
|---|---|
| `match("RE")` | matches the anchored regular expression |
| `glob("GLOB")` | matches the glob |
| `contains("TEXT")` | contains the text |
| `eq(v)` | equals `v`; the form for a bool, `eq(True)` |
| `gt(v)`, `ge(v)`, `lt(v)`, `le(v)` | is above, at least, below, at most `v` |
| `longer_than("200ms")`, `shorter_than("1s")` | is a longer or shorter duration |
| `exists()` | is there, with any value |
| `~m` | does not match `m`, or is not there |

So a payment that did not fail and took its time:

```python
span(name = "Gateway.Charge", status = ~eq("error"), duration = longer_than("200ms"))
```

A comparison with a field that is not there does not match, and `~` turns that
around: `attrs = {"card.type": ~eq("gift")}` also matches a span with no
`card.type`. Add `exists()` when the field must be there:

```python
span(attrs = {"card.type": exists() & ~eq("gift")})
```

## Relate spans to each other

Operators between selections describe the shape of the trace:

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
| `path(a)` | `a` and everything above and below it |
| `between(a, b)` | the call chain from `a` down to `b` |
| `count(a, at_least = n)` | `a`, only in a trace that has at least `n` (also `at_most`, `exactly`) |

So the logs of a refusal, somewhere under a payments span:

```python
span(service = "payments") >> log(body = contains("refused"))
```

`>>`, `<<` and the others need the whole trace to decide, because a child can
arrive before its parent. That is why they work in the TUI, in a snapshot and
in checks, but not on the append-only stream, which prints each line as it
comes.

Use `&`, `|` and `~` between selections. Starlark's own `and`, `or` and `not`
work on booleans only, and praytel gives an error if you use them on a
selection, rather than do the wrong thing.

## Turn a selection into a check

A check is a statement about a selection, and it sets the exit code. The
checks are `never`, `some`, `every`, `always`, `at_least`, `at_most` and
`exactly`. Put these in `checks.star`:

```python
never(span(service = "payments") >> span(service = "inventory"))
every(span(name = "Orders.Place"), has = exactly(1, span(name = "Gateway.Charge")))
exactly(4, span(name = "Gateway.Charge", status = "unset"))
```

```sh
praytel -e checks.star -- shop
```

```
praytel: check never(span(service = "payments") >> span(service = "inventory")): PASS
praytel: check every(span(name = "Orders.Place"), has = exactly(1, span(name = "Gateway.Charge"))): PASS
praytel: check exactly(4, span(name = "Gateway.Charge", status = "unset")): FAIL
  3 matched, want exactly 4
  near miss payments/Gateway.Charge in trace web/Orders.Create{order.id="A-1003"}
    status: want "unset", got "error"
```

praytel exits with 4. A **near miss** is a span with the name, service and
component that the check asks for, and another value in some other field. It
tells a span that is missing from a span that is there with the wrong value.

## Edit a pane

Every pane of the TUI is the result of a small Starlark program. The default
panes are `tree()` and `graph()`. With an empty search, press `:` to edit the
program of the pane you are looking at, and Enter to run it:

```python
charge = span(name = "Gateway.Charge")
slow = span(duration = longer_than("200ms"))

table(charge & slow, columns = ["service", "attrs.card.type", "duration"])
```

The value of the last expression is what the pane shows:

| The program ends with | The pane shows |
|---|---|
| A view, with or without stages: `where(path(span(status = "error"))) \| tree()` | That view. |
| One or more checks: `never(span(status = "error"))` | Each check: pass, fail or incomplete, with the items that failed. |
| A selection on its own: `span(service = "payments")` | An error. Type it after `/` to filter, or put it in `where(...) \| tree()`. |

Enter adds a line instead while a bracket is open or a block starts, and
Alt-Enter always adds one. Tab completes builders, matchers, your own names
and the attribute keys that the run sent. Esc leaves the pane as it was.

Because the pane is the result of its program, nothing piles up: to undo a
line, change the program back, and running a program twice gives the same
pane. The names you assign belong to that pane, and a `/` search there can use
them.

A name at the top level can be assigned once, in a pane and in a file. That
includes loop variables, so two loops need two names:

```python
for service in ["payments", "inventory"]:
    some(span(service = service))
for name in ["Orders.Create", "Orders.Place"]:
    exactly(4, span(name = name))
```

Inside a function a name can be assigned again.

Ctrl-W then `n` opens a new pane with a copy of the program, and Ctrl-W then
`c` closes the one you are in. Ctrl-S writes the program to a file:
`w findings.star`. A pane of checks becomes a file for `praytel -e`, and a view
one for `praytel --tui -e`. praytel does not write a program with a trace ID or
a timestamp in it, since the next run has others. All the keys are in
[praytel(1)](../reference/praytel.1.md#tui-keys).

## Keep a golden of part of a run

[Keep a golden of your tests' traces](golden-traces.md) keeps a whole run. To
keep only the work between two spans, select it with `between(...)`. This is
`charge.star`:

[![Recording: a Starlark file keeps the calls from placing an order to the bank as a golden, and a second run changes nothing in it](../assets/golden-between.gif)](../assets/golden-between.mp4)

```python
# The calls from placing an order down to the bank, and nothing beside them.
place = span(name = "Orders.Place")
bank = span(name = "Gateway.Bank.Authorize")

output(where(between(place, bank)) | no_attrs() | snapshot("tree") | final | file("charge.golden"))
```

```sh
praytel -e charge.star -- shop
```

The first order in `charge.golden`:

```
# praytel-snapshot v1
## tree
● checkout.Orders.Place
┃ ──────────────────────────────────────────────────────────────────────────────
┆ ● payments.Gateway.Charge
┆ ┃ ────────────────────────────────────────────────────────────────────────────
┆ ┆ ● payments.Gateway.Bank.Authorize
```

The stock spans beside the charge are not in it, so a change to them does not
change the file. A selected span whose parent is not selected shows below its
nearest selected ancestor, with `…` before its name.

A lens is ordinary Starlark: a function from a selection to a larger one. So
you can write your own, and `load()` it where you need it:

```python
def with_callers(m):
    return m | span() << m  # each match and its ancestors

output(where(with_callers(span(name = "Gateway.Bank.Authorize", status = "error"))) | tree() | final | stdout)
```

## Where else queries go

| Place | What the query does |
|---|---|
| TUI search, after `/` | Narrows the tree and the graph live. |
| `where(...)` in a pane or an output | Keeps only what it selects. |
| `where(...)` on the stream | Keeps matching lines. It takes only a query that one log can decide, such as `log(source = "stderr")`. |
| [Checks](../reference/praytel.1.md#checks) | `never`, `some`, `every` and the rest take selections and set the exit code. |
| [Tables](../reference/praytel.1.md#checks) | `table(selection, columns = [...])` writes one sorted row per selected span. |

## Next

[Keep a golden of your tests' traces](golden-traces.md).
