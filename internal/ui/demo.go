package ui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/datamove"
	"github.com/paasout/paasout/internal/migrate"
	"github.com/paasout/paasout/internal/pricing"
	"github.com/paasout/paasout/internal/providers"
	"github.com/paasout/paasout/internal/providers/digitalocean"
	"github.com/paasout/paasout/internal/providers/hetzner"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/state"
)

// Demo mode (`paasout ui --demo`) shows every screen with example data, for trying the UI and
// for screenshots. Analyze, plan, approve and savings run for real on an embedded example app;
// the provider and App Platform price lists they read come from a local stand-in API serving
// the prices in site/prices.json. Apply, verify and cutover would reach a server, so they
// return canned results built from the real plan. The state directory is a temporary one, and
// nothing changes anywhere.

//go:embed demodata/app.yaml
var demoSpec []byte

const (
	demoSource   = "acme-shop/.do/app.yaml"
	demoApp      = "acme-shop"
	demoServer   = "apps-1"
	demoIP       = "203.0.113.24"
	demoPlanFile = "paasout-plan-acme-shop.json"
	demoEnvFile  = "acme-shop.env"
	demoKey      = "~/.ssh/id_ed25519.pub"
	// demoBill is what the example app's bill would be without Spaces, which stays where it
	// is: web $10 + two workers $5 + managed Postgres $15.15 (site/prices.json).
	demoBill = 35.15
)

// Prices from site/prices.json (as of 2026-12-03); demo_test.go checks they still match.
var (
	demoAppPlatform = []struct {
		Slug string
		USD  float64
	}{{"apps-s-1vcpu-0.5gb", 5}, {"apps-s-1vcpu-1gb-fixed", 10}, {"apps-s-1vcpu-2gb", 25}, {"apps-s-2vcpu-4gb", 50}, {"apps-s-2vcpu-8gb", 98}}
	demoHetzner = []demoSize{{"cpx12", 2048, 1, 40, 11.59}, {"cpx22", 4096, 2, 80, 20.09}, {"cpx32", 8192, 4, 160, 36.09}, {"cpx42", 16384, 8, 320, 70.09}}
	demoDroplet = []demoSize{{"s-1vcpu-2gb", 2048, 1, 50, 12}, {"s-2vcpu-4gb", 4096, 2, 80, 24}, {"s-4vcpu-8gb", 8192, 4, 160, 48}, {"s-8vcpu-16gb", 16384, 8, 320, 96}}
)

type demoSize struct {
	Slug   string
	MB     int
	VCPUs  int
	DiskGB int
	USD    float64
}

type demo struct {
	dir, spec, env, key string
	api                 *httptest.Server
	step                time.Duration

	mu   sync.Mutex
	plan *migrate.Plan // the last plan made, as the page sees it
	raw  []byte        // and as its file
}

func newDemo() (*demo, error) {
	dir, err := os.MkdirTemp("", "paasout-ui-demo-")
	if err != nil {
		return nil, err
	}
	d := &demo{dir: dir, step: 140 * time.Millisecond,
		spec: filepath.Join(dir, "app.yaml"), env: filepath.Join(dir, "demo.env"), key: filepath.Join(dir, "id_ed25519.pub")}
	files := map[string]string{
		d.spec: string(demoSpec),
		d.env:  "DATABASE_URL=postgres://shop:demo-pw-1@acme-pg.db.example:25060/shop\nSPACES_KEY=DEMOKEY0000\nSPACES_SECRET=demo-spaces-secret\n",
		d.key:  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoDemoDemoDemoDemoDemoDemoDemoDemoDemo demo@paasout\n",
	}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			return nil, err
		}
	}
	// A throwaway state directory, and price lists from the stand-in API: nothing reaches
	// ~/.paasout or a real provider.
	d.api = httptest.NewServer(http.HandlerFunc(demoAPI))
	for k, v := range map[string]string{"PAASOUT_HOME": filepath.Join(dir, "home"), "DIGITALOCEAN_TOKEN": "demo", "HCLOUD_TOKEN": "demo"} {
		if err := os.Setenv(k, v); err != nil {
			return nil, err
		}
	}
	pricing.DOBaseURL = d.api.URL
	providers.Register(hetzner.Provider{BaseURL: d.api.URL + "/hcloud"})
	providers.Register(digitalocean.Provider{BaseURL: d.api.URL})
	return d, nil
}

func (d *demo) cleanup() {
	d.api.Close()
	_ = os.RemoveAll(d.dir)
}

// demoAPI stands in for the three price lists plan reads: App Platform's instance sizes,
// DigitalOcean's droplet sizes and Hetzner's server types.
func demoAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var out any
	switch r.URL.Path {
	case "/v2/apps/tiers/instance_sizes":
		var list []map[string]string
		for _, s := range demoAppPlatform {
			list = append(list, map[string]string{"slug": s.Slug, "usd_per_month": fmt.Sprintf("%.2f", s.USD)})
		}
		out = map[string]any{"instance_sizes": list}
	case "/v2/sizes":
		var list []map[string]any
		for _, s := range demoDroplet {
			list = append(list, map[string]any{"slug": s.Slug, "memory": s.MB, "vcpus": s.VCPUs, "disk": s.DiskGB, "price_monthly": s.USD, "available": true,
				"regions": []string{"nyc1", "nyc3", "sfo3", "tor1", "ams3", "fra1", "lon1", "sgp1", "blr1", "syd1"}})
		}
		out = map[string]any{"sizes": list}
	case "/hcloud/server_types":
		var list []map[string]any
		for i, s := range demoHetzner {
			var locs, prices []map[string]any
			for _, l := range []string{"ash", "hil", "fsn1", "nbg1", "hel1", "sin"} {
				locs = append(locs, map[string]any{"name": l, "available": true})
				net := fmt.Sprintf("%.4f", s.USD/hetzner.EURToUSD) // billed in EUR; plan converts back
				prices = append(prices, map[string]any{"location": l, "price_monthly": map[string]string{"net": net, "gross": net}})
			}
			list = append(list, map[string]any{"id": i + 1, "name": s.Slug, "cores": s.VCPUs, "memory": float64(s.MB) / 1024, "disk": s.DiskGB,
				"cpu_type": "shared", "architecture": "x86", "locations": locs, "prices": prices})
		}
		out = map[string]any{"server_types": list, "meta": map[string]any{"pagination": map[string]any{"next_page": nil}}}
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

// fields reads a command input as a JSON map (the input types belong to package cmds).
func fields(in any) map[string]any {
	data, _ := json.Marshal(in)
	m := map[string]any{}
	_ = json.Unmarshal(data, &m)
	return m
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func boolean(m map[string]any, k string) bool {
	b, _ := m[k].(bool)
	return b
}

// call runs a registered command with f as its input.
func call(ctx context.Context, e *commands.Env, name string, f map[string]any) (*commands.Result, error) {
	c, _ := commands.Get(name)
	in := c.NewInput()
	data, _ := json.Marshal(f)
	if err := json.Unmarshal(data, in); err != nil {
		return nil, err
	}
	return c.Run(ctx, e, in)
}

// shown rewrites the demo's temporary paths as the page should show them.
func (d *demo) shown(s string) string {
	r := strings.NewReplacer(filepath.Join(d.dir, "plan.json"), demoPlanFile, d.spec, demoSource, d.env, demoEnvFile, d.key, demoKey)
	return r.Replace(s)
}

func (d *demo) planPath() string { return filepath.Join(d.dir, "plan.json") }

var errDemoTarget = &commands.Error{Code: "DEMO_ONLY", Exit: commands.ExitUsage,
	Message: "the demo plans a new Hetzner or DigitalOcean server only: it has no real server to inspect",
	Hint:    "choose A new server, or run paasout ui without --demo"}

// run answers one command the way the real one would, without touching anything.
func (d *demo) run(ctx context.Context, e *commands.Env, c *commands.Command, in any) (*commands.Result, error) {
	f := fields(in)
	switch c.Name {
	case "sources", "targets", "gotchas", "docs", "version", "commands", "schema":
		return c.Run(ctx, e, in)
	case "analyze":
		return d.analyze(ctx, e, f)
	case "plan":
		return d.makePlan(ctx, e, f)
	case "approve":
		if boolean(f, "cutover") {
			p := d.lastPlan(ctx)
			if err := state.ApproveBound(p.PlanID+":"+migrate.CutoverStep, "demo", "demo"); err != nil {
				return nil, err
			}
			return &commands.Result{OK: true, Summary: fmt.Sprintf("Approved: cutover of %s on %s (%s): final copy of %s, env file %s.", p.App, p.Target.Server, demoIP, copiesText(p), demoEnvFile)}, nil
		}
		d.lastPlan(ctx)
		res, err := call(ctx, e, "approve", map[string]any{"plan": d.planPath(), "yes": true})
		if err == nil {
			res.Summary, res.Next = d.shown(res.Summary), nil
		}
		return res, err
	case "apply":
		p := d.lastPlan(ctx)
		if err := d.play(ctx, e, applyEvents(p), -1); err != nil {
			return nil, err
		}
		o := d.outcome(p)
		return &commands.Result{OK: true, Summary: fmt.Sprintf("%s is running on %s (%s). Preview: %s", o.App, o.Server, o.Address, o.PreviewURL), Data: o}, nil
	case "verify":
		return &commands.Result{OK: true, Summary: "acme-shop on apps-1: 4 containers running, 2 checks passed.", Data: d.verify(d.lastPlan(ctx))}, nil
	case "cutover":
		p := d.lastPlan(ctx)
		if err := d.play(ctx, e, cutoverEvents(p), -1); err != nil {
			return nil, err
		}
		o := d.cutover(p)
		return &commands.Result{OK: true, Summary: o.Text(), Data: o}, nil
	case "savings":
		d.lastPlan(ctx)
		return call(ctx, e, "savings", map[string]any{"plan": d.planPath()})
	case "sources apps":
		return &commands.Result{OK: true, Summary: "3 apps", Data: []map[string]string{
			{"ref": "do:7f3a9c2e-acme-shop", "name": "acme-shop", "detail": "nyc, 3 components, 1 database"},
			{"ref": "do:2b81d0aa-acme-blog", "name": "acme-blog", "detail": "nyc, 1 component"},
			{"ref": "do:c94e1f73-acme-status", "name": "acme-status", "detail": "ams, 1 static site"},
		}}, nil
	case "servers list":
		return &commands.Result{OK: true, Summary: "3 servers", Data: d.servers()}, nil
	case "servers inspect":
		return &commands.Result{OK: true, Summary: "inspected", Data: d.inspect(str(f, "name"))}, nil
	}
	return &commands.Result{OK: true, Summary: "Demo: " + c.Name + " didn't run (nothing changes in demo mode)."}, nil
}

// analyze runs the real analyze on the embedded spec.
func (d *demo) analyze(ctx context.Context, e *commands.Env, f map[string]any) (*commands.Result, error) {
	f["source"] = d.spec
	if str(f, "env_file") != "" {
		f["env_file"] = d.env
	}
	res, err := call(ctx, e, "analyze", f)
	if err != nil {
		return nil, err
	}
	if r, ok := res.Data.(*migrate.Report); ok {
		r.Source.Ref = demoSource
	}
	res.Summary, res.Next = d.shown(res.Summary), nil
	return res, nil
}

func (d *demo) report(ctx context.Context, envFile bool) (*migrate.Report, error) {
	f := map[string]any{}
	if envFile {
		f["env_file"] = "x"
	}
	res, err := d.analyze(ctx, &commands.Env{Via: commands.ViaUI, Emit: func(commands.Event) {}}, f)
	if err != nil {
		return nil, err
	}
	return res.Data.(*migrate.Report), nil
}

// makePlan runs the real plan on the embedded spec, for a new server priced from the stand-in
// API, and keeps the plan for the steps after it.
func (d *demo) makePlan(ctx context.Context, e *commands.Env, f map[string]any) (*commands.Result, error) {
	prov := str(f, "provider")
	if !boolean(f, "new") || (prov != "hetzner" && prov != "digitalocean") {
		return nil, errDemoTarget
	}
	f["source"], f["ssh_key"], f["out"] = d.spec, d.key, d.planPath()
	if str(f, "env_file") != "" {
		f["env_file"] = d.env
	}
	res, err := call(ctx, e, "plan", f)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(d.planPath())
	if err != nil {
		return nil, err
	}
	var p migrate.Plan
	if err := json.Unmarshal([]byte(d.shown(string(raw))), &p); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.plan, d.raw = &p, []byte(d.shown(string(raw)))
	d.mu.Unlock()
	return &commands.Result{OK: true, Summary: d.shown(res.Summary), Data: map[string]any{"plan_file": demoPlanFile, "plan": &p}}, nil
}

// defaultTarget is the demo's choice on the Target step: a new Hetzner server with the
// database moved onto it, and today's bill.
func defaultTarget() map[string]any {
	return map[string]any{"new": true, "provider": "hetzner", "server": demoServer, "runtime": "compose", "databases": "move", "current_cost": demoBill, "env_file": "x"}
}

// lastPlan is the plan the page made, or the default one.
func (d *demo) lastPlan(ctx context.Context) *migrate.Plan {
	d.mu.Lock()
	p := d.plan
	d.mu.Unlock()
	if p != nil {
		return p
	}
	if _, err := d.makePlan(ctx, &commands.Env{Via: commands.ViaUI, Emit: func(commands.Event) {}, Redactor: nil}, defaultTarget()); err != nil {
		return &migrate.Plan{App: demoApp, Target: migrate.Target{Server: demoServer}}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.plan
}

func (d *demo) planJSON() ([]byte, error) {
	d.lastPlan(context.Background())
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.raw, nil
}

func copiesText(p *migrate.Plan) string {
	var parts []string
	for _, c := range p.DataCopies {
		parts = append(parts, fmt.Sprintf("%s (%s) from %s", c.Database, c.Engine, c.From))
	}
	if len(parts) == 0 {
		return "no databases"
	}
	return strings.Join(parts, ", ")
}

func (d *demo) outcome(p *migrate.Plan) *migrate.Outcome {
	o := &migrate.Outcome{App: p.App, Server: p.Target.Server, Host: "root@" + demoIP, Address: demoIP,
		PreviewURL: "https://" + p.App + "." + demoIP + ".sslip.io", Domains: []string{"shop.acme.example"}, AppDir: "/opt/paasout/apps/" + p.App}
	for _, c := range p.DataCopies {
		o.Data = append(o.Data, &datamove.Result{Database: c.Database, Engine: c.Engine, From: c.From, Tables: 9, Rows: 48211})
	}
	return o
}

func (d *demo) verify(p *migrate.Plan) map[string]any {
	base := "https://" + p.App + "." + demoIP + ".sslip.io"
	containers := []string{"web running Up 4 minutes", "queue running Up 4 minutes", "scheduler running Up 4 minutes"}
	if len(p.DataCopies) > 0 {
		containers = append(containers, "db running Up 5 minutes (healthy)")
	}
	return map[string]any{"app": p.App, "runtime": p.Runtime, "server": p.Target.Server, "address": demoIP, "containers": containers,
		"checks": []map[string]any{{"url": base + "/", "status": 200, "ms": 142}, {"url": base + "/healthz", "status": 200, "ms": 38}},
		"dns":    []map[string]any{{"domain": "shop.acme.example", "addresses": []string{"198.51.100.7"}, "points_here": false}},
	}
}

func (d *demo) cutover(p *migrate.Plan) *migrate.CutoverOutcome {
	counts := map[string]int64{"orders": 18204, "order_items": 22950, "customers": 4211, "products": 312, "sessions": 1740, "jobs": 829, "failed_jobs": 3, "migrations": 64, "settings": 18}
	o := &migrate.CutoverOutcome{App: p.App, Server: p.Target.Server, Restarted: true, Savings: p.Savings,
		DNS: []migrate.DNSRecord{{Domain: "shop.acme.example", Type: "A", Value: demoIP, Current: []string{"198.51.100.7"}, Previous: "CNAME acme-shop-x1y2z.ondigitalocean.app"}}}
	for _, c := range p.DataCopies {
		o.Data = append(o.Data, &datamove.Result{Database: c.Database, Engine: c.Engine, From: c.From, Tables: 9, Rows: 48331, Source: counts, Target: counts})
	}
	o.Rollback = "To roll back: "
	if len(o.Data) > 0 {
		o.Rollback += "data written to the server's databases after cutover isn't in the old database, so if it matters, leave the old app in maintenance and copy it back first (`paasout docs cutover` shows how). Then "
	}
	o.Rollback += "take the old app out of maintenance and point DNS back to the old platform (shop.acme.example CNAME acme-shop-x1y2z.ondigitalocean.app)."
	return o
}

func (d *demo) servers() []state.Server {
	t := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	return []state.Server{
		{Name: demoServer, Host: "root@" + demoIP, Address: demoIP, Provider: "hetzner", Region: "ash", Size: "cpx22", MemoryMB: 4096, CreatedBy: "paasout", Apps: []string{"acme-shop"}, AddedAt: t},
		{Name: "eu-1", Host: "root@198.51.100.40", Address: "198.51.100.40", Provider: "hetzner", Region: "fsn1", Size: "cpx32", MemoryMB: 8192, CreatedBy: "paasout", Apps: []string{"acme-blog", "acme-status"}, AddedAt: t},
		{Name: "office", Host: "deploy@192.0.2.15", Address: "192.0.2.15", Provider: "ssh", MemoryMB: 4096, AddedAt: t},
	}
}

func (d *demo) inspect(name string) map[string]any {
	switch name {
	case "office":
		return map[string]any{"os": "Debian GNU/Linux 12 (bookworm)", "arch": "x86_64", "memory_mb": 4096, "memory_available_mb": 2910, "disk_free_gb": 61, "docker": "27.5.1", "compose": "2.32.4"}
	case "eu-1":
		return map[string]any{"os": "Ubuntu 24.04.1 LTS", "arch": "x86_64", "memory_mb": 8192, "memory_available_mb": 5980, "disk_free_gb": 131, "docker": "28.0.1", "compose": "2.32.4",
			"apps": []runtimes.Manifest{{App: "acme-blog", MemoryMB: 768, Domains: []string{"blog.acme.example"}}, {App: "acme-status", MemoryMB: 256, Domains: []string{"status.acme.example"}}}}
	}
	return map[string]any{"os": "Ubuntu 24.04.1 LTS", "arch": "x86_64", "memory_mb": 4096, "memory_available_mb": 1210, "disk_free_gb": 64, "docker": "28.0.1", "compose": "2.32.4",
		"apps": []runtimes.Manifest{{App: demoApp, MemoryMB: 2048, Domains: []string{"shop.acme.example"}}}}
}

type demoEvent struct {
	step, level, msg string
}

// applyEvents is a believable run of the plan's own actions.
func applyEvents(p *migrate.Plan) []demoEvent {
	evs := []demoEvent{{"verify", "info", "recomputing " + p.PlanID + ": unchanged"}}
	title := "Hetzner Cloud"
	if p.Target.Provider == "digitalocean" {
		title = "DigitalOcean"
	}
	for _, a := range p.Actions {
		switch {
		case a.ID == "ssh-key":
			evs = append(evs, demoEvent{a.ID, "info", "checking your SSH key on " + title}, demoEvent{a.ID, "info", "key paasout-laptop is already there"})
		case a.ID == "create-server":
			evs = append(evs, demoEvent{a.ID, "info", fmt.Sprintf("creating %s server %s (%s, %s)", title, p.Target.Server, p.Target.Size, p.Target.Region)},
				demoEvent{a.ID, "info", "server is up at " + demoIP + "; waiting for ssh and first-boot setup"}, demoEvent{a.ID, "output", "Docker 28.0.1 ready"})
		case a.ID == "edge":
			evs = append(evs, demoEvent{a.ID, "info", "setting up the shared edge (Caddy on 80/443)"}, demoEvent{a.ID, "output", " Container paasout-edge-caddy-1  Started"})
		case a.ID == "upload":
			evs = append(evs, demoEvent{a.ID, "info", strings.ToLower(a.Title[:1]) + a.Title[1:]})
		case a.ID == "deploy":
			evs = append(evs, demoEvent{a.ID, "info", "pulling images and starting " + p.App}, demoEvent{a.ID, "output", " web Pulled"}, demoEvent{a.ID, "output", " queue Pulled"},
				demoEvent{a.ID, "output", " Container acme-shop-db-1  Healthy"}, demoEvent{a.ID, "output", " Container acme-shop-web-1  Started"},
				demoEvent{a.ID, "output", " Container acme-shop-queue-1  Started"}, demoEvent{a.ID, "output", " Container acme-shop-scheduler-1  Started"})
		case strings.HasPrefix(a.ID, "copy-data-"):
			db := strings.TrimPrefix(a.ID, "copy-data-")
			evs = append(evs, demoEvent{a.ID, "info", "copying " + db + " to the server (a test copy; the old app keeps running)"},
				demoEvent{a.ID, "output", "pg_dump: 9 tables"}, demoEvent{a.ID, "info", db + ": copied 9 tables, 48211 rows; every table's row count matches"})
		case a.ID == "backups":
			evs = append(evs, demoEvent{a.ID, "info", "nightly backup at 03:15, 7 days kept in /opt/paasout/backups/" + p.App})
		default:
			evs = append(evs, demoEvent{a.ID, "info", a.Title})
		}
	}
	return append(evs, demoEvent{"deploy", "info", "https://" + p.App + "." + demoIP + ".sslip.io/ answers 200"})
}

func cutoverEvents(p *migrate.Plan) []demoEvent {
	evs := []demoEvent{{"cutover", "info", "checking the approval: " + p.Target.Server + " (" + demoIP + "), " + copiesText(p) + ", " + demoEnvFile},
		{"cutover", "info", "stopping " + p.App + "'s writers on the server (web, queue, scheduler)"}}
	for _, c := range p.DataCopies {
		evs = append(evs, demoEvent{"copy-data-" + c.Database, "info", "final copy of " + c.Database + " (" + string(c.Engine) + ") from " + c.From},
			demoEvent{"copy-data-" + c.Database, "info", c.Database + ": copied 9 tables, 48331 rows; every table's row count matches"})
	}
	return append(evs, demoEvent{"cutover", "info", "restarted " + p.App + " on " + p.Target.Server})
}

// play emits the first n canned events (all when n < 0), paced like a real run.
func (d *demo) play(ctx context.Context, e *commands.Env, evs []demoEvent, n int) error {
	if n < 0 || n > len(evs) {
		n = len(evs)
	}
	for _, ev := range evs[:n] {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.step):
		}
		e.Emit(commands.Event{Time: time.Now().UTC(), Step: ev.step, Message: ev.msg, Level: ev.level})
	}
	return nil
}

func events(evs []demoEvent, n int) []commands.Event {
	if n < 0 || n > len(evs) {
		n = len(evs)
	}
	t := time.Date(2026, 12, 3, 14, 2, 0, 0, time.UTC)
	var out []commands.Event
	for i, ev := range evs[:n] {
		out = append(out, commands.Event{Time: t.Add(time.Duration(i) * 1700 * time.Millisecond), Step: ev.step, Message: ev.msg, Level: ev.level})
	}
	return out
}

// demoScreens are the states /demo/<screen> opens, in order.
var demoScreens = []string{"source", "source-detected", "source-platform", "analyze", "target", "secrets", "secrets-ready", "plan", "approve",
	"deploy", "deploy-error", "deploy-done", "preview", "cutover-approve", "cutover-run", "cutover", "servers"}

// state is the page's whole state at one screen, so every screen can be opened (and
// screenshotted) straight from its URL: /demo/<screen>.
func (d *demo) state(ctx context.Context, screen string) (map[string]any, error) {
	steps := []string{"source", "analyze", "target", "secrets", "plan", "approve", "deploy", "preview", "cutover"}
	base := screen
	if screen == "servers" {
		base = "plan"
	}
	for _, s := range steps {
		if strings.HasPrefix(screen, s+"-") {
			base = s
		}
	}
	at := -1
	for i, s := range steps {
		if s == base {
			at = i
		}
	}
	if at < 0 {
		return nil, fmt.Errorf("no demo screen %q", screen)
	}
	plain, err := d.report(ctx, false)
	if err != nil {
		return nil, err
	}
	withEnv, err := d.report(ctx, true)
	if err != nil {
		return nil, err
	}
	p := d.lastPlan(ctx)
	st := map[string]any{
		"screen": screen,
		"source": map[string]any{"mode": "file", "ref": demoSource, "platform": "do"},
		"target": map[string]any{"mode": "new", "provider": "hetzner", "region": "", "size": "", "server": demoServer,
			"runtime": "compose", "skip": []string{}, "current_cost": demoBill},
		"dbMove":        []string{"db"},
		"sizes":         sizes(p),
		"servers":       d.servers(),
		"serverDetails": map[string]any{demoServer: d.inspect(demoServer), "eu-1": d.inspect("eu-1"), "office": d.inspect("office")},
	}
	switch screen {
	case "source":
		st["source"] = map[string]any{"mode": "file", "ref": "", "platform": "do"}
	case "source-detected":
		st["source"] = map[string]any{"mode": "file", "ref": demoSource, "platform": "do", "read": true}
		st["report"] = plain
	case "source-platform":
		st["source"] = map[string]any{"mode": "platform", "ref": "", "platform": "do", "tokenSet": true,
			"apps": []map[string]string{
				{"ref": "do:7f3a9c2e-acme-shop", "name": "acme-shop", "detail": "nyc, 3 components, 1 database"},
				{"ref": "do:2b81d0aa-acme-blog", "name": "acme-blog", "detail": "nyc, 1 component"},
				{"ref": "do:c94e1f73-acme-status", "name": "acme-status", "detail": "ams, 1 static site"},
			}}
	}
	if screen == "servers" {
		st["panel"] = true
	}
	if at >= 1 {
		st["report"], st["missing"] = plain, plain.MissingSecrets
	}
	if screen == "secrets" {
		st["env"] = map[string]any{"mode": "new", "file": "", "keys": []string{}}
	}
	if at >= 4 || screen == "secrets-ready" {
		st["env"] = map[string]any{"mode": "existing", "file": demoEnvFile, "keys": withEnv.SecretKeys, "written": true}
		st["report"], st["missing"] = withEnv, []string{}
	}
	if at >= 4 {
		st["plan"], st["planFile"] = p, demoPlanFile
	}
	if at >= 6 {
		st["approved"] = true
		evs := applyEvents(p)
		run := map[string]any{"command": "apply", "status": "running", "events": events(evs, len(evs)*2/3)}
		switch {
		case screen == "deploy-error":
			cut := 0
			for i, ev := range evs {
				if ev.step == "deploy" && cut == 0 {
					cut = i + 3
				}
			}
			run["status"] = "error"
			run["events"] = append(events(evs, cut), commands.Event{Time: time.Date(2026, 12, 3, 14, 2, 40, 0, time.UTC), Step: "deploy", Level: "output", Message: "web  | Error: getaddrinfo ENOTFOUND redis"})
			run["error"] = &commands.Error{Code: "REMOTE_ERROR", Message: "deploy failed: web exited with code 1 (it looks for a Redis host the spec doesn't declare)",
				Hint: "add REDIS_URL to " + demoEnvFile + " (or remove the setting that needs it), then retry. The approval still holds; nothing is created twice.", RetryCommand: "paasout apply " + demoPlanFile}
		case screen == "deploy-done" || at > 6:
			run["status"], run["events"] = "ok", events(evs, -1)
			st["outcome"] = d.outcome(p)
		}
		st["run"] = run
	}
	if at >= 7 {
		st["verify"] = d.verify(p)
	}
	switch screen {
	case "cutover-run":
		st["oldStopped"], st["cutoverApproved"] = true, true
		evs := cutoverEvents(p)
		st["cutoverRun"] = map[string]any{"command": "cutover", "status": "running", "events": events(evs, len(evs)-2)}
	case "cutover":
		st["oldStopped"], st["cutoverApproved"] = true, true
		st["cutover"] = d.cutover(p)
		st["cutoverRun"] = map[string]any{"command": "cutover", "status": "ok", "events": events(cutoverEvents(p), -1)}
		if res, err := call(ctx, &commands.Env{Via: commands.ViaUI, Emit: func(commands.Event) {}}, "savings", map[string]any{"plan": d.planPath()}); err == nil {
			if m, ok := res.Data.(map[string]any); ok {
				st["share"] = m["share"]
			}
		}
	}
	return st, nil
}

// sizes are the Target step's size suggestions: the provider's sizes around the one the plan
// picked, with whether each fits.
func sizes(p *migrate.Plan) []map[string]any {
	list := demoHetzner
	if p.Target.Provider == "digitalocean" {
		list = demoDroplet
	}
	need := 0
	if p.Capacity != nil {
		need = p.Capacity.ThisAppMB + p.Capacity.OverheadMB
	}
	var out []map[string]any
	for _, s := range list[:3] {
		out = append(out, map[string]any{"slug": s.Slug, "memory_mb": s.MB, "vcpus": s.VCPUs, "disk_gb": s.DiskGB, "price_monthly_usd": s.USD,
			"fits": s.MB >= need, "suggested": s.Slug == p.Target.Size})
	}
	return out
}
