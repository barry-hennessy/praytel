# Filter with queries, and edit a pane. See docs/guides/queries.md.
Output "/out/starlark-queries.gif"
Output "/out/starlark-queries.mp4"

Source "/demo/common.tape"

# 1: the run
Ctrl+B
Type "1"
Sleep 1s
Type "praytel --tui -- shop"
Sleep 500ms
Enter
Wait+Screen@30s /complete/
Sleep 2s

# 2: a query
Ctrl+B
Type "2"
Sleep 1s
Type `/span(service = "payments", status = "error")`
Sleep 5s
Escape
Sleep 1s

# 3: the program of the pane
Ctrl+B
Type "3"
Sleep 1s
Type ":"
Sleep 1s
Ctrl+U
Type `table(span(name = "Gateway.Charge"), columns = ["attrs.card.type", "status", "duration"])`
Sleep 1s
Enter
Wait+Screen@30s /amex/
Sleep 4s

# 4: a second pane, with a check
Ctrl+B
Type "4"
Sleep 1s
Ctrl+W
Type "n"
Sleep 1s
Ctrl+U
Type `exactly(4, span(name = "Gateway.Charge", status = "unset"))`
Sleep 1s
Enter
Wait+Screen@30s /near miss/

# 5: near misses
Ctrl+B
Type "5"
Sleep 6s

# 6: write it
Ctrl+B
Type "6"
Sleep 1s
Ctrl+S
Sleep 500ms
Type "charge.star"
Sleep 1s
Enter
Wait+Screen@30s /wrote charge.star/
Sleep 3s
Ctrl+C
Sleep 1s

# 7: run it
Ctrl+B
Type "7"
Type "clear && praytel -e charge.star -- shop; echo exit code $?"
Sleep 500ms
Enter
Wait+Screen@30s /exit code 4/
Sleep 5s
