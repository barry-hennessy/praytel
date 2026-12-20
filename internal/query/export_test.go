package query

// SetUnboundHook sets the function told of each comparison with an unbound
// variable, and returns a function that puts the old one back.
func SetUnboundHook(f func(name string)) (restore func()) {
	old := unboundHook
	unboundHook = f
	return func() { unboundHook = old }
}
