package plan_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
)

// These property tests state rules of design/PIPELINE.md about plans, and
// check them on generated plans and queries (see internal/proptest).

func where(q query.Expr) plan.Stage {
	return plan.Stage{Kind: plan.StageWhere, Query: query.Format(q)}
}

func valid(o plan.Output) error { return plan.Plan{Outputs: []plan.Output{o}}.Validate() }

// "You can write a plan as JSON. The --print-plan flag shows the plan as
// JSON. Thus you can examine and test each plan": the JSON reads back as
// the same plan.
func TestPropAPlanReadsBackFromItsJSON(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := proptest.AnyPlan(t)

		var back plan.Plan
		if err := json.Unmarshal(p.Explain(), &back); err != nil {
			t.Fatalf("%s: %v", p.Explain(), err)
		}

		if !reflect.DeepEqual(back, p) {
			t.Fatalf("printed as\n%s\nit reads back as\n%+v\nwant\n%+v", p.Explain(), back, p)
		}
	})
}

// Rule 4: "A structural query must not connect to the trigger each. The
// plan validation stops this configuration."
func TestPropTheStreamRefusesAStructuralQuery(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		q := proptest.AnyQuery(t)
		if !proptest.IsStructural(q) {
			t.Skip("not structural")
		}

		if err := valid(proptest.TheStream(where(q))); err == nil {
			t.Fatalf("the stream took the structural query %s", query.Format(q))
		}
	})
}

// "A record-local query can make a decision when the event arrives. Thus
// … the stream view can use it." The stream writes logs, so the record is
// a log.
func TestPropTheStreamTakesAQueryOneLogDecides(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		q := proptest.QueryOneLogDecides(t)

		if err := valid(proptest.TheStream(where(q))); err != nil {
			t.Fatalf("the stream refused %s: %v", query.Format(q), err)
		}
	})
}
