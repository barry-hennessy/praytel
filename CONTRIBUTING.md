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
