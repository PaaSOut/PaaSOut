//go:build unix

package cmds

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/secrets"
)

// Two runs of the same plan at once (two UI tabs, the UI and the CLI, two agents) could create
// two servers with --new: apply, cutover and remove hold a lock per plan and per server in
// PAASOUT_HOME, and a second run fails fast instead of starting. The other run is played here by
// a lock taken on the same file, as another process would.
func TestOneRunPerPlanAndServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PAASOUT_HOME", home)
	dir := t.TempDir()
	writePlan := func(id, server string) string {
		t.Helper()
		data, _ := json.Marshal(&migrate.Plan{PlanID: id, App: "shop", Runtime: "compose",
			Inputs: migrate.Inputs{Source: filepath.Join(dir, "missing.yaml")}, Target: migrate.Target{Server: server, New: true, Provider: "digitalocean"}})
		path := filepath.Join(dir, id+".json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	hold := func(name string) func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(home, "locks"), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(home, "locks", name), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		return func() { f.Close() }
	}
	run := func(name string, in any) error {
		c, _ := commands.Get(name)
		_, err := c.Run(context.Background(), &commands.Env{Via: commands.ViaMCP, Approve: commands.ApprovePlanFile, Emit: func(commands.Event) {}, Redactor: &secrets.Redactor{}}, in)
		return err
	}
	busy := func(err error, what, retry string) {
		t.Helper()
		ce := commands.AsError(err)
		if ce == nil || ce.Code != "RUN_IN_PROGRESS" || !strings.Contains(ce.Message, what) || !strings.Contains(ce.Hint, retry) {
			t.Errorf("want RUN_IN_PROGRESS (%q, hint %q): %v", what, retry, err)
		}
	}
	plan := writePlan("plan_abc", "apps-1")

	release := hold("plan-plan_abc.lock")
	busy(run("apply", &applyIn{Plan: plan}), "another run of this plan", "paasout apply")
	busy(run("cutover", &cutoverIn{Plan: plan}), "another run of this plan", "paasout cutover")
	release()
	if err := run("apply", &applyIn{Plan: plan}); commands.AsError(err) != nil && commands.AsError(err).Code == "RUN_IN_PROGRESS" {
		t.Errorf("the lock outlived its holder: %v", err)
	}

	// Another plan for the same new server (made again, or in another tab) waits its turn too,
	// and so does removing an app from that server.
	release = hold("server-apps-1.lock")
	busy(run("apply", &applyIn{Plan: writePlan("plan_def", "apps-1")}), "on server apps-1", "paasout apply")
	busy(run("remove", &removeIn{App: "shop", Server: "apps-1"}), "on server apps-1", "paasout remove shop --server apps-1")
	release()
}
