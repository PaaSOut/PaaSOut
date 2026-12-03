package railway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	composert "github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo/gittest"
)

var secretValues = []string{"acme-session-s3cret", "acme-pg-pass-123", "acme-redis-pass-456", "acme-cleanup-token", "sk_test_acme_stripe"}

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "..", "testdata", "railway"}, parts...)...)
}

// fakeAPI answers the GraphQL queries PaaSOut sends with the fixture's documented responses,
// and refuses other tokens the way Railway does (200 with a "Not Authorized" error).
func fakeAPI(t *testing.T) *httptest.Server {
	t.Helper()
	raw, err := os.ReadFile(testdata("api", "acme-store.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	byID := func(key, id string) json.RawMessage {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(fx[key], &m)
		return m[id]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(400)
			return
		}
		if r.Header.Get("Authorization") != "Bearer rw-account" && r.Header.Get("Project-Access-Token") != "rw-project" {
			_, _ = w.Write([]byte(`{"errors":[{"message":"Not Authorized","extensions":{"code":"INTERNAL_SERVER_ERROR"}}],"data":null}`))
			return
		}
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			return
		}
		sid, _ := req.Variables["serviceId"].(string)
		var data json.RawMessage
		q := req.Query
		switch {
		case strings.HasPrefix(q, "query project("):
			if req.Variables["id"] != "prj-acme-0001" {
				_, _ = w.Write([]byte(`{"errors":[{"message":"Project not found","extensions":{"code":"INTERNAL_SERVER_ERROR"}}],"data":null}`))
				return
			}
			data = fx["project"]
		case strings.HasPrefix(q, "query instance("):
			data = byID("instances", sid)
		case strings.HasPrefix(q, "query variables("):
			if req.Variables["environmentId"] != "env-prod" {
				data = json.RawMessage(`{"variables":{}}`)
			} else if req.Variables["unrendered"] == true {
				data = byID("variables", sid)
			} else {
				data = byID("rendered", sid)
			}
		case strings.HasPrefix(q, "query domains("):
			data = byID("domains", sid)
		case strings.HasPrefix(q, "query triggers("):
			data = byID("triggers", sid)
			if data == nil {
				data = json.RawMessage(`{"deploymentTriggers":{"edges":[]}}`)
			}
		case strings.HasPrefix(q, "query volumes("):
			data = fx["volumes"]
		case strings.HasPrefix(q, "query { projectToken"):
			data = fx["projectToken"]
		case strings.HasPrefix(q, "query { projects"):
			data = fx["projects"]
		default:
			_, _ = w.Write([]byte(`{"errors":[{"message":"Cannot query field","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}]}`))
			return
		}
		if data == nil {
			data = json.RawMessage(`null`)
		}
		_, _ = w.Write([]byte(`{"data":` + string(data) + `}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func apiSource(t *testing.T) *APISource {
	t.Helper()
	t.Setenv(APITokenEnv, "rw-account")
	t.Setenv(ProjectTokenEnv, "")
	return &APISource{BaseURL: fakeAPI(t).URL}
}

func loadAPI(t *testing.T) *model.App {
	t.Helper()
	app, err := apiSource(t).Load(context.Background(), "railway:prj-acme-0001")
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestAPIContract(t *testing.T) {
	adaptertest.Source(t, apiSource(t), "railway:prj-acme-0001", secretValues...)
}

func TestAPIProject(t *testing.T) {
	app := loadAPI(t)
	if app.Name != "acme-store" || app.Source.ID != "prj-acme-0001" || app.Region != "us-east4-eqdc4a" || app.Extra["railway_environment"] != "production" {
		t.Errorf("app: %q %+v %q %v", app.Name, app.Source, app.Region, app.Extra)
	}
	var names []string
	for _, c := range app.Components {
		names = append(names, c.Name+":"+string(c.Kind))
	}
	if got := strings.Join(names, ","); got != "web:service,web-pre-deploy:job,api:service,worker:worker,cleanup:job" {
		t.Errorf("components: %s", got)
	}
	web := app.Component("web")
	if web.HTTPPort != 3000 || web.Instances != 2 || web.Command != "npm start" || web.Build.Command != "npm run build" || web.Build.Dockerfile != "" {
		t.Errorf("web: %+v", web)
	}
	if g := web.Build.Git; g == nil || g.Repo != "acme/store" || g.Branch != "release" || !g.DeployOnPush {
		t.Errorf("web git: %+v", g)
	}
	if web.HealthCheck == nil || web.HealthCheck.Path != "/health" {
		t.Errorf("health: %+v", web.HealthCheck)
	}
	if len(web.Routes) != 1 || web.Routes[0].Domain != "shop.acme.test" {
		t.Errorf("web routes (two public services): %+v", web.Routes)
	}
	if pre := app.Component("web-pre-deploy"); pre.Trigger != model.TriggerPreDeploy || pre.Command != "npm run migrate" {
		t.Errorf("pre-deploy: %+v", pre)
	}
	api := app.Component("api")
	if api.HTTPPort != 9000 || api.Build.SourceDir != "api" || api.Build.Dockerfile != "api/docker/api.Dockerfile" {
		t.Errorf("api: %+v", api.Build)
	}
	if w := app.Component("worker"); w.Build.Git.Branch != "main" || w.Build.Git.DeployOnPush {
		t.Errorf("worker without a trigger: %+v", w.Build.Git)
	}
	if c := app.Component("cleanup"); c.Trigger != model.TriggerSchedule || c.Schedule != "0 3 * * *" || c.Build.Image.String() != "ghcr.io/acme/cleanup:1.0" {
		t.Errorf("cleanup: %+v", c)
	}

	if len(app.Databases) != 2 {
		t.Fatalf("databases: %+v", app.Databases)
	}
	pg, redis := app.Databases[0], app.Databases[1]
	if pg.Name != "postgres" || pg.Engine != model.EnginePostgres || !pg.Managed || pg.Version != "16" || pg.DBName != "railway" || pg.DBUser != "postgres" {
		t.Errorf("postgres: %+v", pg)
	}
	if redis.Name != "redis" || redis.Engine != model.EngineRedis || redis.Version != "7.2" {
		t.Errorf("redis: %+v", redis)
	}
	if len(app.Domains) != 2 || app.Domains[0].Name != "shop.acme.test" || !app.Domains[0].Primary {
		t.Errorf("domains (railway.app ones dropped): %+v", app.Domains)
	}

	env := map[string]model.EnvVar{}
	for _, e := range web.Env {
		env[e.Key] = e
	}
	bound := map[string]string{
		"DATABASE_URL": "${postgres.DATABASE_URL}",
		"REDIS_URL":    "${redis.REDIS_URL}",
		"API_URL":      "http://${api.PRIVATE_DOMAIN}:9000",
		"PUBLIC_URL":   "https://${APP_DOMAIN}",
		"RELEASE":      "${_self.COMMIT_HASH}",
	}
	for k, v := range bound {
		if e := env[k]; e.Secret || e.Value != v || len(e.Bindings) == 0 {
			t.Errorf("%s: %+v, want binding %q", k, e, v)
		}
	}
	for _, k := range []string{"SESSION_SECRET", "NODE_ENV", "STRIPE_KEY", "DB_PUBLIC_URL", "LEGACY_HOST", "ENV_NAME"} {
		if e := env[k]; !e.Secret || !e.FromSource || e.Value != "" {
			t.Errorf("%s should be a secret read from Railway: %+v", k, e)
		}
	}
	for _, e := range api.Env {
		if e.Key == "DATABASE_URL" && e.Value != "postgresql://${postgres.USERNAME}:${postgres.PASSWORD}@${postgres.HOSTNAME}:5432/${postgres.DATABASE}" {
			t.Errorf("api DATABASE_URL: %q", e.Value)
		}
		if strings.HasPrefix(e.Key, "RAILWAY_") {
			t.Errorf("Railway setting %s kept as a variable", e.Key)
		}
	}
	if v := app.Component("web").Volumes; len(v) != 1 || v[0] != (model.Volume{Name: "uploads", Path: "/app/uploads"}) || len(api.Volumes) != 0 {
		t.Errorf("volumes: web %+v, api %+v", v, api.Volumes)
	}
	for k, want := range map[string]string{
		"railway_builder":          "RAILPACK,NIXPACKS",
		"railway_internal_hosts":   "LEGACY_HOST",
		"railway_platform_refs":    "ENV_NAME",
		"railway_conflicting_keys": "NODE_ENV",
		"app_sleeping":             "worker",
	} {
		if app.Extra[k] != want {
			t.Errorf("extra %s = %q, want %q", k, app.Extra[k], want)
		}
	}
}

func TestAPIEnvironmentAndErrors(t *testing.T) {
	src := apiSource(t)
	if _, err := src.Load(context.Background(), "railway:prj-acme-0001/nope"); err == nil || !strings.Contains(err.Error(), "staging, production") {
		t.Errorf("unknown environment: %v", err)
	}
	app, err := src.Load(context.Background(), "railway:prj-acme-0001/staging")
	if err != nil || app.Extra["railway_environment_id"] != "env-staging" {
		t.Errorf("staging by name: %v", err)
	}
	t.Setenv(APITokenEnv, "wrong")
	_, err = src.Load(context.Background(), "railway:prj-acme-0001")
	if err == nil || !strings.Contains(err.Error(), APITokenEnv) {
		t.Errorf("refused token must name %s: %v", APITokenEnv, err)
	}
	t.Setenv(APITokenEnv, "")
	t.Setenv(ProjectTokenEnv, "wrong")
	if _, err = src.Load(context.Background(), "railway:prj-acme-0001"); err == nil || !strings.Contains(err.Error(), ProjectTokenEnv) {
		t.Errorf("refused project token must name %s: %v", ProjectTokenEnv, err)
	}
	t.Setenv(ProjectTokenEnv, "")
	if _, err = src.Load(context.Background(), "railway:prj-acme-0001"); err == nil || !strings.Contains(err.Error(), APITokenEnv) {
		t.Errorf("missing token: %v", err)
	}
}

func TestProjectToken(t *testing.T) {
	srv := fakeAPI(t)
	t.Setenv(APITokenEnv, "")
	t.Setenv(ProjectTokenEnv, "rw-project")
	src := &APISource{BaseURL: srv.URL}
	if _, err := src.Load(context.Background(), "railway:prj-acme-0001"); err != nil {
		t.Fatal(err)
	}
	apps, err := src.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 1 || apps[0].Ref != "railway:prj-acme-0001" {
		t.Errorf("a project token lists its project: %+v", apps)
	}
}

func TestList(t *testing.T) {
	apps, err := apiSource(t).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].Name != "acme-store" || apps[0].Detail != "2 service(s): Postgres, web" {
		t.Errorf("apps: %+v", apps)
	}
}

func TestSecretValues(t *testing.T) {
	src := apiSource(t)
	app, err := src.Load(context.Background(), "railway:prj-acme-0001")
	if err != nil {
		t.Fatal(err)
	}
	vals, err := src.SecretValues(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"SESSION_SECRET": "acme-session-s3cret", "STRIPE_KEY": "sk_test_acme_stripe", "CLEANUP_TOKEN": "acme-cleanup-token", "NODE_ENV": "production"}
	for k, v := range want {
		if vals[k] != v {
			t.Errorf("%s: got %d bytes", k, len(vals[k]))
		}
	}
	for _, k := range []string{"DATABASE_URL", "API_URL", "REDIS_URL"} {
		if _, ok := vals[k]; ok {
			t.Errorf("%s is a binding, not read from Railway", k)
		}
	}
	// Every FromSource secret has a value.
	for _, e := range app.AllEnv() {
		if e.FromSource {
			if _, ok := vals[e.Key]; !ok {
				t.Errorf("no value read for %s", e.Key)
			}
		}
	}
}

func TestBindName(t *testing.T) {
	for in, want := range map[string]string{"Postgres": "postgres", "My API": "my-api", "web_2": "web-2"} {
		if got := bindName(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}

// ---- railway.json / railway.toml ----

func repoWith(t *testing.T, fixture string) string {
	t.Helper()
	root := t.TempDir()
	gittest.Init(t, root, "https://github.com/acme/store.git", "main")
	dir := filepath.Join(root, "services", "web")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(testdata(fixture))
	for _, e := range entries {
		data, _ := os.ReadFile(testdata(fixture, e.Name()))
		if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestConfigContract(t *testing.T) {
	adaptertest.Source(t, configFile{}, filepath.Join(repoWith(t, "config-toml"), "railway.toml"))
}

func TestConfigToml(t *testing.T) {
	app, err := configFile{}.Load(context.Background(), filepath.Join(repoWith(t, "config-toml"), "railway.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "web" || app.Source.Kind != Kind || len(app.Components) != 2 {
		t.Fatalf("app: %+v", app)
	}
	web := app.Components[0]
	if web.Kind != model.KindService || web.Command != "node server.js" || web.Instances != 3 || web.HealthCheck.Path != "/health" {
		t.Errorf("web (production override wins): %+v", web)
	}
	if web.Build.Git.Repo != "acme/store" || web.Build.SourceDir != "services/web" || web.Build.Dockerfile != "services/web/docker/web.Dockerfile" || !web.Build.Git.DeployOnPushUnknown {
		t.Errorf("build: %+v", web.Build)
	}
	if pre := app.Components[1]; pre.Trigger != model.TriggerPreDeploy || pre.Command != "npm run db:migrate && npm run cache:warm" {
		t.Errorf("pre-deploy: %+v", pre)
	}
}

func TestConfigJSON(t *testing.T) {
	app, err := configFile{}.Load(context.Background(), filepath.Join(repoWith(t, "config-json"), "railway.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := app.Components[0]
	if c.Name != "cron" || c.Kind != model.KindJob || c.Schedule != "*/15 * * * *" || c.Build.Command != "npm run build" || app.Extra["railway_builder"] != "RAILPACK" {
		t.Errorf("cron: %+v %v", c, app.Extra)
	}
	if _, err := ParseConfig([]byte(`{"build":{}}`), "railway.json", nil); err == nil || !strings.Contains(err.Error(), "origin remote") {
		t.Errorf("needs a remote: %v", err)
	}
	if _, err := ParseConfig([]byte(`{}`), "railway.json", nil); err == nil {
		t.Error("an empty config isn't a Railway config")
	}
}

// TestDeployable runs the compose runtime on the API app and on a config-file app.
func TestDeployable(t *testing.T) {
	app := loadAPI(t)
	b := adaptertest.Runtime(t, composert.Runtime{}, app)
	var yml, caddy string
	for _, f := range b.Files {
		switch f.Path {
		case "compose.yml":
			yml = string(f.Content)
		case "Caddyfile.tmpl":
			caddy = string(f.Content)
		}
	}
	for _, v := range secretValues {
		if strings.Contains(yml, v) {
			t.Error("a secret value reached compose.yml")
		}
	}
	if !strings.Contains(yml, `API_URL: "http://acme-store-api:9000"`) {
		t.Errorf("API_URL not resolved on the server:\n%s", yml)
	}
	if strings.Contains(yml, "image: postgres") {
		t.Error("a managed Railway database must stay at Railway, not run on the server")
	}
	if !strings.Contains(caddy, "shop.acme.test") || !strings.Contains(caddy, "api.acme.test") {
		t.Errorf("Caddyfile:\n%s", caddy)
	}
	keys := strings.Join(b.SecretKeys, ",")
	for _, k := range []string{"DATABASE_URL", "SESSION_SECRET"} {
		if !strings.Contains(keys, k) {
			t.Errorf("%s should be a secret key of the bundle: %s", k, keys)
		}
	}
	cfg, err := configFile{}.Load(context.Background(), filepath.Join(repoWith(t, "config-toml"), "railway.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (composert.Runtime{}).Generate(cfg, runtimes.Options{}); err != nil {
		t.Fatal(err)
	}
}
