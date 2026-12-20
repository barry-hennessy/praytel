package proptest

import (
	"testing"

	"pgregory.net/rapid"
)

// Check checks a property on generated cases, with the setup of a case
// apart from the test of it. It has the shape of sweet.Run
// (github.com/barry-hennessy/test/sweet):
//
//	sweet.Run(t, "name", factory, func(t *testing.T, d deps) {...})
//	proptest.Check(t, given, func(t *rapid.T, g given) {...})
//
// given is the setup: it draws everything one case needs, and nothing
// else draws. property gets a fresh case each time. It runs the code under
// test, and then checks what came out, as two paragraphs.
func Check[G any](t *testing.T, given func(*rapid.T) G, property func(t *rapid.T, g G)) {
	t.Helper()
	rapid.Check(t, func(rt *rapid.T) { property(rt, given(rt)) })
}
