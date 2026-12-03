package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/providers/digitalocean"
	"github.com/hillelcoren/paasout/internal/state"
)

// Databases that run on the server (moved, or dev databases recreated there) need RAM too: the
// size a new server gets, the capacity check on an existing one, and analyze's estimate count
// them. Attached or kept databases don't run on the server and count nothing.
func TestDatabasesOnTheServerCountInItsSize(t *testing.T) {
	_, facts := setup(t)
	api := fakeDO(t)
	t.Setenv("DIGITALOCEAN_TOKEN", "t")
	getProvider = func(name string) (providers.Provider, bool) {
		if name == "digitalocean" {
			return digitalocean.Provider{BaseURL: api.URL}, true
		}
		return providers.Get(name)
	}
	t.Cleanup(func() { getProvider = providers.Get })
	key := filepath.Join(t.TempDir(), "id.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop\n"), 0o600)
	env := envFile(t, laravelEnv)
	plan := func(in Inputs) *Plan {
		t.Helper()
		in.Source, in.EnvFile = laravel, env
		b, err := BuildPlan(context.Background(), in, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b.Plan
	}

	// The app alone needs 2560 MB, plus 1024 MB for the OS, Docker and Caddy: a 4 GB droplet.
	attached := plan(Inputs{New: true, Server: "apps-1", SSHKey: key, DBEngine: "mysql"})
	moved := plan(Inputs{New: true, Server: "apps-1", SSHKey: key, DBEngine: "mysql", Databases: "move"})
	kept := plan(Inputs{New: true, Server: "apps-1", SSHKey: key, DBEngine: "mysql", Databases: "move", Keep: []string{attachedDB(t, laravel)}})
	if attached.Target.Size != "s-2vcpu-4gb" || kept.Target.Size != "s-2vcpu-4gb" || kept.Capacity.ThisAppMB != attached.Capacity.ThisAppMB {
		t.Errorf("attached %s (%d MB), kept %s (%d MB)", attached.Target.Size, attached.Capacity.ThisAppMB, kept.Target.Size, kept.Capacity.ThisAppMB)
	}
	if moved.Capacity.ThisAppMB != attached.Capacity.ThisAppMB+model.DatabaseMemoryMB(model.EngineMySQL) || moved.Target.Size != "s-4vcpu-8gb" {
		t.Errorf("a moved MySQL: %s with %d MB for the app (attached: %d MB)", moved.Target.Size, moved.Capacity.ThisAppMB, attached.Capacity.ThisAppMB)
	}

	// On an existing 4 GB server the moved database no longer fits.
	facts["root@203.0.113.5"] = readyFacts(4096)
	if err := state.SaveServer(state.Server{Name: "apps-2", Host: "root@203.0.113.5", Provider: "ssh"}); err != nil {
		t.Fatal(err)
	}
	if p := plan(Inputs{Server: "apps-2", DBEngine: "mysql"}); !p.Capacity.Fits {
		t.Errorf("attached on 4 GB: %+v", p.Capacity)
	}
	if p := plan(Inputs{Server: "apps-2", DBEngine: "mysql", Databases: "move"}); p.Capacity.Fits || !hasRule(p, "capacity") {
		t.Errorf("moved on 4 GB: %+v", p.Capacity)
	}

	// analyze counts a dev database, which is recreated on the server, and says so.
	app, err := Load(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	r := Analyze(app, "", "compose", "", nil, nil, nil)
	if r.DatabaseMB != model.DatabaseMemoryMB(model.EnginePostgres) || r.SuggestedServerMB != r.MemoryMB+ServerOverheadMB || r.MemoryMB < r.DatabaseMB {
		t.Errorf("analyze: %d MB, %d MB of it databases, server %d MB", r.MemoryMB, r.DatabaseMB, r.SuggestedServerMB)
	}
	if !strings.Contains(r.Text(), "databases on the server") {
		t.Errorf("analyze doesn't say the estimate includes the database:\n%s", r.Text())
	}
}

// Onto a server already running, the move adds no cost: the savings line (cutover's last line)
// says so instead of claiming the app now costs $0.
func TestSavingsOntoAnExistingServer(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	if err := state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Provider: "ssh"}); err != nil {
		t.Fatal(err)
	}
	b, err := BuildPlan(context.Background(), Inputs{Source: node, Server: "apps-1", CurrentCost: 40}, nil)
	if err != nil {
		t.Fatal(err)
	}
	line := b.Plan.Savings.Line(b.Plan.App)
	if line == "" || strings.Contains(line, "$0") || !strings.Contains(line, "$40/mo") || !strings.Contains(line, "already") {
		t.Errorf("savings line: %q", line)
	}
}

// --current-cost is the whole bill, kept parts included, and they go on billing on the old
// platform: the savings must say the real saving is smaller, not count them as saved.
func TestSavingsWithKeptPartsOnTheBill(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	if err := state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Provider: "ssh"}); err != nil {
		t.Fatal(err)
	}
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Server: "apps-1", CurrentCost: 120, Keep: []string{"queue"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := b.Plan.Savings
	for what, text := range map[string]string{"plan": s.Text(), "line": s.Line(b.Plan.App)} {
		if !strings.Contains(text, "queue") || !strings.Contains(text, "still") {
			t.Errorf("%s does not say the bill includes queue, which still bills: %q", what, text)
		}
	}
	// Without --keep, or with the source's own estimate of what moves, there's nothing to say.
	b, _ = BuildPlan(context.Background(), Inputs{Source: laravel, Server: "apps-1", CurrentCost: 120}, nil)
	if text := b.Plan.Savings.Text() + b.Plan.Savings.Line(b.Plan.App); strings.Contains(text, "still") {
		t.Errorf("nothing kept: %q", text)
	}
}

// attachedDB is the name of the fixture's one database.
func attachedDB(t *testing.T, source string) string {
	t.Helper()
	app, err := Load(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Databases) == 0 {
		return "db"
	}
	return app.Databases[0].Name
}
