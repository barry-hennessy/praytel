// Package query is praytel's query tree and its evaluator, over one trace at
// a time. A query selects spans and logs, and combines the selections within
// a trace: the items in both, in either or not in one, and the items that
// are a child, below or after others. See design/PIPELINE.md, "Selections".
//
// The package has no syntax: queries are Starlark, and internal/selection
// makes the trees and writes them as text.
package query

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Kind is the kind of record a selector picks.
type Kind uint8

const (
	// KindSpan selects spans.
	KindSpan Kind = iota
	// KindLog selects logs.
	KindLog
)

func (k Kind) String() string {
	if k == KindLog {
		return "log"
	}
	return "span"
}

// Expr is a query: a set of spans and logs within one trace.
type Expr interface{ expr() }

type (
	// Select is span(...) or log(...): every record of Kind that Pred
	// matches. A nil Pred matches every record.
	Select struct {
		Kind Kind
		Pred Pred
	}
	// Both is both(L, R): if the trace has items of both, the items of both;
	// otherwise none. The two need not be the same span.
	Both struct{ L, R Expr }
	// Either is L | R: the items of either.
	Either struct{ L, R Expr }
	// Inter is L & R: the items in both.
	Inter struct{ L, R Expr }
	// Not is ~X: the spans of the trace not in X.
	Not struct{ X Expr }
	// Child is Kid.child_of(Parent): the items of Kid whose span's parent is in
	// Parent.
	Child struct{ Parent, Kid Expr }
	// Desc is Anc >> Kid: the items of Kid whose span has an ancestor in
	// Anc.
	Desc struct{ Anc, Kid Expr }
	// After is Next.after(Prev): the items of Next whose span has an earlier
	// sibling (same parent, earlier start) in Prev.
	After struct{ Prev, Next Expr }
	// Above is X << Below: the items of X whose span is an ancestor of a
	// span in Below.
	Above struct{ X, Below Expr }
	// Before is X.before(Later): the items of X whose span has a later
	// sibling (same parent, later start) in Later.
	Before struct{ X, Later Expr }
	// Within is within(X), which is X | X >> span(): the items of X and the
	// spans below them.
	Within struct{ X Expr }
	// Path is path(X), which is X | X >> span() | span() << X: the items of X
	// and the spans below and above them.
	Path struct{ X Expr }
	// Between is between(From, To), which is within(From) & (To | span() <<
	// To): the spans from an item of From down to an item of To, both ends
	// included.
	Between struct{ From, To Expr }
	// Count is count(X, at_least = N) for the Op Ge, at_most for Le and
	// exactly for Eq: the items of X if the trace has that many of them;
	// otherwise none.
	Count struct {
		X  Expr
		Op Op
		N  int64
	}
)

func (After) expr()   {}
func (Count) expr()   {}
func (Select) expr()  {}
func (Both) expr()    {}
func (Either) expr()  {}
func (Inter) expr()   {}
func (Not) expr()     {}
func (Child) expr()   {}
func (Desc) expr()    {}
func (Above) expr()   {}
func (Before) expr()  {}
func (Within) expr()  {}
func (Path) expr()    {}
func (Between) expr() {}

// Parts are the queries that e is made of, none for a Select.
func Parts(e Expr) []Expr {
	switch e := e.(type) {
	case Both:
		return []Expr{e.L, e.R}
	case Either:
		return []Expr{e.L, e.R}
	case Inter:
		return []Expr{e.L, e.R}
	case Not:
		return []Expr{e.X}
	case Child:
		return []Expr{e.Parent, e.Kid}
	case Desc:
		return []Expr{e.Anc, e.Kid}
	case After:
		return []Expr{e.Prev, e.Next}
	case Above:
		return []Expr{e.X, e.Below}
	case Before:
		return []Expr{e.X, e.Later}
	case Within:
		return []Expr{e.X}
	case Path:
		return []Expr{e.X}
	case Between:
		return []Expr{e.From, e.To}
	case Count:
		return []Expr{e.X}
	}
	return nil
}

// Pred is a condition on one record.
type Pred interface{ pred() }

type (
	// Cmp is Field Op Value.
	Cmp struct {
		Field Field
		Op    Op
		Value Value
		re    *regexp.Regexp // for Re, set by Check
	}
	// Exists is exists(Field): the record has the field.
	Exists struct{ Field Field }
	// PNot is ~P: it also holds on a record without the field of P.
	PNot struct{ P Pred }
	// PAnd is L & R, or two conditions of one selector.
	PAnd struct{ L, R Pred }
	// POr is L | R.
	POr struct{ L, R Pred }
)

func (*Cmp) pred()   {}
func (Exists) pred() {}
func (PNot) pred()   {}
func (PAnd) pred()   {}
func (POr) pred()    {}

// Op is a comparison.
type Op uint8

// Comparisons. Re is an anchored RE2 regular expression and Contains a
// literal substring. There is no "not equal": PNot is the one negation.
const (
	Eq Op = iota
	Gt
	Ge
	Lt
	Le
	Re
	Contains
)

var opText = [...]string{"eq", "gt", "ge", "lt", "le", "match", "contains"}

// String is the matcher that makes the comparison.
func (o Op) String() string { return opText[o] }

// Field names what a predicate or a table column reads: an intrinsic field
// of the record or its trace, such as span name or trace id, or an
// attribute of the record or of the span's resource.
type Field struct {
	// Scope is "span", "log", "trace" or "resource".
	Scope string
	// Intrinsic is false for an attribute, whose key is Name.
	Intrinsic bool
	Name      string
}

// String is the field as the builders name it: a keyword, or attrs["KEY"]
// or resource["KEY"].
func (f Field) String() string {
	switch {
	case f.Scope == "resource" && f.Name == "service.name":
		return "service"
	case f.Scope == "resource":
		return fmt.Sprintf("resource[%q]", f.Name)
	case !f.Intrinsic:
		return fmt.Sprintf("attrs[%q]", f.Name)
	case f.Scope == "trace":
		return "trace_" + f.Name
	}
	return f.Name
}

// ValueKind is the type of a literal.
type ValueKind uint8

const (
	// String is a quoted string.
	String ValueKind = iota
	// Int is an integer.
	Int
	// Float is a number with a fraction or exponent.
	Float
	// Bool is true or false.
	Bool
	// Ident is one of a fixed set of words: a span's status (unset, ok,
	// error) or kind (unspecified, internal, server, client, producer,
	// consumer), or a log's source (stdout, stderr, otlp).
	Ident
	// Duration is a length of time (I holds nanoseconds), for the duration
	// of a span.
	Duration
	// Arith is arithmetic over variables and numbers (E), such as var("x") * 2.
	// A bare variable that is not bound yet binds to the value it meets: see Env.
	Arith
)

// Value is a literal.
type Value struct {
	Kind ValueKind
	S    string
	I    int64
	F    float64
	B    bool
	E    *Expression
}

// Expression is arithmetic: a variable, a number, or Op ('+', '-', '*',
// '/') of two expressions.
type Expression struct {
	Var  string // the name of a variable
	Num  *Value // an Int, Float or Duration
	Op   byte
	L, R *Expression
}

// String is the value for an error message.
func (v Value) String() string {
	switch v.Kind {
	case Int:
		return strconv.FormatInt(v.I, 10)
	case Float:
		return strconv.FormatFloat(v.F, 'g', -1, 64)
	case Bool:
		return strconv.FormatBool(v.B)
	case Duration:
		return time.Duration(v.I).String()
	case Arith:
		return "a variable"
	}
	return strconv.Quote(v.S)
}
