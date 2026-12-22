package starlark

import (
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/barry-hennessy/praytel/internal/selection"
)

// builderNames are the names of the builtins: builders, matchers, views,
// stages, triggers and sinks. A pane program has no use for some of them.
var builderNames = sync.OnceValue(func() []string {
	var out []string
	for name := range newCompiler(".", io.Discard).predeclared {
		switch name {
		case "output", "pane", "each", "tick", "settled", "final", "stdout", "stderr", "file", "exit":
			// The pane gives these.
		default:
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
})

// Keys are the attribute keys that a program can name.
type Keys struct {
	Attrs, Resource []string
}

// given finds the names that a program gives to values. The program is not
// complete while the user types it, so this cannot parse it.
var given = regexp.MustCompile(`(?m)^[ \t]*(?:def[ \t]+|for[ \t]+)?([A-Za-z_]\w*)[ \t]*(?:=(?:[^=]|$)|\(.*\)[ \t]*:|in\b)`)

// Complete gives the words that can stand at the end of before, the text of
// a pane program up to the cursor, and how many bytes of it they replace.
// They are builtins, names of the program or, in a string that names an
// attribute, keys. text is the whole program and names are those that it had
// when it last ran.
func Complete(before, text string, names []string, keys Keys) (typed int, words []string) {
	c := contextOf(before)
	var word string
	switch {
	case c.comment:
		return 0, nil
	case c.quote >= 0:
		word = before[c.quote:]
		words = c.keys(before, keys)
		if c.call == "attrs" { // globs with spaces between them
			word = word[strings.LastIndexByte(word, ' ')+1:]
			word = strings.TrimPrefix(word, "-")
		}
	default:
		i := len(before)
		for i > 0 && isWord(before[i-1]) {
			i--
		}
		word = before[i:]
		if word == "" || word[0] >= '0' && word[0] <= '9' || i > 0 && before[i-1] == '.' {
			return 0, nil
		}
		words = append(words, builderNames()...)
		words = append(words, names...)
		for _, m := range given.FindAllStringSubmatch(text, -1) {
			words = append(words, m[1])
		}
	}
	words = slices.DeleteFunc(slices.Clone(words), func(w string) bool { return w == word || !strings.HasPrefix(w, word) })
	slices.Sort(words)
	return len(word), slices.Compact(words)
}

func isWord(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// context is where in a program the cursor is.
type context struct {
	comment bool
	// quote is where the text of the open string starts, or -1.
	quote int
	// bracket is the innermost open bracket, call the name before it, or the
	// keyword argument that it is the value of. last is the last byte of
	// code before the string.
	bracket byte
	call    string
	last    byte
}

var beforeBracket = regexp.MustCompile(`([A-Za-z_]\w*)[ \t\n]*(?:=[ \t\n]*)?$`)

func contextOf(before string) context {
	c := context{quote: -1}
	var open []int
	for i := 0; i < len(before); {
		switch b := before[i]; b {
		case '#':
			end := strings.IndexByte(before[i:], '\n')
			if end < 0 {
				c.comment = true
				return c
			}
			i += end
		case '"', '\'':
			end, _ := stringEnd(before, i)
			if end < 0 {
				c.quote = i + 1
				i = len(before)
				continue
			}
			i, c.last = end, b
			continue
		case '(', '[', '{':
			open = append(open, i)
			c.last = b
		case ')', ']', '}':
			open = open[:max(0, len(open)-1)]
			c.last = b
		case ' ', '\t', '\r', '\n':
		default:
			c.last = b
		}
		i++
	}
	if len(open) > 0 {
		at := open[len(open)-1]
		c.bracket = before[at]
		if m := beforeBracket.FindStringSubmatch(before[:at]); m != nil {
			c.call = m[1]
		}
	}
	return c
}

// keys are the words for a string: attribute keys where the string is the
// key of attrs or resource, a glob of the stage attrs(), or a column.
func (c context) keys(before string, keys Keys) []string {
	first := c.last == c.bracket || c.last == ','
	switch {
	case c.bracket == '{' && c.call == "attrs" && first:
		return keys.Attrs
	case c.bracket == '{' && c.call == "resource" && first:
		return keys.Resource
	case c.bracket == '(' && c.call == "attrs":
		return keys.Attrs
	case c.bracket == '[' && c.call == "columns" && first:
		out := slices.Clone(selection.Columns())
		for _, k := range keys.Attrs {
			out = append(out, "attrs."+k)
		}
		for _, k := range keys.Resource {
			out = append(out, "resource."+k)
		}
		return out
	}
	return nil
}
