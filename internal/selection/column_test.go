package selection_test

import (
	"strings"
	"testing"

	"github.com/barry-hennessy/praytel/internal/query"
	"github.com/barry-hennessy/praytel/internal/selection"
)

// Each field of a span has a column name.
func TestColumns(t *testing.T) {
	cases := map[string]query.Field{
		"name": builtin("span:name"), "component": builtin("span:component"), "kind": builtin("span:kind"),
		"status": builtin("span:status"), "duration": builtin("span:duration"), "id": builtin("span:id"),
		"parent_id": builtin("span:parent_id"), "trace_id": builtin("trace:id"), "trace_duration": builtin("trace:duration"),
		"service":            {Scope: "resource", Name: "service.name"},
		"attrs.input":        {Scope: "span", Name: "input"},
		"attrs.test.name":    {Scope: "span", Name: "test.name"},
		"resource.host.name": {Scope: "resource", Name: "host.name"},
	}
	for name, want := range cases {
		got, err := selection.Column(name)
		if err != nil || got != want {
			t.Errorf("%s is %+v, %v", name, got, err)
		}
	}
}

func TestColumnErrorsGiveTheNewForm(t *testing.T) {
	cases := map[string]string{
		"input": `did you mean "attrs.input"?`, "test.name": `did you mean "attrs.test.name"?`, "span.input": `did you mean "attrs.input"?`,
		"span:name": `did you mean "name"?`, "trace:id": `did you mean "trace_id"?`, "trace:duration": `did you mean "trace_duration"?`,
		"span:nope": "want name, service,", "attrs.": "want name, service,", "": "want name, service,",
	}
	for name, want := range cases {
		if _, err := selection.Column(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want it to contain %q", name, err, want)
		}
	}
}
