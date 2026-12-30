package migrate

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/pricing"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/state"
)

// dataRuntime is a runtime that takes data copies, with a restart that can be made to fail.
type dataRuntime struct{ restartErr *error }

func (dataRuntime) Info() runtimes.Info {
	return runtimes.Info{Name: "fakedata", Title: "Fake data runtime", Notes: "test only", DataMove: true}
}
func (dataRuntime) Generate(app *model.App, _ runtimes.Options) (*runtimes.Bundle, error) {
	var domains []string
	for _, d := range app.Domains {
		domains = append(domains, d.Name)
	}
	return &runtimes.Bundle{Runtime: "fakedata", App: app.Name, Dir: runtimes.AppDir(app.Name), Manifest: runtimes.Manifest{App: app.Name, Runtime: "fakedata", Domains: domains}}, nil
}
func (dataRuntime) PlanServer(runtimes.ServerState) runtimes.ServerPlan { return runtimes.ServerPlan{} }
func (r dataRuntime) Deploy(ctx context.Context, d *runtimes.Deployment) error {
	return r.FindDatabases(ctx, d)
}
func (dataRuntime) FindDatabases(_ context.Context, d *runtimes.Deployment) error {
	d.DBEndpoints = map[string]runtimes.DBEndpoint{"db": {Engine: model.EngineMySQL, Network: "n", Host: "db", Port: "3306", User: "root", Password: "rootpw-123", Database: "shop"}}
	return nil
}
func (r dataRuntime) Restart(context.Context, *runtimes.Deployment) error { return *r.restartErr }

// cutoverSetup plans moving the laravel app's MySQL database to apps-1 with the fake runtime;
// every server run reports matching row counts.
func cutoverSetup(t *testing.T) (p *Plan, restartErr *error, servers map[string]*fakeServer, facts map[string]*runtimes.Facts) {
	t.Helper()
	servers, facts = setup(t)
	orig := lookupDNS
	t.Cleanup(func() { lookupDNS = orig })
	lookupDNS = func(context.Context, string) (string, []string, error) { return "", nil, errors.New("no such host") }
	restartErr = new(error)
	runtimes.Register(dataRuntime{restartErr: restartErr})
	facts["root@203.0.113.5"] = readyFacts(8192)
	if err := state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5", Provider: "ssh"}); err != nil {
		t.Fatal(err)
	}
	env := envFile(t, laravelEnv+"DB_CONNECTION=mysql\nDB_DATABASE=shop\nDB_USERNAME=doadmin\n")
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Server: "apps-1", EnvFile: env, Databases: "move", Runtime: "fakedata"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Plan.DataCopies) != 1 || b.Plan.Blockers != 0 {
		t.Fatalf("copies %+v blockers %d %+v", b.Plan.DataCopies, b.Plan.Blockers, b.Plan.Gotchas)
	}
	connect("root@203.0.113.5")
	servers["root@203.0.113.5"].say = "SRC users 3\nDST users 3"
	return b.Plan, restartErr, servers, facts
}

// Once the final copy is verified the server's database is the live one, even if restarting
// the app then fails: a later apply must not copy the old platform's data over it.
func TestCutoverMarksBeforeRestart(t *testing.T) {
	p, restartErr, _, _ := cutoverSetup(t)
	*restartErr = errors.New("restart failed")
	env, _ := testEnv()
	if _, err := Cutover(context.Background(), env, p, false, allow); err == nil || commands.AsError(err).Code != "RESTART_FAILED" {
		t.Fatalf("want the restart's failure: %v", err)
	}
	if !state.Marked(CutoverKey("apps-1", p.App)) {
		t.Error("a verified final copy isn't marked as cut over because the restart failed: the next apply would copy over live data")
	}
}

// A stop that fails may have stopped the app in part and paused its scheduled jobs: cutover
// starts it all again, and copies nothing.
func TestCutoverStartsAgainWhenStopFails(t *testing.T) {
	p, _, _, _ := cutoverSetup(t)
	restarts := 0
	runtimes.Register(stopFails{dataRuntime{restartErr: new(error)}, &restarts})
	env, _ := testEnv()
	_, err := Cutover(context.Background(), env, p, false, allow)
	if err == nil || !strings.Contains(err.Error(), "stop failed") {
		t.Fatalf("want the stop's failure: %v", err)
	}
	if restarts != 1 || state.Marked(CutoverKey("apps-1", p.App)) {
		t.Errorf("restarts %d, marked %v: want the app started again and not cut over", restarts, state.Marked(CutoverKey("apps-1", p.App)))
	}
}

type stopFails struct {
	dataRuntime
	restarts *int
}

func (stopFails) Stop(context.Context, *runtimes.Deployment) error { return errors.New("stop failed") }
func (s stopFails) Restart(context.Context, *runtimes.Deployment) error {
	*s.restarts++
	return nil
}

func allow(CutoverBinding) error { return nil }

// Cutover ends with the plan's savings and how to roll back: the DNS values to restore (when DNS
// still showed them) and that newer data on the server isn't in the old database.
func TestCutoverSavingsAndRollback(t *testing.T) {
	p, _, _, _ := cutoverSetup(t)
	p.Savings = pricing.Compare(&pricing.Current{MonthlyUSD: 40, Basis: "your bill"}, 25, "your existing server")
	lookupDNS = func(_ context.Context, d string) (string, []string, error) {
		if d != "shop.example.com" {
			return "", nil, errors.New("no such host")
		}
		return "acme-shop-x1y2.ondigitalocean.app", []string{"192.0.2.80"}, nil
	}
	env, _ := testEnv()
	out, err := Cutover(context.Background(), env, p, false, allow)
	if err != nil {
		t.Fatal(err)
	}
	text := out.Text()
	for _, want := range []string{"Now set DNS: shop.example.com A → 203.0.113.5 (currently CNAME acme-shop-x1y2.ondigitalocean.app)",
		"point DNS back to the old platform (shop.example.com CNAME acme-shop-x1y2.ondigitalocean.app)",
		"isn't in the old database", "paasout docs cutover", "\nacme-shop: $40 → $25/mo, about $180/yr saved (38%)."} {
		if !strings.Contains(text, want) {
			t.Errorf("cutover text lacks %q:\n%s", want, text)
		}
	}
	// The copy back comes before the old app reopens: it replaces the old database.
	if i, j := strings.Index(text, "copy it back first"), strings.Index(text, "take the old app out of maintenance"); i < 0 || j < i {
		t.Errorf("the copy back must come before the old app reopens:\n%s", text)
	}
	if !strings.HasSuffix(text, "(38%).") || out.Savings == nil || out.DNS[0].Previous != "CNAME acme-shop-x1y2.ondigitalocean.app" {
		t.Errorf("the savings line must end the output, and the result carry it: %+v", out)
	}

	// DNS already switched: the old values are unknown. No data copied: nothing to copy back.
	// No known cost: no savings line.
	o := &CutoverOutcome{App: "acme-shop", DNS: []DNSRecord{{Domain: "shop.example.com", Type: "A", Value: "203.0.113.5", PointsHere: true}}}
	o.Rollback = rollback(o)
	if text := o.Text(); !strings.Contains(text, "point DNS back to the values your DNS had before.") || strings.Contains(text, "old database") || strings.Contains(text, "$") {
		t.Errorf("text:\n%s", text)
	}
}

// A cutover approval is for what the cutover does: the server it copies onto, where the data
// comes from and the env file. Re-pointing the inventory server, editing the plan file's inputs
// or changing the env file after approval must not reuse it.
func TestCutoverBindingCoversWhatItDoes(t *testing.T) {
	p, _, servers, facts := cutoverSetup(t)
	ctx := context.Background()
	approved, err := BindCutover(ctx, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(approved.Summary, "apps-1 (root@203.0.113.5)") || !strings.Contains(approved.Summary, "db from mysql on db.internal:3306/shop") || strings.Contains(approved.Summary, "hunter2") {
		t.Errorf("summary %q", approved.Summary)
	}
	gate := func(b CutoverBinding) error {
		if b.Digest != approved.Digest {
			return errors.New("not approved for this")
		}
		return nil
	}
	if again, _ := BindCutover(ctx, p, nil); again != approved {
		t.Fatal("the binding isn't stable")
	}
	differs := func(name string, change, undo func()) {
		t.Helper()
		change()
		defer undo()
		env, _ := testEnv()
		before := len(servers["root@198.51.100.9"].scripts) + len(servers["root@203.0.113.5"].scripts)
		if _, err := Cutover(ctx, env, p, false, gate); err == nil || err.Error() != "not approved for this" {
			t.Errorf("%s: the approval was reused: %v", name, err)
		}
		if after := len(servers["root@198.51.100.9"].scripts) + len(servers["root@203.0.113.5"].scripts); after != before {
			t.Errorf("%s: the server was touched before the approval check", name)
		}
	}
	facts["root@198.51.100.9"] = readyFacts(8192)
	connect("root@198.51.100.9")
	differs("re-pointed server", func() {
		_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@198.51.100.9", Address: "198.51.100.9", Provider: "ssh"})
	}, func() {
		_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5", Provider: "ssh"})
	})
	in := p.Inputs
	differs("edited inputs", func() { p.Inputs.Name = "acme-other" }, func() { p.Inputs = in })
	envData, _ := os.ReadFile(p.Inputs.EnvFile)
	differs("env file key added", func() {
		_ = os.WriteFile(p.Inputs.EnvFile, append(append([]byte{}, envData...), "EXTRA_KEY=1\n"...), 0o600)
	}, func() { _ = os.WriteFile(p.Inputs.EnvFile, envData, 0o600) })
	differs("setting changed", func() {
		_ = os.WriteFile(p.Inputs.EnvFile, []byte(strings.Replace(string(envData), "ghp_tokentokentoken", "ghp_othertokenother", 1)), 0o600)
	}, func() { _ = os.WriteFile(p.Inputs.EnvFile, envData, 0o600) })

	// Unchanged, the approval holds.
	env, _ := testEnv()
	if _, err := Cutover(ctx, env, p, false, gate); err != nil {
		t.Errorf("unchanged: %v", err)
	}
}
