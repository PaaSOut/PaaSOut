package ui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/datamove"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/pricing"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/state"
)

// Demo mode (`paasout ui --demo`) shows every screen with made-up data, for trying the UI and
// for screenshots. Analyze runs for real on an embedded example spec (it only reads a file);
// everything that would reach a provider or a server returns canned results built from the
// real result types, and the state directory is a temporary one. Nothing changes anywhere.

//go:embed demodata/app.yaml
var demoSpec []byte

const (
	demoSource   = "acme-shop/.do/app.yaml"
	demoApp      = "acme-shop"
	demoServer   = "apps-1"
	demoIP       = "203.0.113.24"
	demoPlanFile = "paasout-plan-acme-shop.json"
	demoEnvFile  = "acme-shop.env"
	demoCost     = 127.0
)

type demo struct {
	dir  string
	spec string
	s    *Server
	// step delays the canned progress events so the live log streams like a real run.
	step time.Duration
}

func newDemo(s *Server) (*demo, error) {
	dir, err := os.MkdirTemp("", "paasout-ui-demo-")
	if err != nil {
		return nil, err
	}
	d := &demo{dir: dir, s: s, step: 140 * time.Millisecond}
	d.spec = filepath.Join(dir, "app.yaml")
	if err := os.WriteFile(d.spec, demoSpec, 0o600); err != nil {
		return nil, err
	}
	// A throwaway state directory: approvals and the inventory never touch ~/.paasout.
	if err := os.Setenv("PAASOUT_HOME", filepath.Join(dir, "home")); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *demo) cleanup() { _ = os.RemoveAll(d.dir) }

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
func strs(m map[string]any, k string) []string {
	var out []string
	if list, ok := m[k].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// run answers one command the way the real one would, without touching anything.
func (d *demo) run(ctx context.Context, e *commands.Env, c *commands.Command, in any) (*commands.Result, error) {
	f := fields(in)
	switch c.Name {
	case "sources", "targets", "gotchas", "docs", "version", "commands", "schema":
		return c.Run(ctx, e, in)
	case "analyze":
		return d.analyze(ctx, e, f)
	case "sources apps":
		apps := []map[string]string{
			{"ref": "do:7f3a9c2e-acme-shop", "name": "acme-shop", "detail": "nyc, 4 components, 3 databases"},
			{"ref": "do:2b81d0aa-acme-blog", "name": "acme-blog", "detail": "nyc, 1 component"},
			{"ref": "do:c94e1f73-acme-status", "name": "acme-status", "detail": "ams, 1 static site"},
		}
		return &commands.Result{OK: true, Summary: "3 apps", Data: apps}, nil
	case "plan":
		p, err := d.plan(ctx, f)
		if err != nil {
			return nil, err
		}
		e.Progress("plan", "reading DigitalOcean server sizes")
		return &commands.Result{OK: true, Summary: p.Text() + "\nPlan written to " + demoPlanFile + ".",
			Data: map[string]any{"plan_file": demoPlanFile, "plan": p}}, nil
	case "approve":
		if boolean(f, "cutover") {
			_ = state.ApproveBound("plan_demo:cutover", "demo", "demo")
			return &commands.Result{OK: true, Summary: "Approved: cutover of acme-shop on apps-1 (" + demoIP + "): final copy of db (postgres) and reports (mysql) from acme-pg and acme-mysql, env file " + demoEnvFile + "."}, nil
		}
		p, _ := d.plan(ctx, map[string]any{})
		_ = state.Approve(p.PlanID, "demo")
		return &commands.Result{OK: true, Summary: fmt.Sprintf("Approved %s (%s to %s).", p.PlanID, demoApp, demoServer), Data: map[string]any{"plan_id": p.PlanID}}, nil
	case "apply":
		if err := d.play(ctx, e, applyEvents, len(applyEvents)); err != nil {
			return nil, err
		}
		o := d.outcome()
		return &commands.Result{OK: true, Summary: fmt.Sprintf("%s is running on %s (%s). Preview: %s", o.App, o.Server, o.Address, o.PreviewURL), Data: o}, nil
	case "verify":
		return &commands.Result{OK: true, Summary: "acme-shop on apps-1: 6 containers running, 2 checks passed.", Data: d.verify()}, nil
	case "cutover":
		if err := d.play(ctx, e, cutoverEvents, len(cutoverEvents)); err != nil {
			return nil, err
		}
		o := d.cutover()
		return &commands.Result{OK: true, Summary: o.Text(), Data: o}, nil
	case "savings":
		share := fmt.Sprintf("Moved %s off App Platform with PaaSOut: %s → %s a month. https://PaaSOut.com", demoApp, pricing.USD(demoCost), pricing.USD(48))
		return &commands.Result{OK: true, Summary: share, Data: map[string]any{"app": demoApp, "share": share}}, nil
	case "servers list":
		return &commands.Result{OK: true, Summary: "2 servers", Data: d.servers()}, nil
	case "servers inspect":
		return &commands.Result{OK: true, Summary: "inspected", Data: d.inspect(str(f, "name"))}, nil
	}
	return &commands.Result{OK: true, Summary: "Demo: " + c.Name + " didn't run (nothing changes in demo mode)."}, nil
}

// analyze runs the real analyze on the embedded spec.
func (d *demo) analyze(ctx context.Context, e *commands.Env, f map[string]any) (*commands.Result, error) {
	c, _ := commands.Get("analyze")
	in := c.NewInput()
	f["source"] = d.spec
	if v, _ := f["current_cost"].(float64); v == 0 {
		f["current_cost"] = demoCost
	}
	if str(f, "env_file") != "" {
		f["env_file"] = d.envFile()
	}
	data, _ := json.Marshal(f)
	if err := json.Unmarshal(data, in); err != nil {
		return nil, err
	}
	res, err := c.Run(ctx, e, in)
	if err != nil {
		return nil, err
	}
	if r, ok := res.Data.(*migrate.Report); ok {
		r.Source.Ref = demoSource
	}
	res.Summary = strings.ReplaceAll(res.Summary, d.spec, demoSource)
	res.Next = nil
	return res, nil
}

// envFile is a demo env file holding every secret (made-up values), so analyze reports none
// missing once the person has "chosen" one.
func (d *demo) envFile() string {
	p := filepath.Join(d.dir, "demo.env")
	_ = os.WriteFile(p, []byte("DATABASE_URL=postgres://shop:demo-pw-1@acme-pg.db.example:25060/shop\nREPORTS_URL=mysql://reports:demo-pw-2@acme-mysql.db.example:25060/reports\nREDIS_URL=rediss://default:demo-pw-3@acme-redis.db.example:25061\nSPACES_KEY=DEMOKEY0000\nSPACES_SECRET=demo-spaces-secret\n"), 0o600)
	return p
}

func (d *demo) report(ctx context.Context, keep []string, envFile bool) (*migrate.Report, error) {
	f := map[string]any{"keep": keep}
	if envFile {
		f["env_file"] = "x"
	}
	res, err := d.analyze(ctx, &commands.Env{Via: commands.ViaUI, Emit: func(commands.Event) {}}, f)
	if err != nil {
		return nil, err
	}
	return res.Data.(*migrate.Report), nil
}

// plan is a believable plan for the demo app: a new DigitalOcean droplet, Postgres and MySQL
// moved onto it, the Redis cluster kept where it is.
func (d *demo) plan(ctx context.Context, f map[string]any) (*migrate.Plan, error) {
	keep := strs(f, "keep")
	if len(f) == 0 {
		keep = []string{"cache"}
	}
	r, err := d.report(ctx, keep, true)
	if err != nil {
		return nil, err
	}
	move := str(f, "databases") == "move" || len(f) == 0
	var copies []migrate.DataCopy
	for i, pl := range r.Placement {
		if pl.Type == "database" && move && !slices.Contains(keep, pl.Name) {
			r.Placement[i].Moves = true
			r.Placement[i].Detail = "recreated on the server, data copied and checked table by table"
			r.Placement[i].Hint = "--keep " + pl.Name + " leaves it where it is"
			copies = append(copies, migrate.DataCopy{Database: pl.Name, Engine: model.Engine(pl.Kind), From: "acme-" + map[string]string{"postgres": "pg", "mysql": "mysql"}[pl.Kind] + ".db.example:25060"})
		}
	}
	server := str(f, "server")
	if server == "" {
		server = demoServer
	}
	p := &migrate.Plan{SchemaVersion: "1", PlanID: "plan_4c1e9a27d3b08f56", CreatedAt: time.Now().UTC(), App: demoApp,
		Source: r.Source, Runtime: "compose", Placement: r.Placement, SecretKeys: r.SecretKeys, Gotchas: r.Gotchas,
		Inputs:     migrate.Inputs{Source: demoSource, Runtime: "compose", Server: server, New: true, Provider: "digitalocean", EnvFile: demoEnvFile, Databases: "move", Keep: keep},
		Target:     migrate.Target{Server: server, New: true, Provider: "digitalocean", Region: "nyc1", Size: "s-4vcpu-8gb", MemoryMB: 8192, MonthlyUSD: 48, SSHUser: "root"},
		PreviewURL: "https://acme-shop.<new-server-ip>.sslip.io", DataCopies: copies,
		Capacity: &migrate.Capacity{ServerMB: 8192, ThisAppMB: 3584 + 1024*len(copies), OverheadMB: migrate.ServerOverheadMB, DiskFreeGB: 160}}
	p.Capacity.Fits = p.Capacity.ThisAppMB+p.Capacity.OverheadMB <= p.Capacity.ServerMB
	p.Savings = pricing.Compare(&pricing.Current{MonthlyUSD: demoCost, Basis: "your bill"}, 48, "DigitalOcean s-4vcpu-8gb")
	p.Actions = []migrate.Action{
		{ID: "ssh-key", Effect: commands.EffectCreate, Title: "Make sure your SSH key is on your DigitalOcean account", Detail: "~/.ssh/id_ed25519.pub (added only if it isn't there)"},
		{ID: "create-server", Effect: commands.EffectCostsMoney, Title: "Create DigitalOcean server " + server + ": s-4vcpu-8gb in nyc1, $48.00/month",
			Detail: "Ubuntu 24.04, 8192 MB RAM, 4 vCPU, 160 GB disk. First boot installs Docker, a firewall (ssh, 80, 443) and 2 GB swap, automatic security updates and key-only SSH."},
		{ID: "edge", Effect: commands.EffectCreate, Title: "Set up the server's shared edge: Caddy on ports 80/443 with automatic HTTPS", Detail: "Once per server; every app added later shares it."},
		{ID: "upload", Effect: commands.EffectCreate, Title: "Upload 11 files to /opt/paasout/apps/acme-shop", Detail: "compose.yml, Caddyfile, deploy.sh, and secrets.env with 5 values (never shown). Inspect them with `paasout export`."},
		{ID: "deploy", Effect: commands.EffectCreate, Title: "Build and start acme-shop", Detail: "web, ledger and queue from their images; docs built with Cloud Native Buildpacks; Postgres 16 and MySQL 8 on the server."},
	}
	for _, c := range copies {
		p.Actions = append(p.Actions, migrate.Action{ID: "copy-data-" + c.Database, Effect: commands.EffectCreate,
			Title:  fmt.Sprintf("Copy the data of %s (%s) onto the server", c.Database, c.From),
			Detail: "A test copy, then a row-count check of every table. The old app keeps running and writing to the old database; cutover makes the final copy when you switch."})
	}
	if len(copies) > 0 {
		p.Actions = append(p.Actions, migrate.Action{ID: "backups", Effect: commands.EffectCreate, Title: "Nightly backup of db and reports, keeps 7 days on the server",
			Detail: "A cron job dumps each database in its client image and keeps 7 days of gzipped dumps. Opt out with --skip backups."})
	}
	p.Actions = append(p.Actions, migrate.Action{ID: "deploy-on-push", Effect: commands.EffectCreate, Title: "Redeploy docs when acme/docs main changes",
		Detail: "A cron job asks the git host for the branch's head every minute and runs deploy.sh when it moves: no webhook, open port or new key."})
	for _, s := range strs(f, "skip") {
		p.Actions = slices.DeleteFunc(p.Actions, func(a migrate.Action) bool { return a.ID == s })
	}
	p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "dns", Severity: gotchas.Warning, Title: "Lower the DNS TTL before cutover",
		Detail: "shop.acme.example has a TTL of 3600 seconds, so the switch could take up to an hour to reach everyone.", Fix: "Set the TTL to 300 a day before cutover."})
	return p, nil
}

func (d *demo) planJSON() ([]byte, error) {
	p, err := d.plan(context.Background(), map[string]any{})
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(p, "", "  ")
}

func (d *demo) outcome() *migrate.Outcome {
	return &migrate.Outcome{App: demoApp, Server: demoServer, Host: "root@" + demoIP, Address: demoIP,
		PreviewURL: "https://acme-shop." + demoIP + ".sslip.io", Domains: []string{"shop.acme.example"}, AppDir: "/opt/paasout/apps/acme-shop",
		Data: []*datamove.Result{
			{Database: "db", Engine: "postgres", From: "acme-pg.db.example:25060", Tables: 14, Rows: 182340},
			{Database: "reports", Engine: "mysql", From: "acme-mysql.db.example:25060", Tables: 6, Rows: 48211},
		}}
}

func (d *demo) verify() map[string]any {
	base := "https://acme-shop." + demoIP + ".sslip.io"
	return map[string]any{"app": demoApp, "runtime": "compose", "server": demoServer, "address": demoIP,
		"containers": []string{"web running Up 4 minutes", "ledger running Up 4 minutes", "queue running Up 4 minutes", "docs running Up 3 minutes", "db running Up 5 minutes (healthy)", "reports running Up 5 minutes (healthy)"},
		"checks":     []map[string]any{{"url": base + "/", "status": 200, "ms": 142}, {"url": base + "/healthz", "status": 200, "ms": 38}, {"url": base + "/ledger/healthz", "status": 200, "ms": 41}},
		"dns":        []map[string]any{{"domain": "shop.acme.example", "addresses": []string{"198.51.100.7"}, "points_here": false}},
	}
}

func (d *demo) cutover() *migrate.CutoverOutcome {
	tables := func(names []string, rows []int64) map[string]int64 {
		m := map[string]int64{}
		for i, n := range names {
			m[n] = rows[i]
		}
		return m
	}
	db := tables([]string{"orders", "order_items", "customers", "products", "sessions", "audit_log"}, []int64{41208, 96115, 12877, 1840, 3410, 27527})
	rep := tables([]string{"daily_totals", "exports", "jobs"}, []int64{1095, 412, 46710})
	o := &migrate.CutoverOutcome{App: demoApp, Server: demoServer, Restarted: true,
		Data: []*datamove.Result{
			{Database: "db", Engine: "postgres", From: "acme-pg.db.example:25060", Tables: 14, Rows: 182977, Source: db, Target: db},
			{Database: "reports", Engine: "mysql", From: "acme-mysql.db.example:25060", Tables: 6, Rows: 48217, Source: rep, Target: rep},
		},
		DNS: []migrate.DNSRecord{
			{Domain: "shop.acme.example", Type: "A", Value: demoIP, Current: []string{"198.51.100.7"}, Previous: "CNAME acme-shop-x1y2z.ondigitalocean.app"},
			{Domain: "www.shop.acme.example", Type: "A", Value: demoIP, Current: []string{"198.51.100.7"}, Previous: "CNAME acme-shop-x1y2z.ondigitalocean.app"},
		},
		Savings: pricing.Compare(&pricing.Current{MonthlyUSD: demoCost, Basis: "your bill"}, 48, "DigitalOcean s-4vcpu-8gb"),
	}
	o.Rollback = "To roll back: take the old app out of maintenance and point DNS back to the old platform (shop.acme.example CNAME acme-shop-x1y2z.ondigitalocean.app; www.shop.acme.example CNAME acme-shop-x1y2z.ondigitalocean.app). Data written to the server's databases after cutover isn't in the old database: copy it back first if it matters (`paasout docs cutover` shows how)."
	return o
}

func (d *demo) servers() []state.Server {
	t := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	return []state.Server{
		{Name: demoServer, Host: "root@" + demoIP, Address: demoIP, Provider: "digitalocean", Region: "nyc1", Size: "s-4vcpu-8gb", MemoryMB: 8192, CreatedBy: "paasout", Apps: []string{"acme-blog", "acme-shop"}, AddedAt: t},
		{Name: "eu-1", Host: "root@198.51.100.40", Address: "198.51.100.40", Provider: "hetzner", Region: "fsn1", Size: "cx32", MemoryMB: 8192, CreatedBy: "paasout", Apps: []string{"acme-status"}, AddedAt: t},
		{Name: "office", Host: "deploy@192.0.2.15", Address: "192.0.2.15", Provider: "ssh", MemoryMB: 4096, AddedAt: t},
	}
}

func (d *demo) inspect(name string) map[string]any {
	apps := map[string][]runtimes.Manifest{
		demoServer: {{App: "acme-blog", MemoryMB: 768, Domains: []string{"blog.acme.example"}}, {App: "acme-shop", MemoryMB: 3584, Domains: []string{"shop.acme.example"}}},
		"eu-1":     {{App: "acme-status", MemoryMB: 256, Domains: []string{"status.acme.example"}}},
	}
	if name == "office" {
		return map[string]any{"os": "Debian GNU/Linux 12 (bookworm)", "arch": "x86_64", "memory_mb": 4096, "memory_available_mb": 2910, "disk_free_gb": 61,
			"docker": "27.5.1", "compose": "2.32.4"}
	}
	free := map[string]int{demoServer: 3420, "eu-1": 7260}[name]
	return map[string]any{"os": "Ubuntu 24.04.1 LTS", "arch": "x86_64", "memory_mb": 8192, "memory_available_mb": free, "disk_free_gb": 131,
		"docker": "28.0.1", "compose": "2.32.4", "apps": apps[name]}
}

type demoEvent struct {
	step, level, msg string
}

var applyEvents = []demoEvent{
	{"verify", "info", "recomputing plan_4c1e9a27d3b08f56: unchanged"},
	{"ssh-key", "info", "checking your SSH key on DigitalOcean"},
	{"ssh-key", "info", "key paasout-laptop is already on the account"},
	{"create-server", "info", "creating DigitalOcean server apps-1 (s-4vcpu-8gb, nyc1)"},
	{"create-server", "info", "server is up at " + demoIP + "; waiting for ssh and first-boot setup"},
	{"create-server", "output", "Docker 28.0.1 ready"},
	{"edge", "info", "setting up the shared edge (Caddy on 80/443)"},
	{"edge", "output", " Container paasout-edge-caddy-1  Started"},
	{"upload", "info", "uploading 11 files to /opt/paasout/apps/acme-shop"},
	{"deploy", "info", "pulling images and building docs"},
	{"deploy", "output", " web Pulled"},
	{"deploy", "output", " ledger Pulled"},
	{"deploy", "output", "===> DETECTING  heroku/nodejs 3.4.2"},
	{"deploy", "output", "===> BUILDING  npm ci && npm run build"},
	{"deploy", "output", "added 412 packages in 9s"},
	{"deploy", "output", "===> EXPORTING  acme-shop-docs:latest"},
	{"deploy", "output", " Container acme-shop-db-1  Healthy"},
	{"deploy", "output", " Container acme-shop-reports-1  Healthy"},
	{"deploy", "output", " Container acme-shop-web-1  Started"},
	{"deploy", "output", " Container acme-shop-ledger-1  Started"},
	{"deploy", "output", " Container acme-shop-queue-1  Started"},
	{"copy-data-db", "info", "copying db (postgres) from acme-pg.db.example:25060"},
	{"copy-data-db", "output", "pg_dump: 14 tables, 182340 rows"},
	{"copy-data-db", "info", "db: copied 14 tables, 182340 rows; every table's row count matches"},
	{"copy-data-reports", "info", "copying reports (mysql) from acme-mysql.db.example:25060"},
	{"copy-data-reports", "info", "reports: copied 6 tables, 48211 rows; every table's row count matches"},
	{"backups", "info", "nightly backup at 03:15, 7 days kept in /opt/paasout/backups/acme-shop"},
	{"deploy-on-push", "info", "watching acme/docs main every minute"},
	{"deploy", "info", "https://acme-shop." + demoIP + ".sslip.io/ answers 200"},
}

var cutoverEvents = []demoEvent{
	{"cutover", "info", "checking the approval: apps-1 (" + demoIP + "), db and reports, " + demoEnvFile},
	{"cutover", "info", "stopping acme-shop's writers on the server (web, ledger, queue)"},
	{"copy-data-db", "info", "final copy of db (postgres) from acme-pg.db.example:25060"},
	{"copy-data-db", "info", "db: copied 14 tables, 182977 rows; every table's row count matches"},
	{"copy-data-reports", "info", "final copy of reports (mysql) from acme-mysql.db.example:25060"},
	{"copy-data-reports", "info", "reports: copied 6 tables, 48217 rows; every table's row count matches"},
	{"cutover", "info", "restarted acme-shop on apps-1"},
}

// play emits the first n canned events, paced like a real run.
func (d *demo) play(ctx context.Context, e *commands.Env, evs []demoEvent, n int) error {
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
	t := time.Date(2026, 12, 3, 14, 2, 0, 0, time.UTC)
	var out []commands.Event
	for i, ev := range evs[:n] {
		out = append(out, commands.Event{Time: t.Add(time.Duration(i) * 1700 * time.Millisecond), Step: ev.step, Message: ev.msg, Level: ev.level})
	}
	return out
}

// state is the page's whole state at one screen, so every screen can be opened (and
// screenshotted) straight from its URL: /demo/<screen>.
func (d *demo) state(ctx context.Context, screen string) (map[string]any, error) {
	full, err := d.report(ctx, nil, false)
	if err != nil {
		return nil, err
	}
	kept, err := d.report(ctx, []string{"cache"}, true)
	if err != nil {
		return nil, err
	}
	p, err := d.plan(ctx, map[string]any{})
	if err != nil {
		return nil, err
	}
	st := map[string]any{
		"screen": screen,
		"source": map[string]any{"mode": "file", "ref": demoSource, "platform": "do"},
		"target": map[string]any{"mode": "new", "provider": "digitalocean", "region": "nyc1", "size": "s-4vcpu-8gb", "server": demoServer,
			"runtime": "compose", "databases": "move", "skip": []string{}, "current_cost": demoCost},
		"sizes": []map[string]any{
			{"slug": "s-2vcpu-4gb", "memory_mb": 4096, "vcpus": 2, "disk_gb": 80, "price_monthly_usd": 24, "fits": false},
			{"slug": "s-4vcpu-8gb", "memory_mb": 8192, "vcpus": 4, "disk_gb": 160, "price_monthly_usd": 48, "fits": true, "suggested": true},
			{"slug": "s-8vcpu-16gb", "memory_mb": 16384, "vcpus": 8, "disk_gb": 320, "price_monthly_usd": 96, "fits": true},
		},
		"servers":       d.servers(),
		"serverDetails": map[string]any{demoServer: d.inspect(demoServer), "eu-1": d.inspect("eu-1"), "office": d.inspect("office")},
	}
	steps := []string{"source", "analyze", "target", "secrets", "plan", "approve", "deploy", "preview", "cutover"}
	base := screen
	switch screen {
	case "deploy-error", "deploy-done":
		base = "deploy"
	case "cutover-approve":
		base = "cutover"
	case "source-platform":
		base = "source"
	case "secrets-ready":
		base = "secrets"
	case "servers":
		base = "plan"
	}
	at := slices.Index(steps, base)
	if at < 0 {
		return nil, fmt.Errorf("no demo screen %q", screen)
	}
	if screen == "source-platform" {
		st["source"] = map[string]any{"mode": "platform", "ref": "", "platform": "do", "tokenSet": true,
			"apps": []map[string]string{
				{"ref": "do:7f3a9c2e-acme-shop", "name": "acme-shop", "detail": "nyc, 4 components, 3 databases"},
				{"ref": "do:2b81d0aa-acme-blog", "name": "acme-blog", "detail": "nyc, 1 component"},
				{"ref": "do:c94e1f73-acme-status", "name": "acme-status", "detail": "ams, 1 static site"},
			}}
	}
	if screen == "servers" {
		st["panel"] = true
	}
	if at >= 1 {
		// The Redis cluster stays where it is; Postgres and MySQL move (--databases move --keep cache).
		st["keep"] = []string{"cache"}
		st["report"] = full
		st["missing"] = full.MissingSecrets
	}
	if screen == "secrets" {
		st["env"] = map[string]any{"mode": "new", "file": "", "keys": []string{}}
	}
	if at >= 4 || screen == "secrets-ready" {
		st["env"] = map[string]any{"mode": "existing", "file": demoEnvFile, "keys": kept.SecretKeys, "written": true}
		st["missing"] = []string{}
		st["report"] = kept
	}
	if at >= 4 {
		st["plan"], st["planFile"] = p, demoPlanFile
	}
	if at >= 6 {
		st["approved"] = true
		run := map[string]any{"command": "apply", "status": "running", "events": events(applyEvents, 20)}
		switch {
		case screen == "deploy-error":
			run["status"] = "error"
			run["events"] = append(events(applyEvents, 17), commands.Event{Time: time.Date(2026, 12, 3, 14, 2, 30, 0, time.UTC), Step: "deploy", Level: "output", Message: "ledger  | Error: connect ECONNREFUSED acme-pg.db.example:25060"})
			run["error"] = &commands.Error{Code: "REMOTE_ERROR", Message: "deploy failed: ledger exited with code 1 (it couldn't reach acme-pg.db.example:25060)",
				Hint: "the old database only accepts trusted sources: add " + demoIP + " to acme-pg's trusted sources in DigitalOcean, then retry. The approval still holds; nothing is created twice.", RetryCommand: "paasout apply " + demoPlanFile}
		case screen == "deploy-done" || at > 6:
			run["status"], run["events"] = "ok", events(applyEvents, len(applyEvents))
			st["outcome"] = d.outcome()
		}
		st["run"] = run
	}
	if at >= 7 {
		st["verify"] = d.verify()
	}
	if screen == "cutover" {
		st["cutoverApproved"] = true
		st["cutover"] = d.cutover()
		st["cutoverRun"] = map[string]any{"command": "cutover", "status": "ok", "events": events(cutoverEvents, len(cutoverEvents))}
		st["share"] = fmt.Sprintf("Moved %s off App Platform with PaaSOut: %s → %s a month. https://PaaSOut.com", demoApp, pricing.USD(demoCost), pricing.USD(48))
	}
	return st, nil
}
