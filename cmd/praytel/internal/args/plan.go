package args

import (
	"os"

	"github.com/barry-hennessy/praytel/internal/plan"
	"github.com/barry-hennessy/praytel/internal/plan/starlark"
)

// Plan is the plan the flags make: the Starlark of --execute, or the mode
// flags, which are shorthand for plans. See design/PIPELINE.md.
func (c Config) Plan() (plan.Plan, error) {
	if c.Execute != "" {
		p, err := starlark.Compile(c.Execute, ".", os.Stderr)
		if err == nil && c.TUI && !p.HasSink(plan.SinkTUI) {
			p.Outputs = append(defaultPanes(), p.Outputs...)
			err = p.Validate()
		}
		return p, err
	}
	p := c.flagPlan()
	return p, p.Validate()
}

// defaultPanes are the panes of --tui, also if --execute declares none.
func defaultPanes() []plan.Output {
	pane := func(view string) plan.Output {
		return starlark.PaneOutput(view, plan.Output{View: plan.View{Kind: view}})
	}
	return []plan.Output{pane(plan.ViewTree), pane(plan.ViewGraph)}
}

func (c Config) flagPlan() plan.Plan {
	switch {
	case c.Snapshot:
		return plan.Plan{Outputs: []plan.Output{c.snapshotOutput()}}
	case c.TUI:
		return plan.Plan{Outputs: defaultPanes()}
	default:
		return plan.Plan{Outputs: []plan.Output{{
			Name: "stream",
			View: plan.View{Kind: plan.ViewStream},
			Emit: plan.Each,
			Sink: plan.Sink{Kind: plan.SinkStdout},
		}}}
	}
}

func (c Config) snapshotOutput() plan.Output {
	st := plan.Stage{Kind: plan.StageNoAttrs}
	if c.snapshotGlobs != nil {
		st = plan.Stage{Kind: plan.StageAttrs, Globs: *c.snapshotGlobs}
	}
	var sections []string
	if c.SnapshotTree {
		sections = append(sections, plan.SectionTree)
	}
	if c.SnapshotGraph {
		sections = append(sections, plan.SectionGraph)
	}
	return plan.Output{
		Name:   "snapshot",
		Stages: []plan.Stage{st},
		View:   plan.View{Kind: plan.ViewSnapshot, Sections: sections, Logs: c.SnapshotLogs},
		Emit:   plan.Final,
		Sink:   plan.Sink{Kind: plan.SinkStdout, Exit: true},
	}
}
