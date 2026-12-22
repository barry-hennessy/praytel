package selection

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.starlark.net/syntax"

	"github.com/barry-hennessy/praytel/internal/query"
)

// Format writes e as canonical text: the Starlark that makes it. Parse
// gives the same tree back. Arguments have a fixed order and the keys of a
// dictionary are sorted, so one tree has one text.
//
// The builders put one condition on each field of a selector, in that
// order. Format writes such trees; code that makes a tree of another form
// gets text for people to read, which Parse may refuse.
func Format(e query.Expr) string { return format(e, precLowest) }

// FormatAll writes selections as the arguments of a call.
func FormatAll(es ...query.Expr) string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = Format(e)
	}
	return strings.Join(parts, ", ")
}

// The precedence of Starlark's operators, lowest first.
const (
	precLowest = iota
	precOr     // |
	precAnd    // &
	precShift  // >> <<
	precAdd    // + -
	precMul    // * /
	precUnary  // ~ -
	precPrimary
)

// paren puts s, an operator expression of precedence prec, in brackets if
// it stands where only a higher one can.
func paren(s string, prec, outer int) string {
	if prec < outer {
		return "(" + s + ")"
	}
	return s
}

// binary writes l op r. The operators group from the left, so an operand of
// the same precedence needs brackets on the right.
func binary[T any](write func(T, int) string, l T, op string, r T, prec, outer int) string {
	return paren(write(l, prec)+" "+op+" "+write(r, prec+1), prec, outer)
}

func format(e query.Expr, outer int) string {
	switch e := e.(type) {
	case query.Select:
		return formatSelect(e)
	case query.Both:
		return "both(" + FormatAll(e.L, e.R) + ")"
	case query.Either:
		return binary(format, e.L, "|", e.R, precOr, outer)
	case query.Inter:
		if s, ok := formatRange(e); ok {
			return s
		}
		return binary(format, e.L, "&", e.R, precAnd, outer)
	case query.Desc:
		return binary(format, e.Anc, ">>", e.Kid, precShift, outer)
	case query.Not:
		return paren("~"+format(e.X, precUnary), precUnary, outer)
	case query.Child:
		return format(e.Kid, precPrimary) + ".child_of(" + Format(e.Parent) + ")"
	case query.After:
		return format(e.Next, precPrimary) + ".after(" + Format(e.Prev) + ")"
	case query.Above:
		return binary(format, e.X, "<<", e.Below, precShift, outer)
	case query.Before:
		return format(e.X, precPrimary) + ".before(" + Format(e.Later) + ")"
	case query.Within:
		return "within(" + Format(e.X) + ")"
	case query.Path:
		return "path(" + Format(e.X) + ")"
	case query.Between:
		return "between(" + FormatAll(e.From, e.To) + ")"
	case query.Count:
		return fmt.Sprintf("count(%s, %s = %d)", Format(e.X), boundNames[e.Op], e.N)
	}
	return fmt.Sprintf("<%T>", e)
}

var boundNames = map[query.Op]string{query.Ge: "at_least", query.Le: "at_most", query.Eq: "exactly"}

// formatRange writes two counts of one selection as the one call with both
// bounds that makes them.
func formatRange(e query.Inter) (string, bool) {
	least, ok := e.L.(query.Count)
	most, ok2 := e.R.(query.Count)
	if !ok || !ok2 || least.Op != query.Ge || most.Op != query.Le || least.N > most.N {
		return "", false
	}
	x := Format(least.X)
	if x != Format(most.X) {
		return "", false
	}
	return fmt.Sprintf("count(%s, at_least = %d, at_most = %d)", x, least.N, most.N), true
}

func formatSelect(e query.Select) string {
	var args []string
	entries := map[string][]string{} // dictionary argument → entries
	names := map[query.Field]string{}
	for _, k := range keywords(e.Kind) {
		names[k.field] = k.name
	}
	for _, c := range Conditions(e.Pred) {
		v := c.String()
		if name, ok := names[c.Field]; ok {
			args = append(args, name+" = "+v)
			continue
		}
		d := "attrs"
		if c.Field.Scope == "resource" {
			d = "resource"
		}
		entries[d] = append(entries[d], syntax.Quote(c.Field.Name, false)+": "+v)
	}
	for _, d := range dicts(e.Kind) {
		if es := entries[d.name]; len(es) > 0 {
			args = append(args, d.name+" = {"+strings.Join(es, ", ")+"}")
		}
	}
	return e.Kind.String() + "(" + strings.Join(args, ", ") + ")"
}

// Condition is what a selector says of one field.
type Condition struct {
	Field query.Field
	Pred  query.Pred
}

// String is the condition as the value of its argument, such as "error" or
// ge(500).
func (c Condition) String() string { return formatMatcher(c.Pred, precLowest, true) }

// Conditions are the conditions of a selector's predicate, in its order.
func Conditions(p query.Pred) []Condition {
	if p == nil {
		return nil
	}
	if f, ok := oneField(p); ok {
		return []Condition{{f, p}}
	}
	if and, ok := p.(query.PAnd); ok {
		return append(Conditions(and.L), Conditions(and.R)...)
	}
	return []Condition{{query.Field{Name: "?"}, p}} // not of the builders' form
}

// oneField is the field that every comparison of p is on.
func oneField(p query.Pred) (query.Field, bool) {
	var l, r query.Pred
	switch p := p.(type) {
	case *query.Cmp:
		return p.Field, true
	case query.Exists:
		return p.Field, true
	case query.PNot:
		return oneField(p.P)
	case query.PAnd:
		l, r = p.L, p.R
	case query.POr:
		l, r = p.L, p.R
	default:
		return query.Field{}, false
	}
	lf, lok := oneField(l)
	rf, rok := oneField(r)
	return lf, lok && rok && lf == rf
}

// formatMatcher writes p, which is on one field. A value on its own (alone)
// means equality, except a bool, which needs eq.
func formatMatcher(p query.Pred, outer int, alone bool) string {
	inner := func(p query.Pred, outer int) string { return formatMatcher(p, outer, false) }
	switch p := p.(type) {
	case query.Exists:
		return "exists()"
	case query.PNot:
		return paren("~"+inner(p.P, precUnary), precUnary, outer)
	case query.PAnd:
		return binary(inner, p.L, "&", p.R, precAnd, outer)
	case query.POr:
		return binary(inner, p.L, "|", p.R, precOr, outer)
	case *query.Cmp:
		v := formatValue(p.Value)
		if p.Op == query.Eq && alone && p.Value.Kind != query.Bool {
			return v
		}
		name := p.Op.String()
		if p.Value.Kind == query.Duration {
			switch p.Op {
			case query.Gt:
				name = "longer_than"
			case query.Lt:
				name = "shorter_than"
			}
		}
		return name + "(" + v + ")"
	}
	return fmt.Sprintf("<%T>", p)
}

func formatValue(v query.Value) string {
	switch v.Kind {
	case query.String, query.Ident:
		return syntax.Quote(v.S, false)
	case query.Int:
		return strconv.FormatInt(v.I, 10)
	case query.Float:
		return formatFloat(v.F)
	case query.Bool:
		if v.B {
			return "True"
		}
		return "False"
	case query.Duration:
		return syntax.Quote(time.Duration(v.I).String(), false)
	case query.Arith:
		return formatArith(v.E, precLowest)
	}
	return "<value>"
}

// formatFloat writes a number that Starlark reads as the same float, not as
// an int.
func formatFloat(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return fmt.Sprintf("float(%q)", strconv.FormatFloat(f, 'g', -1, 64))
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".e") {
		s += ".0"
	}
	return s
}

func formatArith(e *query.Expression, outer int) string {
	switch {
	case e.Var != "":
		return "var(" + syntax.Quote(e.Var, false) + ")"
	case e.Num != nil:
		return formatValue(*e.Num)
	}
	prec := precAdd
	if e.Op == '*' || e.Op == '/' {
		prec = precMul
	}
	return binary(formatArith, e.L, string(e.Op), e.R, prec, outer)
}
