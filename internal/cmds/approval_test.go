package cmds

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/state"
)

func TestApprovalGate(t *testing.T) {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	p := &migrate.Plan{PlanID: "plan_abc", App: "shop"}
	mcpEnv := &commands.Env{Via: commands.ViaMCP, Approve: commands.ApprovePlanFile}

	err := approved(mcpEnv, p, false, "plan.json")
	if e := commands.AsError(err); err == nil || e.Code != "NEEDS_APPROVAL" || e.Exit != commands.ExitNeedsApproval || e.RetryCommand == "" {
		t.Fatalf("unapproved MCP apply: %v", err)
	}
	// Non-interactive CLI without --yes: refused, never prompts.
	if err := approved(&commands.Env{Via: commands.ViaCLI, Approve: commands.ApproveTerminal}, p, false, "plan.json"); err == nil {
		t.Error("non-interactive CLI apply without --yes was allowed")
	}
	if err := approved(&commands.Env{Via: commands.ViaCLI}, p, true, "plan.json"); err != nil {
		t.Errorf("CLI --yes: %v", err)
	}
	if err := approved(&commands.Env{Via: commands.ViaMCP, Approve: commands.ApproveAuto}, p, false, "plan.json"); err != nil {
		t.Errorf("auto mode: %v", err)
	}
	_ = state.Approve("plan_abc", "hillel")
	if err := approved(mcpEnv, p, false, "plan.json"); err != nil {
		t.Errorf("approved plan refused: %v", err)
	}
	if err := approved(mcpEnv, &migrate.Plan{PlanID: "plan_other"}, false, "x.json"); err == nil {
		t.Error("approval of one plan must not cover another")
	}
}
