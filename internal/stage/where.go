package stage

import (
	"iter"
	"maps"

	"github.com/barry-hennessy/praytel/internal/domain"
	"github.com/barry-hennessy/praytel/internal/projection"
	"github.com/barry-hennessy/praytel/internal/query"
)

// Where keeps what a query selects, and no other span. As a lens it shows
// the selected spans, each below its nearest selected ancestor, and the logs
// on them; if single logs are what the query selects, only those logs. A
// query such as path(m) selects more spans, to show a match in its place.
//
// On events, only a query that one log decides (see query.RecordLocal) can
// filter: it drops the logs it does not select and passes everything else.
// Plan validation sends any other query to views that read the projection.
func Where(e query.Expr) Stage {
	k, local := query.RecordLocal(e)
	return &where{e: e, logLocal: local && k == query.KindLog, onlyLogs: picksLogs(e)}
}

// picksLogs reports whether e selects single logs, on their own or with the
// spans around them.
func picksLogs(e query.Expr) bool {
	switch e := e.(type) {
	case query.Path:
		return picksLogs(e.X)
	case query.Within:
		return picksLogs(e.X)
	}
	k, local := query.RecordLocal(e)
	return local && k == query.KindLog
}

type where struct {
	e query.Expr
	// logLocal is true for a query that one log decides. onlyLogs is true
	// for such a query and for the spans around it.
	logLocal bool
	onlyLogs bool
	dropped  map[string]bool
}

func (w *where) OnEvent(ev domain.Event, emit func(domain.Event)) {
	if !w.logLocal {
		emit(ev)
		return
	}
	switch e := ev.(type) {
	case domain.LogReceived:
		l := &projection.Log{
			ID: e.ID, Body: e.Body, TraceID: e.TraceID, SpanID: e.SpanID, Source: e.Source,
			SeverityNumber: e.SeverityNumber, SeverityText: e.SeverityText, Attributes: e.Attributes,
		}
		if l.TraceID == "" {
			l.TraceID = e.DeclaredTraceID
		}
		if !query.MatchesLog(w.e, l) {
			if w.dropped == nil {
				w.dropped = map[string]bool{}
			}
			w.dropped[e.ID] = true
			return
		}
	case domain.LogAssigned:
		if w.dropped[e.ID] {
			return
		}
	}
	emit(ev)
}

func (w *where) Lens(r projection.Reader) projection.Reader {
	return &whereReader{Reader: r, w: w, version: -1}
}

// whereReader shows what the query keeps, worked out again whenever the
// projection under it changes.
type whereReader struct {
	projection.Reader
	w       *where
	version int
	// spans are the spans on show, as they show: a span whose parent is
	// hidden is a copy (see reconnect).
	spans  map[domain.SpanKey]*projection.Span
	logs   map[string]bool
	traces map[string]bool
	// above and walk are what reconnect works with, kept from one refresh
	// to the next so that it does not make them again.
	above map[domain.SpanKey]nearest
	walk  []domain.SpanKey
}

func (r *whereReader) refresh() {
	if r.Version() == r.version {
		return
	}
	r.version = r.Version()
	r.spans = map[domain.SpanKey]*projection.Span{}
	r.logs = map[string]bool{}
	r.traces = map[string]bool{}
	holders := map[domain.SpanKey]bool{}
	for id, t := range query.TracesOf(r.Reader) {
		res := query.Eval(r.w.e, t)
		for spanID := range res.Spans {
			r.spans[domain.SpanKey{TraceID: id, SpanID: spanID}] = t.Span(spanID)
			r.traces[id] = true
		}
		for logID := range res.Logs {
			r.logs[logID] = true
			// A selected log that sits on no real span -- a line the
			// program printed outside any span, or one that names a span
			// praytel never saw -- is shown under the span that stands in
			// for one. Keep that span, or the log has nowhere to show.
			l := r.Reader.Log(logID)
			if l == nil {
				continue
			}
			key := domain.SpanKey{TraceID: l.TraceID, SpanID: l.SpanID}
			if sp := r.Reader.Span(l.TraceID, l.SpanID); sp != nil && (sp.Synthetic || sp.Declared) && r.spans[key] == nil {
				r.spans[key] = sp
				r.traces[l.TraceID] = true
				holders[key] = true
			}
		}
	}
	r.reconnect()
	if !r.w.onlyLogs {
		// The logs of the spans on show. A stand-in span is on show for
		// its selected logs only.
		for l := range r.Reader.Logs() {
			key := domain.SpanKey{TraceID: l.TraceID, SpanID: l.SpanID}
			if r.spans[key] != nil && !holders[key] {
				r.logs[l.ID] = true
			}
		}
	}
}

// reconnect puts each span whose parent is hidden below its nearest ancestor
// on show, and marks it. With no ancestor on show the span is a root. Where
// the way up meets a span that never arrived, or a cycle, the span keeps the
// parent it has, so that a view still reports what is missing.
func (r *whereReader) reconnect() {
	copies := map[domain.SpanKey]*projection.Span{}
	if r.above == nil {
		r.above = map[domain.SpanKey]nearest{}
	}
	clear(r.above)
	for key, sp := range r.spans {
		parent := domain.SpanKey{TraceID: key.TraceID, SpanID: sp.ParentID}
		if sp.ParentID == "" || r.spans[parent] != nil {
			continue
		}
		top := r.shownAbove(parent)
		if !top.ok {
			continue
		}
		cp := *sp
		cp.ParentID, cp.Elided = top.id, top.id != ""
		copies[key] = &cp
	}
	maps.Copy(r.spans, copies)
}

// nearest is what is on show at a hidden span or above it: id is the
// nearest such span, or "" if the way up reaches a root first. ok is false
// if it reaches neither.
type nearest struct {
	id string
	ok bool
}

// shownAbove is the answer for the span at, which is hidden. It keeps the
// answer for each hidden span on the way up in r.above, so that the spans
// below one hidden span walk it once.
func (r *whereReader) shownAbove(at domain.SpanKey) nearest {
	known, walk := r.above, r.walk[:0]
	var top nearest
	for {
		if at.SpanID == "" {
			top = nearest{ok: true}
			break
		}
		if r.spans[at] != nil {
			top = nearest{id: at.SpanID, ok: true}
			break
		}
		if got, ok := known[at]; ok {
			// Also a span of this walk, which is a cycle: its answer is
			// the zero value until the walk ends.
			top = got
			break
		}
		up := r.Reader.Span(at.TraceID, at.SpanID)
		if up == nil || up.Declared {
			break
		}
		known[at] = nearest{}
		walk = append(walk, at)
		at.SpanID = up.ParentID
	}
	for _, key := range walk {
		known[key] = top
	}
	r.walk = walk
	return top
}

func (r *whereReader) Span(traceID, spanID string) *projection.Span {
	r.refresh()
	return r.spans[domain.SpanKey{TraceID: traceID, SpanID: spanID}]
}

func (r *whereReader) Spans() iter.Seq[*projection.Span] {
	r.refresh()
	return func(yield func(*projection.Span) bool) {
		for sp := range r.Reader.Spans() {
			shown := r.spans[domain.SpanKey{TraceID: sp.TraceID, SpanID: sp.ID}]
			if shown != nil && !yield(shown) {
				return
			}
		}
	}
}

func (r *whereReader) Log(id string) *projection.Log {
	r.refresh()
	if !r.logs[id] {
		return nil
	}
	return r.Reader.Log(id)
}

func (r *whereReader) Logs() iter.Seq[*projection.Log] {
	r.refresh()
	return func(yield func(*projection.Log) bool) {
		for l := range r.Reader.Logs() {
			if r.logs[l.ID] && !yield(l) {
				return
			}
		}
	}
}

func (r *whereReader) Len() int {
	r.refresh()
	return len(r.spans)
}

func (r *whereReader) TraceIDs() iter.Seq[string] {
	r.refresh()
	return func(yield func(string) bool) {
		for id := range r.Reader.TraceIDs() {
			if r.traces[id] && !yield(id) {
				return
			}
		}
	}
}
