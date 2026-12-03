package render

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/bindings"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/sources"
)

var apiSecrets = []string{"render-acme-fixture-pw", "render-acme-fixture-secret", "render-acme-fixture-mailer"}

// fakeRender serves the documented API responses in testdata/render/api.json.
func fakeRender(t *testing.T) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "render", "api.json"))
	if err != nil {
		t.Fatal(err)
	}
	var routes map[string]json.RawMessage
	if err := json.Unmarshal(data, &routes); err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Service json.RawMessage `json:"service"`
	}
	json.Unmarshal(routes["/services"], &list)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rnd_test" {
			w.WriteHeader(401)
			w.Write([]byte(`{"id":"unauthorized","message":"unauthorized"}`))
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/v1")
		if p == "/services" && r.URL.Query().Get("name") != "" {
			var out []json.RawMessage
			var items []json.RawMessage
			json.Unmarshal(routes["/services"], &items)
			for _, it := range items {
				var s struct {
					Service struct {
						Name string `json:"name"`
					} `json:"service"`
				}
				json.Unmarshal(it, &s)
				if s.Service.Name == r.URL.Query().Get("name") {
					out = append(out, it)
				}
			}
			b, _ := json.Marshal(out)
			w.Write(b)
			return
		}
		if body, ok := routes[p]; ok {
			w.Write(body)
			return
		}
		for _, it := range list {
			var s struct {
				ID string `json:"id"`
			}
			json.Unmarshal(it.Service, &s)
			if p == "/services/"+s.ID {
				w.Write(it.Service)
				return
			}
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"id":"not_found","message":"not found"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAPIContract(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "rnd_test")
	src := API{BaseURL: fakeRender(t).URL + "/v1"}
	app := adaptertest.Source(t, src, "render:srv-d0acmeweb001,acme-cleanup", apiSecrets...)
	if app.Name != "acme-web" || app.Source.Kind != Kind || app.Source.ID != "srv-d0acmeweb001,crn-d0acmecron01" || app.Region != "oregon" || app.Extra["live"] != "1" {
		t.Errorf("app: %q %+v %q", app.Name, app.Source, app.Region)
	}
	web := app.Component("acme-web")
	if web.Kind != model.KindService || web.HTTPPort != 8080 || web.MemoryMB != 2048 || web.Instances != 2 || web.Autoscale == nil || web.Autoscale.Max != 4 {
		t.Errorf("web: %+v", web)
	}
	if web.Build.Dockerfile != "Dockerfile" || web.Build.SourceDir != "" || web.Build.Git.Repo != "acme/web" || !web.Build.Git.DeployOnPush {
		t.Errorf("build: %+v %+v", web.Build, web.Build.Git)
	}
	if web.HealthCheck == nil || web.HealthCheck.Path != "/healthz" {
		t.Errorf("health: %+v", web.HealthCheck)
	}
	if pre := app.Component("acme-web-pre-deploy"); pre == nil || pre.Trigger != model.TriggerPreDeploy || pre.Command != "./bin/migrate" || pre.Build.Key() != web.Build.Key() {
		t.Errorf("pre-deploy: %+v", pre)
	}
	cron := app.Component("acme-cleanup")
	if cron.Kind != model.KindJob || cron.Trigger != model.TriggerSchedule || cron.Schedule != "*/15 * * * *" || cron.Build.Buildpack != "node" || cron.Build.SourceDir != "tasks" || cron.Command != "node cleanup.js" || cron.Build.Git.DeployOnPush {
		t.Errorf("cron: %+v %+v", cron, cron.Build)
	}
	// Service vars plus the linked env group's; every one a secret read at apply.
	var keys []string
	for _, e := range web.Env {
		keys = append(keys, e.Key)
		if !e.Secret || !e.FromSource {
			t.Errorf("%s must be a FromSource secret", e.Key)
		}
	}
	if strings.Join(keys, ",") != "DATABASE_URL,LOG_LEVEL,MAILER_KEY,SECRET_KEY" {
		t.Errorf("web env: %v", keys)
	}
	if len(app.Domains) != 2 || app.Domains[0].Name != "acme.example.com" || !app.Domains[0].Primary {
		t.Errorf("domains: %+v", app.Domains)
	}
	if v := web.Volumes; len(v) != 1 || v[0] != (model.Volume{Name: "uploads", Path: "/var/data", SizeGB: 10}) || app.Extra["previews"] != "1" {
		t.Errorf("extra: %v %+v", app.Extra, app.Components)
	}
	if _, err := (compose.Runtime{}).Generate(app, runtimes.Options{}); err != nil {
		t.Errorf("compose: %v", err)
	}
}

func TestAPIStaticSiteAndName(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "rnd_test")
	app, err := API{BaseURL: fakeRender(t).URL + "/v1"}.Load(context.Background(), "render:acme-www")
	if err != nil {
		t.Fatal(err)
	}
	s := app.Component("acme-www")
	if s.Kind != model.KindStaticSite || s.OutputDir != "public" || s.Build.Command != "npm run build" || s.Build.SourceDir != "site" {
		t.Errorf("static: %+v", s)
	}
	if app.Extra["suspended"] != "acme-www" {
		t.Errorf("suspended: %v", app.Extra)
	}
	if _, err := (API{BaseURL: fakeRender(t).URL + "/v1"}).Load(context.Background(), "render:acme-missing"); err == nil {
		t.Error("unknown name must fail")
	}
}

func TestSecretValues(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "rnd_test")
	src := API{BaseURL: fakeRender(t).URL + "/v1"}
	app, err := src.Load(context.Background(), "render:srv-d0acmeweb001,crn-d0acmecron01")
	if err != nil {
		t.Fatal(err)
	}
	var reader sources.SecretReader = src
	vals, err := reader.SecretValues(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 4 || vals["SECRET_KEY"] != "render-acme-fixture-secret" || vals["MAILER_KEY"] != "render-acme-fixture-mailer" {
		t.Errorf("values: %d keys", len(vals))
	}
	if vals["LOG_LEVEL"] != "debug" {
		t.Error("a service's own variable overrides its env group's")
	}
}

func TestList(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "rnd_test")
	apps, err := API{BaseURL: fakeRender(t).URL + "/v1"}.List(context.Background())
	if err != nil || len(apps) != 3 {
		t.Fatalf("list: %v %+v", err, apps)
	}
	if apps[0].Ref != "render:srv-d0acmeweb001" || !strings.Contains(apps[0].Detail, "web") || !strings.Contains(apps[2].Detail, "suspended") {
		t.Errorf("refs: %+v", apps)
	}
}

func TestTokenErrors(t *testing.T) {
	srv := fakeRender(t)
	t.Setenv("RENDER_API_KEY", "")
	if _, err := (API{BaseURL: srv.URL + "/v1"}).Load(context.Background(), "render:srv-d0acmeweb001"); err == nil || !strings.Contains(err.Error(), "RENDER_API_KEY") {
		t.Errorf("missing: %v", err)
	}
	t.Setenv("RENDER_API_KEY", "rnd_wrongkey")
	_, err := API{BaseURL: srv.URL + "/v1"}.Load(context.Background(), "render:srv-d0acmeweb001")
	if err == nil || !strings.Contains(err.Error(), "RENDER_API_KEY") || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "rnd_wrongkey") {
		t.Errorf("refused: %v", err)
	}
}

// copyBlueprint copies testdata/render/<name> outside this git repo, so its remote isn't read.
func copyBlueprint(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "render", name, "render.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), name)
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "render.yaml")
	os.WriteFile(p, data, 0o644)
	return p
}

func TestBlueprintContract(t *testing.T) {
	p := copyBlueprint(t, "acme-shop")
	app := adaptertest.Source(t, Blueprint{}, p)
	if app.Name != "acme-shop" || app.Region != "frankfurt" || app.Source.Kind != Kind {
		t.Errorf("app: %q %q %+v", app.Name, app.Region, app.Source)
	}
	shop := app.Component("shop")
	if shop.Build.Dockerfile != "app/docker/Dockerfile" || shop.Build.SourceDir != "app" || shop.Build.Git.Branch != "production" || shop.Instances != 2 || shop.MemoryMB != 2048 {
		t.Errorf("shop: %+v %+v", shop, shop.Build)
	}
	if pre := app.Component("shop-pre-deploy"); pre == nil || pre.Trigger != model.TriggerPreDeploy || pre.Command != "bin/rails db:migrate" {
		t.Errorf("pre-deploy: %+v", pre)
	}
	api := app.Component("api")
	if api.Kind != model.KindService || api.HTTPPort != 4000 || len(api.Routes) != 0 || api.Build.Buildpack != "node" || api.Build.Command != "npm ci && npm run build" || api.MemoryMB != 2048 {
		t.Errorf("private service: %+v", api)
	}
	if j := app.Component("jobs"); j.Kind != model.KindWorker || j.Autoscale == nil || j.Instances != 1 || j.MemoryMB != 512 {
		t.Errorf("worker: %+v", j)
	}
	if c := app.Component("nightly-report"); c.Trigger != model.TriggerSchedule || c.Schedule != "0 3 * * *" || c.TimeZone != "" {
		t.Errorf("cron: %+v", c)
	}
	if d := app.Component("docs"); d.Kind != model.KindStaticSite || d.OutputDir != "./dist" || d.Build.SourceDir != "docs" {
		t.Errorf("static: %+v", d)
	}
	env := map[string]model.EnvVar{}
	for _, e := range shop.Env {
		env[e.Key] = e
	}
	for k, want := range map[string]string{
		"DATABASE_URL": "${shop-db.DATABASE_URL}", "REDIS_URL": "${cache.REDIS_URL}",
		"API_HOSTPORT": "${api.PRIVATE_DOMAIN}:4000", "API_HOST": "${api.PRIVATE_DOMAIN}",
		"RAILS_ENV": "production", "LOG_LEVEL": "info",
	} {
		if env[k].Value != want || env[k].Secret {
			t.Errorf("%s = %+v, want %q", k, env[k], want)
		}
	}
	for _, k := range []string{"SECRET_KEY_BASE", "STRIPE_KEY", "SHARED_TOKEN", "SENTRY_DSN"} {
		if !env[k].Secret || env[k].FromSource {
			t.Errorf("%s must be a secret the user supplies: %+v", k, env[k])
		}
	}
	for _, b := range []string{"shop-db.DATABASE_URL", "cache.REDIS_URL", "api.PRIVATE_DOMAIN"} {
		if !bindings.Known(app, b) {
			t.Errorf("binding %s isn't one compose resolves", b)
		}
	}
	if len(app.Databases) != 2 || !app.Databases[0].Managed || app.Databases[0].Version != "16" || app.Databases[1].Name != "cache" || app.Databases[1].Managed {
		t.Errorf("databases: %+v", app.Databases)
	}
	if app.Extra["private_services"] != "api" || app.Extra["previews"] != "1" || app.Extra["render_postgres_private"] != "shop-db" {
		t.Errorf("extra: %v %+v", app.Extra, app.Components)
	}
	if strings.Join(app.Unmapped, ",") != "services.docs.headers" {
		t.Errorf("unmapped: %v", app.Unmapped)
	}

	b, err := (compose.Runtime{}).Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	var caddy, yml string
	for _, f := range b.Files {
		switch f.Path {
		case "Caddyfile.tmpl":
			caddy = string(f.Content)
		case "compose.yml":
			yml = string(f.Content)
		}
	}
	// docs.example.com serves the static site, not the catch-all web service.
	docs := caddy[strings.Index(caddy, "docs.example.com"):]
	if fs, rp := strings.Index(docs, "file_server"), strings.Index(docs, "reverse_proxy"); fs < 0 || (rp >= 0 && rp < fs) {
		t.Errorf("docs.example.com must hit the static site first:\n%s", caddy)
	}
	if strings.Contains(caddy, "acme-shop-api:") {
		t.Errorf("the private service must not be routed:\n%s", caddy)
	}
	if !strings.Contains(yml, `REDIS_URL: "redis://cache:6379"`) || !strings.Contains(yml, `API_HOSTPORT: "acme-shop-api:4000"`) {
		t.Errorf("bindings not resolved in compose.yml:\n%s", yml)
	}
}

func TestBlueprintRepoFromGit(t *testing.T) {
	p := copyBlueprint(t, "acme-blog")
	dir := filepath.Dir(p)
	os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/live\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("[remote \"origin\"]\n\turl = git@github.com:acme/blog.git\n"), 0o644)
	app := adaptertest.Source(t, Blueprint{}, p)
	b := app.Component("blog").Build
	if b.Git.URL != "https://github.com/acme/blog.git" || b.Git.Branch != "live" || b.Git.DeployOnPush || app.Extra["needs_repo"] != "" {
		t.Errorf("git: %+v %v", b.Git, app.Extra)
	}
	if v := app.Component("blog").Volumes; app.Extra["free_plan"] != "blog" || len(v) != 1 || v[0] != (model.Volume{Name: "uploads", Path: "/var/data", SizeGB: 5}) {
		t.Errorf("extra: %v %+v", app.Extra, app.Components)
	}
	if len(app.Component("blog").Routes) != 0 {
		t.Error("a single web service needs no routes")
	}
	if _, err := (compose.Runtime{}).Generate(app, runtimes.Options{}); err != nil {
		t.Errorf("compose: %v", err)
	}
}

// fakeGroups serves one worker and env groups over two pages (the linked one on the second);
// withCursor says whether the first page's items carry a cursor.
func fakeGroups(t *testing.T, withCursor bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/v1"); p {
		case "/services/srv-acmewrk":
			w.Write([]byte(`{"id":"srv-acmewrk","name":"acme-worker","type":"background_worker","imagePath":"docker.io/acme/worker:1","serviceDetails":{"runtime":"image"}}`))
		case "/services/srv-acmewrk/env-vars":
			w.Write([]byte(`[]`))
		case "/env-groups":
			if r.URL.Query().Get("cursor") == "" {
				var items []string
				for i := 0; i < 100; i++ {
					c := ""
					if withCursor {
						c = `,"cursor":"cur` + strconv.Itoa(i) + `"`
					}
					items = append(items, `{"id":"evg-other`+strconv.Itoa(i)+`","name":"other","serviceLinks":[]`+c+`}`)
				}
				w.Write([]byte("[" + strings.Join(items, ",") + "]"))
				return
			}
			if r.URL.Query().Get("cursor") != "cur99" {
				t.Errorf("cursor %q, want the last item's", r.URL.Query().Get("cursor"))
			}
			w.Write([]byte(`[{"id":"evg-linked","name":"shared","serviceLinks":[{"id":"srv-acmewrk","name":"acme-worker","type":"background_worker"}],"cursor":"cur100"}]`))
		case "/env-groups/evg-linked":
			w.Write([]byte(`{"id":"evg-linked","envVars":[{"key":"SHARED_TOKEN","value":"render-acme-fixture-secret"}]}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Env groups past the first page of 100 are read too, never silently dropped.
func TestEnvGroupsPaged(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "rnd_test")
	app, err := API{BaseURL: fakeGroups(t, true).URL + "/v1"}.Load(context.Background(), "render:srv-acmewrk")
	if err != nil {
		t.Fatal(err)
	}
	if env := app.Component("acme-worker").Env; len(env) != 1 || env[0].Key != "SHARED_TOKEN" {
		t.Errorf("the linked group on page 2 is missing: %+v", env)
	}
	if _, err := (API{BaseURL: fakeGroups(t, false).URL + "/v1"}).Load(context.Background(), "render:srv-acmewrk"); err == nil {
		t.Error("a full page without a cursor must be an error, not a silent truncation")
	}
}

// An app whose only HTTP services are private ones must not publish any of them: they're
// marked Private, which runtimes respect instead of making the first one the site.
func TestBlueprintOnlyPrivateServices(t *testing.T) {
	app, err := ParseBlueprint([]byte("services:\n  - type: pserv\n    name: api\n    runtime: node\n    startCommand: node a.js\n  - type: pserv\n    name: auth\n    runtime: node\n    startCommand: node b.js\n  - type: worker\n    name: jobs\n    runtime: node\n    startCommand: node c.js\n"), "render.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"api", "auth"} {
		c := app.Component(n)
		if c == nil || !c.Private || len(c.Routes) != 0 {
			t.Errorf("%s must be private and unrouted: %+v", n, c)
		}
	}
	if app.Component("jobs").Private {
		t.Error("a worker isn't a private service")
	}
	p := copyBlueprint(t, "acme-shop")
	shop := adaptertest.Source(t, Blueprint{}, p)
	if !shop.Component("api").Private || shop.Component("shop").Private {
		t.Errorf("only the pserv is private: api=%v shop=%v", shop.Component("api").Private, shop.Component("shop").Private)
	}
}

// A Render disk belongs to one service: two disks with the same name are two volumes.
func TestBlueprintDisksStayApart(t *testing.T) {
	disk := "    disk:\n      name: data\n      mountPath: /var/data\n"
	app, err := ParseBlueprint([]byte("services:\n  - type: web\n    name: acme-web\n    runtime: node\n    startCommand: node a.js\n"+disk+
		"  - type: worker\n    name: acme-worker\n    runtime: node\n    startCommand: node b.js\n"+disk), "render.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a, b := app.Component("acme-web").Volumes, app.Component("acme-worker").Volumes
	if len(a) != 1 || len(b) != 1 || a[0].Name != "data" || b[0].Name != "acme-worker-data" || b[0].Path != "/var/data" || b[0].SizeGB != 10 {
		t.Errorf("volumes: %+v %+v", a, b)
	}
}

func TestBlueprintMatch(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(content), 0o644)
		return p
	}
	proc := write("Procfile", "web: node server.js\n")
	if (Blueprint{}).Match(proc) {
		t.Error("a Procfile alone isn't a Blueprint")
	}
	write("render.yaml", "services:\n  - type: web\n    name: acme\n    runtime: node\n    startCommand: node server.js\n")
	if !(Blueprint{}).Match(proc) {
		t.Error("a Procfile next to render.yaml resolves to the Blueprint")
	}
	app, err := Blueprint{}.Load(context.Background(), proc)
	if err != nil || app.Component("acme") == nil || filepath.Base(app.Source.Ref) != "render.yaml" {
		t.Errorf("load via Procfile: %v %+v", err, app)
	}
	if !(Blueprint{}).Match(write("blueprint.yml", "services:\n- type: worker\n  name: x\n")) {
		t.Error("a Blueprint under another name matches on content")
	}
	if (Blueprint{}).Match(write("app.yaml", "name: acme\nservices:\n  - name: web\n")) {
		t.Error("an App Platform spec isn't a Blueprint")
	}
}

func TestPlan(t *testing.T) {
	for p, want := range map[string]int{"free": 512, "starter": 512, "standard": 2048, "pro_plus": 8192, "0.5c-512mb": 512, "2c-8g": 8192, "standard_legacy": 2048, "": 512} {
		if got, _, ok := Plan(p); !ok || got != want {
			t.Errorf("%s: %d", p, got)
		}
	}
}

func TestParseImage(t *testing.T) {
	for in, want := range map[string]string{
		"docker.io/library/nginx:1.27": "docker.io/library/nginx:1.27",
		"ghcr.io/acme/api@sha256:abc":  "ghcr.io/acme/api@sha256:abc",
		"acme/worker":                  "acme/worker:latest",
		"localhost:5000/acme/x:dev":    "localhost:5000/acme/x:dev",
	} {
		if got := ParseImage(in).String(); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
