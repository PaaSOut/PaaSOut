package cmds

import (
	"context"
	"strings"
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

// A cutover approval covers the binding it was given for; anything else needs a person again.
func TestCutoverApprovalIsBound(t *testing.T) {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	p := &migrate.Plan{PlanID: "plan_abc", App: "shop"}
	mcpEnv := &commands.Env{Via: commands.ViaMCP, Approve: commands.ApprovePlanFile}
	id := "plan_abc:" + migrate.CutoverStep
	approvedFor := migrate.CutoverBinding{Digest: "d1", Summary: "Cutover of shop on apps-1 (root@203.0.113.5)"}
	step := func(b migrate.CutoverBinding) error {
		return approvedStep(mcpEnv, id, b, cutoverQuestion, p, false, "paasout approve plan.json --cutover", "paasout cutover plan.json")
	}
	if err := step(approvedFor); commands.AsError(err).Code != "NEEDS_APPROVAL" {
		t.Fatalf("unapproved: %v", err)
	}
	_ = state.ApproveBound(id, "person", "d1")
	if err := step(approvedFor); err != nil {
		t.Errorf("approved binding refused: %v", err)
	}
	other := migrate.CutoverBinding{Digest: "d2", Summary: "Cutover of shop on apps-1 (root@198.51.100.9)"}
	err := step(other)
	if e := commands.AsError(err); err == nil || e.Code != "NEEDS_APPROVAL" || !strings.Contains(e.Message, "198.51.100.9") {
		t.Errorf("an approval for another server was reused: %v", err)
	}
	// An approval recorded without a binding (plan id only) covers no cutover.
	_ = state.Approve(id, "person")
	if err := step(approvedFor); err == nil {
		t.Error("an unbound approval was accepted")
	}
}

// Re-pointing a known server name at another machine silently retargets every plan and
// approval made for it: it needs --replace, and over MCP a person.
func TestServersAddRefusesRepointing(t *testing.T) {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Provider: "digitalocean", CreatedBy: "paasout"})
	c, _ := commands.Get("servers add")
	run := func(e *commands.Env, in *serverAddIn) error {
		_, err := c.Run(context.Background(), e, in)
		return err
	}
	mcpEnv := &commands.Env{Via: commands.ViaMCP, Approve: commands.ApprovePlanFile}
	err := run(mcpEnv, &serverAddIn{Name: "apps-1", Host: "root@198.51.100.9"})
	if e := commands.AsError(err); err == nil || e.Code != "SERVER_EXISTS" || !strings.Contains(e.Hint, "--replace") {
		t.Errorf("re-pointed without --replace: %v", err)
	}
	err = run(mcpEnv, &serverAddIn{Name: "apps-1", Host: "root@198.51.100.9", Replace: true})
	if e := commands.AsError(err); err == nil || e.Code != "NEEDS_APPROVAL" {
		t.Errorf("an agent re-pointed a server: %v", err)
	}
	if s, _ := state.FindServer("apps-1"); s.Host != "root@203.0.113.5" {
		t.Errorf("inventory changed: %+v", s)
	}
}
