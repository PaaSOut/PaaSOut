package cmds

import (
	"context"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/state"
)

// A removal needs a person: `paasout approve --remove` records an approval for that server,
// app and --delete-data, which the gate an agent goes through accepts, and nothing else.
func TestRemoveApproval(t *testing.T) {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5", Provider: "ssh"})
	s, _ := state.FindServer("apps-1")
	approve, _ := commands.Get("approve")
	mcpEnv := &commands.Env{Via: commands.ViaMCP, Approve: commands.ApprovePlanFile}
	gate := func(app string, deleteData bool) error {
		return approvedOnce(mcpEnv, oneShot{ID: migrate.RemoveKey("apps-1", app), Binding: migrate.BindRemove(s, app, deleteData),
			Need: "needs a person", Changed: "approved for something else"}, false)
	}
	if err := gate("shop", false); commands.AsError(err).Code != "NEEDS_APPROVAL" {
		t.Fatalf("unapproved: %v", err)
	}
	// approve without a terminal or --yes refuses; with nothing to approve it says what it needs.
	cli := &commands.Env{Via: commands.ViaCLI}
	if _, err := approve.Run(context.Background(), cli, &approveIn{approveRemoveIn: approveRemoveIn{Remove: "shop", Server: "apps-1"}}); commands.AsError(err).Code != "NEEDS_TERMINAL" {
		t.Errorf("no terminal: %v", err)
	}
	if _, err := approve.Run(context.Background(), cli, &approveIn{Yes: true}); commands.AsError(err).Code != "MISSING_INPUT" {
		t.Errorf("nothing to approve: %v", err)
	}
	res, err := approve.Run(context.Background(), cli, &approveIn{approveRemoveIn: approveRemoveIn{Remove: "Shop", Server: "apps-1"}, Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Summary, "Remove shop from apps-1 (root@203.0.113.5), keeping its data") || res.Next[0].Tool != "remove" || res.Next[0].Args["app"] != "shop" {
		t.Errorf("%+v", res)
	}
	if err := gate("shop", false); err != nil {
		t.Errorf("approved removal refused: %v", err)
	}
	// Not for deleting the data, another app, or the same server name on another host.
	if err := gate("shop", true); err == nil || !strings.Contains(err.Error(), "something else") {
		t.Errorf("--delete-data on a keep-data approval: %v", err)
	}
	if err := gate("shop-api", false); err == nil {
		t.Error("another app's removal was approved")
	}
	moved := *s
	moved.Host = "root@198.51.100.9"
	if err := approvedOnce(mcpEnv, oneShot{ID: migrate.RemoveKey("apps-1", "shop"), Binding: migrate.BindRemove(&moved, "shop", false)}, false); err == nil {
		t.Error("an approval for another host was reused")
	}
	// The remove command is an MCP tool with the person's step in its description.
	rm, _ := commands.Get("remove")
	if rm.CLIOnly || rm.Effect != commands.EffectDestructive || !strings.Contains(rm.Description, "paasout approve --remove") {
		t.Errorf("%+v", rm)
	}
}
