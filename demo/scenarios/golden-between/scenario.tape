# Keep a golden of part of a run. See docs/guides/queries.md.
Output "/out/golden-between.gif"
Output "/out/golden-between.mp4"

Source "/demo/common.tape"

# 1: the selection
Ctrl+B
Type "1"
Sleep 1s
Type "cat charge.star"
Sleep 500ms
Enter
Sleep 5s

# 2: stamp the golden
Ctrl+B
Type "2"
Sleep 1s
Type "praytel -e charge.star -- shop && echo done"
Sleep 500ms
Enter
Wait+Screen@30s /\ndone/

# 3: what it holds
Ctrl+B
Type "3"
Type "clear && head -20 charge.golden"
Sleep 500ms
Enter
Sleep 6s

# 4: stamp it again
Ctrl+B
Type "4"
Type "clear && cp charge.golden before.golden"
Enter
Type "praytel -e charge.star -- shop && diff before.golden charge.golden && echo no change"
Sleep 500ms
Enter
Wait+Screen@30s /\nno change/
Sleep 4s
