package selection

import (
	"fmt"
	"strings"

	"github.com/barry-hennessy/praytel/internal/query"
)

// columnsOnly are the fields that a table can show and no builder selects
// by: IDs that change on each run, and the length of the trace.
var columnsOnly = []keyword{
	{"id", query.Field{Scope: "span", Intrinsic: true, Name: "id"}},
	{"parent_id", query.Field{Scope: "span", Intrinsic: true, Name: "parent_id"}},
	{"trace_duration", query.Field{Scope: "trace", Intrinsic: true, Name: "duration"}},
}

// Column is the span field that a table column names: a keyword of span(),
// id, parent_id or trace_duration, or attrs.KEY or resource.KEY, where KEY
// is all the text after the first dot.
func Column(name string) (query.Field, error) {
	for _, ks := range [][]keyword{spanKeywords, columnsOnly} {
		for _, k := range ks {
			if k.name == name {
				return k.field, nil
			}
		}
	}
	if scope, key, ok := strings.Cut(name, "."); ok && key != "" {
		switch scope {
		case "attrs":
			return query.Field{Scope: "span", Name: key}, nil
		case "resource":
			return query.Field{Scope: "resource", Name: key}, nil
		}
	}
	if s := suggestColumn(name); s != "" {
		return query.Field{}, fmt.Errorf("unknown column %q: did you mean %q?", name, s)
	}
	return query.Field{}, fmt.Errorf("unknown column %q: want %s, attrs.KEY or resource.KEY", name, strings.Join(Columns(), ", "))
}

// Columns are the names of the fields that a table can show, without the
// attributes.
func Columns() []string {
	var out []string
	for _, ks := range [][]keyword{spanKeywords, columnsOnly} {
		for _, k := range ks {
			out = append(out, k.name)
		}
	}
	return out
}

// suggestColumn is the column that name most likely means: span:name is
// name, and any other name is an attribute.
func suggestColumn(name string) string {
	if scope, field, ok := strings.Cut(name, ":"); ok {
		if scope == "trace" {
			field = "trace_" + field
		}
		for _, n := range Columns() {
			if n == field {
				return n
			}
		}
		return ""
	}
	key := strings.TrimPrefix(name, "span.")
	if key == "" || strings.HasSuffix(key, ".") {
		return ""
	}
	return "attrs." + key
}
