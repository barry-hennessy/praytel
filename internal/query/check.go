package query

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
)

type fieldType uint8

const (
	ftAny fieldType = iota // an attribute
	ftString
	ftInt
	ftEnum
	ftDuration
)

type intrinsic struct {
	typ   fieldType
	enums []string
}

// intrinsics are the fields that a query can compare. A table can also show
// a span's id and parent_id, and the duration of the trace (see spanField).
var intrinsics = map[string]map[string]intrinsic{
	"span": {
		"name":      {typ: ftString},
		"component": {typ: ftString},
		"status":    {typ: ftEnum, enums: []string{"unset", "ok", "error"}},
		"kind":      {typ: ftEnum, enums: []string{"unspecified", "internal", "server", "client", "producer", "consumer"}},
		"duration":  {typ: ftDuration},
	},
	"trace": {
		"id": {typ: ftString},
	},
	"log": {
		"body":          {typ: ftString},
		"source":        {typ: ftEnum, enums: []string{"stdout", "stderr", "otlp"}},
		"severity":      {typ: ftInt},
		"severity_text": {typ: ftString},
	},
}

// Check validates every field and value of e and compiles its regular
// expressions. Call it on each new tree before evaluating it.
func Check(e Expr) error {
	switch e := e.(type) {
	case Select:
		if e.Pred == nil {
			return nil
		}
		return checkPred(e.Pred, e.Kind)
	case Both:
		return errors.Join(Check(e.L), Check(e.R))
	case Either:
		return errors.Join(Check(e.L), Check(e.R))
	case Inter:
		return errors.Join(Check(e.L), Check(e.R))
	case Not:
		return Check(e.X)
	case Child:
		return errors.Join(Check(e.Parent), Check(e.Kid))
	case Desc:
		return errors.Join(Check(e.Anc), Check(e.Kid))
	case After:
		return errors.Join(Check(e.Prev), Check(e.Next))
	case Count:
		if e.Op != Ge && e.Op != Le && e.Op != Eq {
			return fmt.Errorf("a count is at least, at most or exactly a number, not %s", e.Op)
		}
		return Check(e.X)
	case nil:
		return errors.New("empty query")
	}
	return fmt.Errorf("unknown query node %T", e)
}

func checkPred(p Pred, k Kind) error {
	switch p := p.(type) {
	case *Cmp:
		return checkCmp(p, k)
	case Exists:
		_, err := fieldInfo(p.Field, k)
		return err
	case PNot:
		return checkPred(p.P, k)
	case PAnd:
		return errors.Join(checkPred(p.L, k), checkPred(p.R, k))
	case POr:
		return errors.Join(checkPred(p.L, k), checkPred(p.R, k))
	}
	return fmt.Errorf("unknown predicate %T", p)
}

// fieldInfo checks that a record of kind k has f, and returns its type
// (nil for an attribute, which can hold any type).
func fieldInfo(f Field, k Kind) (*intrinsic, error) {
	allowed := map[Kind][]string{
		KindSpan: {"span", "trace", "resource"},
		KindLog:  {"log", "trace"},
	}[k]
	if !slices.Contains(allowed, f.Scope) {
		return nil, fmt.Errorf("a %s has no field %s", k, f)
	}
	if !f.Intrinsic {
		if f.Name == "" {
			return nil, errors.New("empty attribute name")
		}
		return nil, nil
	}
	in, ok := intrinsics[f.Scope][f.Name]
	if !ok {
		return nil, fmt.Errorf("a %s cannot be selected by %s", k, f)
	}
	return &in, nil
}

func checkCmp(c *Cmp, k Kind) error {
	in, err := fieldInfo(c.Field, k)
	if err != nil {
		return err
	}
	typ := ftAny
	if in != nil {
		typ = in.typ
	}
	if c.Value.Kind == Arith {
		if c.Op == Re || c.Op == Contains {
			return fmt.Errorf("%s needs text, not arithmetic", c.Op)
		}
		return checkExpression(c.Value.E)
	}
	switch {
	case typ == ftDuration && c.Value.Kind != Duration:
		return fmt.Errorf("want a duration such as \"200ms\", not %s", c.Value)
	case typ != ftDuration && c.Value.Kind == Duration:
		return errors.New("a duration compares only with the duration of a span")
	case typ != ftEnum && c.Value.Kind == Ident:
		return fmt.Errorf("%s is not a value of this field", c.Value)
	case typ == ftEnum:
		if c.Op != Eq {
			return fmt.Errorf("%s does not work here: use one of %v, or ~eq(...)", c.Op, in.enums)
		}
		if c.Value.Kind != Ident && c.Value.Kind != String || !slices.Contains(in.enums, c.Value.S) {
			return fmt.Errorf("want one of %v, not %s", in.enums, c.Value)
		}
		c.Value = Value{Kind: Ident, S: c.Value.S}
		return nil
	}
	switch c.Op {
	case Re:
		if c.Value.Kind != String {
			return errors.New("match needs a pattern")
		}
		re, err := regexp.Compile(`^(?:` + c.Value.S + `)$`)
		if err != nil {
			return err
		}
		c.re = re
	case Contains:
		if c.Value.Kind != String {
			return errors.New("contains needs text")
		}
	case Gt, Ge, Lt, Le:
		if c.Value.Kind == Bool {
			return fmt.Errorf("%s cannot order a bool", c.Op)
		}
	}
	if typ == ftInt && c.Value.Kind != Int && c.Value.Kind != Float {
		return fmt.Errorf("want a number, not %s", c.Value)
	}
	return nil
}

// RecordLocal reports whether one record decides the query on its own: a
// selector, or &, | and ~ of selectors of the same kind. Such a query can
// filter events as they arrive. Any other query needs the trace: its
// structure, or more than one record.
func RecordLocal(e Expr) (Kind, bool) {
	switch e := e.(type) {
	case Select:
		return e.Kind, true
	case Inter:
		return sameKind(e.L, e.R)
	case Either:
		return sameKind(e.L, e.R)
	case Not:
		return RecordLocal(e.X)
	}
	return 0, false
}

// SelectsLogs reports whether e can select logs. A structural query keeps
// the logs of the side it selects from, and ~ gives spans only.
func SelectsLogs(e Expr) bool {
	switch e := e.(type) {
	case Select:
		return e.Kind == KindLog
	case Both:
		return SelectsLogs(e.L) || SelectsLogs(e.R)
	case Either:
		return SelectsLogs(e.L) || SelectsLogs(e.R)
	case Inter:
		return SelectsLogs(e.L) && SelectsLogs(e.R)
	case Child:
		return SelectsLogs(e.Kid)
	case Desc:
		return SelectsLogs(e.Kid)
	case After:
		return SelectsLogs(e.Next)
	case Count:
		return SelectsLogs(e.X)
	}
	return false
}

func sameKind(a, b Expr) (Kind, bool) {
	ka, oka := RecordLocal(a)
	kb, okb := RecordLocal(b)
	return ka, oka && okb && ka == kb
}

func checkExpression(e *Expression) error {
	switch {
	case e == nil:
		return errors.New("empty arithmetic")
	case e.Var != "" || e.Num != nil:
		return nil
	}
	if e.Op == '/' && e.R.Num != nil && e.R.Num.I == 0 && e.R.Num.F == 0 {
		return errors.New("division by zero")
	}
	return errors.Join(checkExpression(e.L), checkExpression(e.R))
}

// CheckVars reports the variables of e that nothing binds. A variable is
// bound by a field that equals it in a span selection that stands alone on
// the upper or earlier side of a relation, for the selection on the other
// side. Anywhere else a comparison with an unbound variable would hold for
// any value, so a misspelt variable, or one meant to be bound by a side that
// is more than one selection, would quietly select everything.
func CheckVars(e Expr) error { return unboundErr(unbound(e, nil)) }

// CheckVarsBelow is CheckVars for e as it is evaluated with the variables
// that anchor binds (see BindSpan): anchor above, e below.
func CheckVarsBelow(anchor, e Expr) error { return unboundErr(unboundRel(anchor, e, nil)) }

func unboundErr(vars []string) error {
	var errs []error
	seen := map[string]bool{}
	for _, v := range vars {
		if !seen[v] {
			seen[v] = true
			errs = append(errs, fmt.Errorf(`nothing binds var("%s"): a field must equal it in one span(...) that is alone on the left of >>, in child_of or after, or first in every`, v))
		}
	}
	return errors.Join(errs...)
}

// unbound lists the variables e meets that are not in bound.
func unbound(e Expr, bound map[string]bool) []string {
	switch e := e.(type) {
	case Select:
		var out []string
		for _, v := range Vars(e) {
			if !bound[v] {
				out = append(out, v)
			}
		}
		return out
	case Both:
		return append(unbound(e.L, bound), unbound(e.R, bound)...)
	case Either:
		return append(unbound(e.L, bound), unbound(e.R, bound)...)
	case Inter:
		return append(unbound(e.L, bound), unbound(e.R, bound)...)
	case Not:
		return unbound(e.X, bound)
	case Count:
		return unbound(e.X, bound)
	case Child:
		return unboundRel(e.Parent, e.Kid, bound)
	case Desc:
		return unboundRel(e.Anc, e.Kid, bound)
	case After:
		return unboundRel(e.Prev, e.Next, bound)
	}
	return nil
}

// unboundRel is unbound for anchor and kid on the two sides of a relation.
// It follows Trace.related: only an anchor that is one span selection binds,
// and only the variables that kid uses.
func unboundRel(anchor, kid Expr, bound map[string]bool) []string {
	if sel, ok := anchor.(Select); ok && sel.Kind == KindSpan {
		inner := maps.Clone(bound)
		if inner == nil {
			inner = map[string]bool{}
		}
		for _, v := range Vars(kid) {
			if binds(sel.Pred, v) {
				inner[v] = true
			}
		}
		bound = inner
	}
	return append(unbound(anchor, bound), unbound(kid, bound)...)
}

// Vars are the variables an expression uses, in the order they appear.
func Vars(e Expr) []string {
	var out []string
	seen := map[string]bool{}
	var expr func(*Expression)
	expr = func(x *Expression) {
		if x == nil {
			return
		}
		if x.Var != "" && !seen[x.Var] {
			seen[x.Var] = true
			out = append(out, x.Var)
		}
		expr(x.L)
		expr(x.R)
	}
	var pred func(Pred)
	pred = func(p Pred) {
		switch p := p.(type) {
		case *Cmp:
			if p.Value.Kind == Arith {
				expr(p.Value.E)
			}
		case PNot:
			pred(p.P)
		case PAnd:
			pred(p.L)
			pred(p.R)
		case POr:
			pred(p.L)
			pred(p.R)
		}
	}
	var walk func(Expr)
	walk = func(e Expr) {
		switch e := e.(type) {
		case Select:
			if e.Pred != nil {
				pred(e.Pred)
			}
		case Both:
			walk(e.L)
			walk(e.R)
		case Either:
			walk(e.L)
			walk(e.R)
		case Inter:
			walk(e.L)
			walk(e.R)
		case Not:
			walk(e.X)
		case Child:
			walk(e.Parent)
			walk(e.Kid)
		case Desc:
			walk(e.Anc)
			walk(e.Kid)
		case After:
			walk(e.Prev)
			walk(e.Next)
		case Count:
			walk(e.X)
		}
	}
	walk(e)
	return out
}

// IsDuration reports whether f holds a duration.
func IsDuration(f Field) bool {
	return f.Intrinsic && intrinsics[f.Scope][f.Name].typ == ftDuration
}
