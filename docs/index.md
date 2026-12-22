---
title: Praytel
summary: Praytel unifies a command's logs and OpenTelemetry traces on the command line.
weight: 1
---

# Praytel

Praytel is a transparent CLI wrapper: `praytel [flags] -- command`. It runs one
command, captures its stdout/stderr and the OTLP traces and logs it exports,
joins them, and prints a single view. There is no daemon, no collector and no
leftover files.

```sh
praytel -- go test ./...          # append-only stream
praytel --tui -- ./server         # live trace/span tree
```

## Guides

Each guide has commands you can run against a small example app, or against
tools you may already have, so you can see whether praytel is useful to you
before instrumenting any code of your own[^1].

1. [View traces from a running app](guides/traces.md): understand the apps you
   use, and have good traces ready for when something breaks.
2. [View logs correlated to traces](guides/logs.md): each log line under the
   span that emitted it.
3. [Get an overview of a system](guides/overview.md): which components are hit
   and how they are really wired together.
4. [Filter with queries](guides/queries.md): select exactly the spans and logs
   you mean, in the TUI, in a snapshot and in checks.
5. [Keep a golden of your tests' traces](guides/golden-traces.md): review and
   check what each test calls, in pull requests and CI.

## Reference

- [praytel(1)](reference/praytel.1.md): the wrapper command, its flags, TUI keys
  and exit status.


  [1]: If it's not useful I'd love to know why. Feel free to reach out via barryhennessy.com.
