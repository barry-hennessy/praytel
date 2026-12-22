package selection

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	sl "go.starlark.net/starlark"

	"github.com/barry-hennessy/praytel/internal/query"
)

// keyword is a field of a selector by its keyword argument.
type keyword struct {
	name  string
	field query.Field
}

// The keywords of span(...) and log(...), in the order canonical text has
// them. After them come attrs and resource.
var (
	spanKeywords = []keyword{
		{"name", query.Field{Scope: "span", Intrinsic: true, Name: "name"}},
		{"service", query.Field{Scope: "resource", Name: "service.name"}},
		{"component", query.Field{Scope: "span", Intrinsic: true, Name: "component"}},
		{"kind", query.Field{Scope: "span", Intrinsic: true, Name: "kind"}},
		{"status", query.Field{Scope: "span", Intrinsic: true, Name: "status"}},
		{"duration", query.Field{Scope: "span", Intrinsic: true, Name: "duration"}},
		{"trace_id", query.Field{Scope: "trace", Intrinsic: true, Name: "id"}},
	}
	logKeywords = []keyword{
		{"body", query.Field{Scope: "log", Intrinsic: true, Name: "body"}},
		{"source", query.Field{Scope: "log", Intrinsic: true, Name: "source"}},
		{"severity", query.Field{Scope: "log", Intrinsic: true, Name: "severity"}},
		{"severity_text", query.Field{Scope: "log", Intrinsic: true, Name: "severity_text"}},
		{"trace_id", query.Field{Scope: "trace", Intrinsic: true, Name: "id"}},
	}
)

func keywords(k query.Kind) []keyword {
	if k == query.KindLog {
		return logKeywords
	}
	return spanKeywords
}

// dicts are the dictionary arguments of a selector, by their keyword: the
// scope of the attributes each holds.
func dicts(k query.Kind) []keyword {
	if k == query.KindLog {
		return []keyword{{"attrs", query.Field{Scope: "log"}}}
	}
	return []keyword{{"attrs", query.Field{Scope: "span"}}, {"resource", query.Field{Scope: "resource"}}}
}

// selectorFn is span(...) or log(...): every record that all the
// conditions hold on. The conditions go into the tree in a fixed order, so
// the order of the arguments does not matter.
func (v *Env) selectorFn(kind query.Kind) builtinFn {
	return func(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
		if len(args) > 0 {
			return nil, fmt.Errorf("%s: takes keyword arguments only", b.Name())
		}
		given := map[string]sl.Value{}
		for _, kw := range kwargs {
			given[string(kw[0].(sl.String))] = kw[1]
		}
		attrs := map[string]map[string]sl.Value{} // dictionary argument → entries
		for _, d := range dicts(kind) {
			x, ok := given[d.name]
			if !ok {
				continue
			}
			delete(given, d.name)
			items, err := byKey(x)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", b.Name(), d.name, err)
			}
			attrs[d.name] = items
		}
		// service is the resource's service.name: one field, one place.
		if x, ok := attrs["resource"]["service.name"]; ok {
			if _, twice := given["service"]; twice {
				return nil, fmt.Errorf("%s: service is resource[\"service.name\"]: give one of them", b.Name())
			}
			given["service"] = x
			delete(attrs["resource"], "service.name")
		}
		var preds []query.Pred
		size := 1
		add := func(what string, f query.Field, x sl.Value) error {
			p, err := pred(f, x)
			if err == nil {
				err = query.Check(query.Select{Kind: kind, Pred: p})
			}
			if err != nil {
				return fmt.Errorf("%s: %s: %w", b.Name(), what, err)
			}
			if m, ok := x.(Matcher); ok {
				size += m.nodes
			} else {
				size++
			}
			preds = append(preds, p)
			return nil
		}
		for _, k := range keywords(kind) {
			if x, ok := given[k.name]; ok {
				if err := add(k.name, k.field, x); err != nil {
					return nil, err
				}
				delete(given, k.name)
			}
		}
		for _, d := range dicts(kind) {
			items := attrs[d.name]
			for _, key := range slices.Sorted(maps.Keys(items)) {
				f := query.Field{Scope: d.field.Scope, Name: key}
				if err := add(fmt.Sprintf("%s[%q]", d.name, key), f, items[key]); err != nil {
					return nil, err
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(given)) {
			return nil, fmt.Errorf("%s: unexpected keyword argument %q (want %s)", b.Name(), name, strings.Join(argNames(kind), ", "))
		}
		if size > maxNodes {
			return nil, fmt.Errorf("%s: more than %d conditions", b.Name(), maxNodes)
		}
		var all query.Pred
		for _, p := range preds {
			if all == nil {
				all = p
			} else {
				all = query.PAnd{L: all, R: p}
			}
		}
		return Selection{Expr: query.Select{Kind: kind, Pred: all}, env: v, nodes: size}, nil
	}
}

func argNames(k query.Kind) []string {
	var out []string
	for _, w := range append(slices.Clone(keywords(k)), dicts(k)...) {
		out = append(out, w.name)
	}
	return out
}

// byKey reads the dictionary of attrs or resource.
func byKey(x sl.Value) (map[string]sl.Value, error) {
	d, ok := x.(*sl.Dict)
	if !ok {
		return nil, fmt.Errorf("want a dict of keys and conditions, not a %s", x.Type())
	}
	out := map[string]sl.Value{}
	for _, item := range d.Items() {
		key, ok := sl.AsString(item[0])
		if !ok {
			return nil, fmt.Errorf("a key is a string, not a %s", item[0].Type())
		}
		if !utf8.ValidString(key) {
			return nil, errors.New("a key is not UTF-8")
		}
		out[key] = item[1]
	}
	return out, nil
}
