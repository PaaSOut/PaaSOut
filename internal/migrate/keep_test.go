package migrate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"

	_ "github.com/hillelcoren/paasout/internal/runtimes/coolify"
	_ "github.com/hillelcoren/paasout/internal/runtimes/dokku"
	_ "github.com/hillelcoren/paasout/internal/runtimes/kamal"
)

const parts = "../../testdata/digitalocean/acme-parts.yaml"

const partsEnv = "DATABASE_URL=postgresql://shop:pw-one@pg.acme.example:25060/shop\nREPORTS_URL=mysql://reports:pw-two@mysql.acme.example:25060/reports\n" +
	"REDIS_URL=rediss://default:pw-three@redis.acme.example:25061\nSPACES_KEY=key\nSPACES_SECRET=pw-four\n"

func partsPlan(t *testing.T, in Inputs) *Built {
	t.Helper()
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	in.Source, in.Host = parts, "root@203.0.113.5"
	if in.EnvFile == "" {
		in.EnvFile = envFile(t, partsEnv)
	}
	b, err := BuildPlan(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func finding(fs []gotchas.Finding, rule string) *gotchas.Finding {
	for i := range fs {
		if fs[i].Rule == rule {
			return &fs[i]
		}
	}
	return nil
}

func placed(p *Plan, name string) Placement {
	for _, pl := range p.Placement {
		if pl.Name == name {
			return pl
		}
	}
	return Placement{}
}

// A kept component is out of the model before any runtime generates files: no runtime's files
// mention it, and the server isn't sized for it.
func TestKeptComponentAbsentFromEveryRuntime(t *testing.T) {
	for _, rt := range []string{"compose", "coolify", "dokploy", "kamal", "dokku"} {
		all := partsPlan(t, Inputs{Runtime: rt})
		found := false
		for _, f := range all.Bundle.Files {
			found = found || strings.Contains(string(f.Content), "ledger")
		}
		if !found {
			t.Fatalf("%s: the fixture's ledger isn't in the files even without --keep", rt)
		}
		b := partsPlan(t, Inputs{Runtime: rt, Keep: []string{"ledger"}})
		for _, f := range b.Bundle.Files {
			if strings.Contains(string(f.Content), "ledger") {
				t.Errorf("%s: %s mentions the kept component", rt, f.Path)
			}
		}
		if b.App.Component("ledger") != nil {
			t.Errorf("%s: the app that moves still has ledger", rt)
		}
		// ledger is a 2 GB service: it no longer counts towards the server's RAM.
		if b.Plan.Capacity.ThisAppMB != all.Plan.Capacity.ThisAppMB-2048 {
			t.Errorf("%s: this app %d MB, without --keep %d MB", rt, b.Plan.Capacity.ThisAppMB, all.Plan.Capacity.ThisAppMB)
		}
		if pl := placed(b.Plan, "ledger"); pl.Moves || !strings.Contains(pl.Detail, "stays on App Platform") {
			t.Errorf("%s: placement %+v", rt, pl)
		}
	}
}

// --databases move --keep reports copies every database but reports, which stays attached.
func TestMoveDatabasesKeepOne(t *testing.T) {
	b := partsPlan(t, Inputs{Databases: "move", Keep: []string{"reports"}})
	p := b.Plan
	var copied []string
	for _, c := range p.DataCopies {
		copied = append(copied, c.Database)
	}
	if strings.Join(copied, ",") != "db" { // cache (Redis) moves too, but starts empty
		t.Errorf("copies %v", copied)
	}
	if strings.Contains(actionIDs(p), "copy-data-reports") {
		t.Errorf("actions %s", actionIDs(p))
	}
	if _, ok := b.Bundle.DBEndpoints["reports"]; ok {
		t.Error("the runtime creates the kept database on the server")
	}
	if pl := placed(p, "cache"); !pl.Moves || pl.Detail != "moves to the server, starts empty" {
		t.Errorf("cache placement %+v", pl)
	}
	var reports model.Database
	for _, d := range b.App.Databases {
		if d.Name == "reports" {
			reports = d
		}
	}
	if !reports.Kept || reports.Moved || !reports.Managed {
		t.Errorf("reports %+v", reports)
	}
	if !contains(p.SecretKeys, "REPORTS_URL") || contains(p.SecretKeys, "DATABASE_URL") {
		t.Errorf("the kept database's connection must come from the env file, the moved one's not: %v", p.SecretKeys)
	}
	if pl := placed(p, "reports"); pl.Moves || pl.Detail != "stays where it is, attached (--keep)" {
		t.Errorf("reports placement %+v", pl)
	}
	if pl := placed(p, "db"); !pl.Moves || pl.Hint != "--keep db leaves it where it is" {
		t.Errorf("db placement %+v", pl)
	}
	if !strings.Contains(p.Text(), "database reports [mysql]: stays where it is, attached (--keep)") {
		t.Errorf("plan text:\n%s", p.Text())
	}
}

func TestKeepChangesPlanID(t *testing.T) {
	env := envFile(t, partsEnv)
	a := partsPlan(t, Inputs{EnvFile: env})
	b := partsPlan(t, Inputs{EnvFile: env, Keep: []string{"docs", "ledger"}})
	c := partsPlan(t, Inputs{EnvFile: env, Keep: []string{"ledger", "docs"}})
	d := partsPlan(t, Inputs{EnvFile: env, Keep: []string{"ledger,docs"}})
	if a.Plan.PlanID == b.Plan.PlanID {
		t.Error("--keep didn't change the plan id")
	}
	if b.Plan.PlanID != c.Plan.PlanID || b.Plan.PlanID != d.Plan.PlanID {
		t.Error("the order or form of --keep names changed the plan id")
	}
	// A kept attached database changes nothing apply does, but the plan still records it.
	e := partsPlan(t, Inputs{EnvFile: env, Keep: []string{"reports"}})
	if e.Plan.PlanID == a.Plan.PlanID {
		t.Error("--keep of a database didn't change the plan id")
	}
}

func TestKeepRefusals(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	for _, c := range []struct {
		source string
		keep   []string
		want   []string
	}{
		{parts, []string{"nope"}, []string{`"nope"`, "web, ledger, queue, docs", "db, reports, cache"}},
		{parts, []string{"web", "ledger", "queue", "docs"}, []string{"nothing left to move"}},
		{node, []string{"db"}, []string{"dev database", "no separate database to keep"}},
	} {
		_, err := BuildPlan(context.Background(), Inputs{Source: c.source, Host: "root@203.0.113.5", Keep: c.keep}, nil)
		e := commands.AsError(err)
		if err == nil || e.Code != "BAD_FLAG" {
			t.Errorf("%v: %v", c.keep, err)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(e.Message+" "+e.Hint, w) {
				t.Errorf("%v: %q lacks %q", c.keep, e.Message+" / "+e.Hint, w)
			}
		}
	}
}

func TestKeptComponentFindings(t *testing.T) {
	b := partsPlan(t, Inputs{Databases: "move", Keep: []string{"ledger", "docs"}})
	p := b.Plan
	shared := 0
	for _, g := range p.Gotchas {
		if g.Rule == "kept-shared-domain" {
			shared++
			if g.Severity != gotchas.Warning || !strings.Contains(g.Fix, "its own domain") {
				t.Errorf("%+v", g)
			}
		}
	}
	if shared != 2 {
		t.Errorf("%d shared-domain warnings, want ledger's and docs'", shared)
	}
	if g := finding(p.Gotchas, "kept-private-address"); g == nil || g.Severity != gotchas.Warning || !strings.Contains(g.Detail, "LEDGER_URL (${ledger.PRIVATE_URL})") {
		t.Errorf("private address: %+v", g)
	}
	if !contains(p.SecretKeys, "LEDGER_URL") || !contains(p.MissingSecrets, "LEDGER_URL") {
		t.Errorf("LEDGER_URL must be asked for: %v / %v", p.SecretKeys, p.MissingSecrets)
	}
	// docs stays on App Platform: ${docs.PUBLIC_URL} is its ondigitalocean.app URL.
	if g := finding(p.Gotchas, "kept-public-url"); g == nil || g.Severity != gotchas.Info || !strings.Contains(g.Detail, "DOCS_URL = https://acme-parts-x1y2z.ondigitalocean.app/docs") {
		t.Errorf("public url: %+v", g)
	}
	for _, e := range b.App.Component("web").Env {
		if e.Key == "DOCS_URL" && (e.Value != "https://acme-parts-x1y2z.ondigitalocean.app/docs" || len(e.Bindings) > 0) {
			t.Errorf("DOCS_URL %+v", e)
		}
	}
	// ledger keeps using db, which moves: a split brain after cutover.
	if g := finding(p.Gotchas, "kept-uses-moved-database"); g == nil || !strings.Contains(g.Detail, "ledger") || !strings.Contains(g.Fix, "--keep db") {
		t.Errorf("kept on moved database: %+v", g)
	}
	if g := finding(p.Gotchas, "kept-components"); g == nil || !strings.Contains(g.Detail, "ledger, docs stay on App Platform") {
		t.Errorf("kept components: %+v", g)
	}
	// The custom domain still moves (web answers on it).
	if strings.Join(b.Bundle.Manifest.Domains, ",") != "shop.acme.example" {
		t.Errorf("domains %v", b.Bundle.Manifest.Domains)
	}
	text := p.Text()
	for _, want := range []string{"ledger [service]: stays on App Platform (--keep)", "web [service]: moves to the server (--keep web leaves it on App Platform)"} {
		if !strings.Contains(text, want) {
			t.Errorf("plan text lacks %q:\n%s", want, text)
		}
	}
	// Secret values never reach the plan.
	for _, s := range []string{"pw-one", "pw-two", "pw-three", "pw-four"} {
		if strings.Contains(text, s) || strings.Contains(planJSON(t, p), s) {
			t.Errorf("plan shows %s", s)
		}
	}
}

func planJSON(t *testing.T, p *Plan) string {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func svc(name string, routes ...model.Route) model.Component {
	return model.Component{Name: name, Kind: model.KindService, HTTPPort: 8080, Routes: routes}
}

func keepSplit(t *testing.T, app *model.App, names ...string) *Kept {
	t.Helper()
	k, err := Keep(app, names)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// A kept component that owns a domain at / keeps that domain: it isn't moved (no DNS change
// at cutover), no shared-domain warning, and its URL is that domain.
func TestKeptComponentOwnsItsDomain(t *testing.T) {
	app := &model.App{Name: "acme", Source: model.Origin{Kind: "heroku"},
		Domains: []model.Domain{{Name: "shop.acme.example", Primary: true}, {Name: "admin.acme.example"}},
		Components: []model.Component{
			svc("web", model.Route{Path: "/", Domain: "shop.acme.example"}),
			svc("admin", model.Route{Path: "/", Domain: "admin.acme.example"}),
		},
		Env: []model.EnvVar{{Key: "ADMIN_URL", Value: "${admin.PUBLIC_URL}/login", Bindings: []string{"admin.PUBLIC_URL"}}},
	}
	k := keepSplit(t, app, "admin")
	if len(k.App.Domains) != 1 || k.App.Domains[0].Name != "shop.acme.example" {
		t.Errorf("domains that move: %+v", k.App.Domains)
	}
	if finding(k.Findings, "kept-shared-domain") != nil {
		t.Error("a kept component on its own domain shares nothing")
	}
	if v := k.App.Env[0]; v.Value != "https://admin.acme.example/login" || len(v.Bindings) != 0 {
		t.Errorf("ADMIN_URL %+v", v)
	}
	if app.Env[0].Value != "${admin.PUBLIC_URL}/login" || len(app.Components) != 2 {
		t.Error("the source app was changed")
	}
}

// With no routes anywhere, the first public service is the site. If that one stays, the others
// that move weren't public on the platform and must not become the site on the server.
func TestKeptDefaultSite(t *testing.T) {
	app := &model.App{Name: "acme", Source: model.Origin{Kind: "render"},
		Components: []model.Component{svc("site"), svc("api"), {Name: "jobs", Kind: model.KindWorker}}}
	k := keepSplit(t, app, "site")
	if !k.App.Component("api").Private {
		t.Error("api would become the site on the server")
	}
	// Keeping a service that isn't the site leaves the site alone.
	app2 := &model.App{Name: "acme", Source: model.Origin{Kind: "render"},
		Components: []model.Component{svc("site"), svc("api"), {Name: "jobs", Kind: model.KindWorker}}}
	if keepSplit(t, app2, "api").App.Component("site").Private {
		t.Error("the site was made private")
	}
}

// Moving variables that name a kept component by its private hostname, or use a public URL
// PaaSOut doesn't know, become values the user supplies.
func TestKeptReferencesAskForValues(t *testing.T) {
	for _, c := range []struct{ name, value string }{
		{"ledger", "http://ledger:3000/v1"}, {"ledger", "ledger.internal:3000"},
		{"acme-ledger", "acme-ledger.railway.internal"}, {"ledger", "ledger:3000"},
	} {
		app := &model.App{Name: "acme", Source: model.Origin{Kind: "railway"},
			Components: []model.Component{svc("web", model.Route{Path: "/"}), svc(c.name)},
			Env:        []model.EnvVar{{Key: "LEDGER", Value: c.value}, {Key: "OTHER", Value: "http://ledgers:3000"}}}
		k := keepSplit(t, app, c.name)
		if e := k.App.Env[0]; !e.Secret || e.Value != "" {
			t.Errorf("%s: %+v", c.value, e)
		}
		if e := k.App.Env[1]; e.Secret {
			t.Errorf("%s: another host was taken for the kept one: %+v", c.value, e)
		}
		if g := finding(k.Findings, "kept-private-address"); g == nil || strings.Contains(g.Detail, c.value) {
			t.Errorf("%s: finding %+v (must name the variable, not its value)", c.value, g)
		}
	}
	app := &model.App{Name: "acme", Source: model.Origin{Kind: "render"},
		Components: []model.Component{svc("web", model.Route{Path: "/"}), svc("docs", model.Route{Path: "/docs"})},
		Env:        []model.EnvVar{{Key: "DOCS_URL", Value: "${docs.PUBLIC_URL}", Bindings: []string{"docs.PUBLIC_URL"}}}}
	k := keepSplit(t, app, "docs")
	if g := finding(k.Findings, "kept-public-url"); g == nil || g.Severity != gotchas.Warning || !strings.Contains(g.Fix, "--env-file") {
		t.Errorf("unknown public URL: %+v", g)
	}
	if !k.App.Env[0].Secret {
		t.Error("DOCS_URL must come from the env file")
	}
}

// Without --keep, analyze still says where each part goes and how to change it.
func TestPlacementWithoutKeep(t *testing.T) {
	app, err := Load(context.Background(), laravel)
	if err != nil {
		t.Fatal(err)
	}
	r := Analyze(app, "", "compose", "", nil, nil, nil)
	if !strings.Contains(r.Text(), ": moves to the server (--keep web leaves it on App Platform)") {
		t.Errorf("analyze text:\n%s", r.Text())
	}
	if len(r.Placement) != len(app.Components) || !r.Placement[0].Moves {
		t.Errorf("placement %+v", r.Placement)
	}
	if PlatformTitle("heroku") != "Heroku" || PlatformTitle("") != "the old platform" {
		t.Error("platform titles")
	}
}

// A kept database isn't a kept component: its ${name.*} variables are a database that stays
// where it is (connection values from the env file), not a private address of a component.
func TestKeptDatabaseIsNotAPrivateComponent(t *testing.T) {
	b := partsPlan(t, Inputs{Databases: "move", Keep: []string{"docs", "reports"}})
	if g := finding(b.Plan.Gotchas, "kept-private-address"); g != nil && strings.Contains(g.Detail, "REPORTS_URL") {
		t.Errorf("the kept reports database is called a component's private address: %+v", g)
	}
	if len(b.Plan.MissingSecrets) != 0 {
		t.Errorf("REPORTS_URL is in the env file, nothing should be missing: %v", b.Plan.MissingSecrets)
	}
	for _, c := range b.Plan.DataCopies {
		if c.Database == "reports" {
			t.Errorf("the kept reports database is copied: %+v", c)
		}
	}
}
