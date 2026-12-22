package plan_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/proptest"
	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// These property tests state rules of design/PIPELINE.md about plans, and
// check them on generated plans and queries. Each is written as
// proptest.Check(t, setup, test): the setup function above a test draws
// its case, and the test runs the code and then checks the result.

// "You can write a plan as JSON. The --print-plan flag shows the plan as
// JSON. Thus you can examine and test each plan": the JSON reads back as
// the same plan.
func TestPropAPlanReadsBackFromItsJSON(t *testing.T) {
	proptest.Check(t, proptest.AnyPlan, func(t *rapid.T, p plan.Plan) {
		var back plan.Plan
		err := json.Unmarshal(p.Explain(), &back)

		if err != nil {
			t.Fatalf("%s: %v", p.Explain(), err)
		}
		if !reflect.DeepEqual(back, p) {
			t.Fatalf("printed as\n%s\nit reads back as\n%+v\nwant\n%+v", p.Explain(), back, p)
		}
	})
}

// streamOf is a plan whose one output is the log stream, with a where
// stage of the query before it.
type streamOf struct {
	query query.Expr
	plan  plan.Plan
}

func theStreamWhere(q query.Expr) streamOf {
	where := plan.Stage{Kind: plan.StageWhere, Query: selection.Format(q)}
	return streamOf{query: q, plan: plan.Plan{Outputs: []plan.Output{proptest.TheStream(where)}}}
}

func theStreamOfAStructuralQuery(t *rapid.T) streamOf {
	q := proptest.AnyQuery(t)
	if !proptest.IsStructural(q) {
		t.Skip("not structural")
	}
	return theStreamWhere(q)
}

func theStreamOfAQueryOneLogDecides(t *rapid.T) streamOf {
	return theStreamWhere(proptest.QueryOneLogDecides(t))
}

// Rule 4: "A structural query must not connect to the trigger each. The
// plan validation stops this configuration."
func TestPropTheStreamRefusesAStructuralQuery(t *testing.T) {
	proptest.Check(t, theStreamOfAStructuralQuery, func(t *rapid.T, stream streamOf) {
		err := stream.plan.Validate()

		if err == nil {
			t.Fatalf("the stream took the structural query %s", selection.Format(stream.query))
		}
	})
}

// "A record-local query can make a decision when the event arrives. Thus
// … the stream view can use it." The stream writes logs, so the record is
// a log.
func TestPropTheStreamTakesAQueryOneLogDecides(t *testing.T) {
	proptest.Check(t, theStreamOfAQueryOneLogDecides, func(t *rapid.T, stream streamOf) {
		err := stream.plan.Validate()

		if err != nil {
			t.Fatalf("the stream refused %s: %v", selection.Format(stream.query), err)
		}
	})
}
