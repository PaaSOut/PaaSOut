package cmds

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
)

// TestEveryCommandIsAgentReady fails if a command can't be used equally well by an agent: no
// schema, an undocumented input, no summary, or (except approve) missing from MCP.
func TestEveryCommandIsAgentReady(t *testing.T) {
	cmds := commands.All()
	if len(cmds) < 15 {
		t.Fatalf("only %d commands registered", len(cmds))
	}
	for _, c := range cmds {
		if c.Summary == "" || c.Effect == "" || c.Run == nil || c.Input == nil {
			t.Errorf("%s: incomplete definition", c.Name)
		}
		if _, err := c.Schema(); err != nil {
			t.Errorf("%s: schema: %v", c.Name, err)
		}
		positional := 0
		for _, f := range c.Fields() {
			if f.Doc == "" {
				t.Errorf("%s: input %s has no description", c.Name, f.Name)
			}
			if f.Positional {
				positional++
			}
		}
		if positional > 1 {
			t.Errorf("%s: more than one positional argument", c.Name)
		}
		if c.CLIOnly && c.Effect != commands.EffectApprove {
			t.Errorf("%s: only approvals may be CLI-only", c.Name)
		}
		if c.Effect == commands.EffectApprove && !c.CLIOnly {
			t.Errorf("%s: approvals must never be MCP tools", c.Name)
		}
		if c.Effect.NeedsApproval() || c.Effect == commands.EffectPlan {
			if len(c.Examples) == 0 {
				t.Errorf("%s: needs examples", c.Name)
			}
		}
	}
}
