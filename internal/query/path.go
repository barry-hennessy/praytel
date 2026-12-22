package query

import "github.com/barry-hennessy/praytel/internal/projection"

// Path is the "path" view of a result: the selected spans with their
// ancestors and descendants, so a match is shown in its place in the tree.
func (t *Trace) Path(r Result) map[string]bool {
	keep := t.withBelow(r.Spans)
	for id := range t.aboveSet(r.Spans) {
		keep[id] = true
	}
	return keep
}

// childrenOf are the spans of the trace by their parent. The trace does not
// change, so they are made once.
func (t *Trace) childrenOf() map[string][]string {
	if t.children == nil {
		t.children = map[string][]string{}
		for id, sp := range t.spans {
			if sp.ParentID != "" {
				t.children[sp.ParentID] = append(t.children[sp.ParentID], id)
			}
		}
	}
	return t.children
}

// withBelow is the spans of set and each span below one of them.
func (t *Trace) withBelow(set map[string]bool) map[string]bool {
	children := t.childrenOf()
	keep := map[string]bool{}
	var down func(id string)
	down = func(id string) {
		if keep[id] {
			return
		}
		keep[id] = true
		for _, c := range children[id] {
			down(c)
		}
	}
	for id := range set {
		if t.spans[id] != nil {
			down(id)
		}
	}
	return keep
}

// withAbove is the spans of set and each span above one of them.
func (t *Trace) withAbove(set map[string]bool) map[string]bool {
	keep := t.aboveSet(set)
	for id := range set {
		if t.spans[id] != nil {
			keep[id] = true
		}
	}
	return keep
}

// above keeps the spans with a descendant in set. As in hasAncestor, no
// span is above itself, also in a parent cycle.
func (t *Trace) above(set map[string]bool) keepFn {
	above := t.aboveSet(set)
	return func(sp *projection.Span) bool { return above[sp.ID] }
}

// aboveSet walks up from each span of set. A walk stops where an earlier
// walk passed, if that one reached a root: it marked all that is above.
func (t *Trace) aboveSet(set map[string]bool) map[string]bool {
	above, done := map[string]bool{}, map[string]bool{}
	walkOf := map[string]int{} // span → the last walk to pass it
	n := 0
	for id := range set {
		sp := t.spans[id]
		if sp == nil || done[id] {
			continue
		}
		n++
		walkOf[id] = n
		walk := []string{id}
		cycle := false
		for at := t.spans[sp.ParentID]; at != nil; at = t.spans[at.ParentID] {
			if cycle = walkOf[at.ID] == n; cycle {
				break
			}
			walkOf[at.ID] = n
			above[at.ID] = true
			if done[at.ID] {
				break
			}
			walk = append(walk, at.ID)
		}
		if !cycle {
			for _, id := range walk {
				done[id] = true
			}
		}
	}
	return above
}
