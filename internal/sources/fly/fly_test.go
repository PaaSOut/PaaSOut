package fly

import (
	"context"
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

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "..", "testdata", "fly"}, parts...)...)
}

// repoWith copies a fixture directory into a fresh git repository under apps/<fixture>.
func repoWith(t *testing.T, fixture string) string {
	t.Helper()
	root := t.TempDir()
	gittest.Init(t, root, "git@github.com:acme/platform.git", "main")
	dir := filepath.Join(root, "apps", fixture)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(testdata(fixture))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, _ := os.ReadFile(testdata(fixture, e.Name()))
		if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func loadToml(t *testing.T, fixture string) *model.App {
	t.Helper()
	app, err := tomlFile{}.Load(context.Background(), filepath.Join(repoWith(t, fixture), "fly.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestTomlContract(t *testing.T) {
	adaptertest.Source(t, tomlFile{}, filepath.Join(repoWith(t, "acme-api"), "fly.toml"))
}

func TestTomlProcesses(t *testing.T) {
	app := loadToml(t, "acme-api")
	if app.Name != "acme-api" || app.Region != "iad" || app.Source.Kind != Kind {
		t.Errorf("app: %q %q %q", app.Name, app.Region, app.Source.Kind)
	}
	var names []string
	for _, c := range app.Components {
		names = append(names, c.Name+":"+string(c.Kind))
	}
	if got := strings.Join(names, ","); got != "web:service,worker:worker,release:job" {
		t.Errorf("components: %s", got)
	}
	web, worker, rel := app.Component("web"), app.Component("worker"), app.Component("release")
	if web.HTTPPort != 3000 || web.Instances != 2 || web.MemoryMB != 1024 || web.CPUs != 1 || web.Command != "bin/rails server -b 0.0.0.0" {
		t.Errorf("web: %+v", web)
	}
	if hc := web.HealthCheck; hc == nil || hc.Path != "/up" || hc.PeriodSeconds != 30 || hc.TimeoutSeconds != 5 || hc.InitialDelaySeconds != 10 {
		t.Errorf("health: %+v", hc)
	}
	if worker.MemoryMB != 512 || worker.CPUs != 2 || worker.SizeSlug != "shared-cpu-2x" || worker.Command != "bundle exec sidekiq" {
		t.Errorf("worker: %+v", worker)
	}
	if rel.Trigger != model.TriggerPreDeploy || rel.Command != "bin/rails db:prepare" {
		t.Errorf("release: %+v", rel)
	}
	b := web.Build
	if b.Git == nil || b.Git.Repo != "acme/platform" || b.SourceDir != "apps/acme-api" || b.Dockerfile != "apps/acme-api/Dockerfile" {
		t.Errorf("build: %+v %+v", b, b.Git)
	}
	if len(web.Env) != 1 || web.Env[0].Key != "RUBY_VERSION" || web.Env[0].Scope != model.ScopeBuild {
		t.Errorf("build args: %+v", web.Env)
	}
	if len(app.Env) != 3 || !app.HasEnv("CACHE_URL") {
		t.Errorf("env: %+v", app.Env)
	}
	if v := web.Volumes; len(v) != 1 || v[0] != (model.Volume{Name: "acme_storage", Path: "/rails/storage"}) || len(worker.Volumes)+len(rel.Volumes) != 0 {
		t.Errorf("volumes: web %+v, worker %+v, release %+v", web.Volumes, worker.Volumes, rel.Volumes)
	}
	want := map[string]string{"auto_stop": "stop", "fly_private_hosts": "CACHE_URL"}
	for k, v := range want {
		if app.Extra[k] != v {
			t.Errorf("extra %s = %q, want %q", k, app.Extra[k], v)
		}
	}
	if strings.Join(app.Unmapped, ",") != "kill_signal,statics" {
		t.Errorf("unmapped: %v", app.Unmapped)
	}
}

func TestTomlImage(t *testing.T) {
	data, err := os.ReadFile(testdata("minimal", "fly.toml"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := ParseConfig(data, "fly.toml", nil) // a prebuilt image needs no repository
	if err != nil {
		t.Fatal(err)
	}
	c := app.Component(DefaultGroup)
	if c == nil || c.Kind != model.KindService || c.HTTPPort != 8080 || c.Build.Image == nil || c.Build.Image.String() != "ghcr.io/acme/hello:2.1" {
		t.Fatalf("app: %+v", app.Components)
	}
	if c.MemoryMB != 256 || app.Extra["auto_stop"] != "" || len(c.Volumes) != 0 {
		t.Errorf("defaults: %+v %v", c, app.Extra)
	}
	if _, err := ParseConfig([]byte("[build]\nimage='x'\n"), "fly.toml", nil); err == nil {
		t.Error("expected an error without an app name")
	}
	if _, err := ParseConfig([]byte("app = \"x\"\n"), "fly.toml", nil); err == nil || !strings.Contains(err.Error(), "origin remote") {
		t.Errorf("a source build needs a remote: %v", err)
	}
}

func TestMemory(t *testing.T) {
	for in, want := range map[any]int{"1gb": 1024, "512mb": 512, "2048": 2048, int64(768): 768, "0.5GB": 512, "bogus": 0} {
		if got := MemoryMB(in); got != want {
			t.Errorf("%v: %d", in, got)
		}
	}
}

// fakeAPI serves the documented Machines API responses from testdata/fly/api.
func fakeAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fly-test-token" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		file := ""
		switch {
		case r.URL.Path == "/v1/apps/acme-web/machines":
			file = "machines.json"
		case r.URL.Path == "/v1/apps/acme-web/secrets":
			file = "secrets.json"
		case r.URL.Path == "/v1/apps" && r.URL.Query().Get("org_slug") == "acme":
			file = "apps.json"
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"Could not find App"}`))
			return
		}
		data, err := os.ReadFile(testdata("api", file))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAPIContract(t *testing.T) {
	t.Setenv(TokenEnv, "fly-test-token")
	src := &APISource{BaseURL: fakeAPI(t).URL}
	adaptertest.Source(t, src, "fly:acme-web", "a1b2c3d4e5f6")
}

func TestAPIMachines(t *testing.T) {
	t.Setenv(TokenEnv, "fly-test-token")
	src := &APISource{BaseURL: fakeAPI(t).URL}
	app, err := src.Load(context.Background(), "fly:acme-web")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range app.Components {
		names = append(names, c.Name+":"+string(c.Kind))
	}
	if got := strings.Join(names, ","); got != "nightly:job,web:service,worker:worker" {
		t.Errorf("components (release-command Machine dropped): %s", got)
	}
	web := app.Component("web")
	if web.HTTPPort != 3000 || web.Instances != 2 || web.MemoryMB != 1024 || web.Command != "node server.js" {
		t.Errorf("web: %+v", web)
	}
	if web.Build.Image == nil || web.Build.Image.Registry != "registry.fly.io" || web.Build.Image.Digest == "" {
		t.Errorf("image: %+v", web.Build.Image)
	}
	if hc := web.HealthCheck; hc == nil || hc.Path != "/healthz" || hc.PeriodSeconds != 15 {
		t.Errorf("health: %+v", hc)
	}
	if w := app.Component("worker"); w.MemoryMB != 4096 || w.CPUs != 2 || w.Command != "node worker.js --queue 'default jobs'" {
		t.Errorf("worker: %+v", w)
	}
	if n := app.Component("nightly"); n.Trigger != model.TriggerSchedule || n.Schedule != "@daily" {
		t.Errorf("nightly: %+v", n)
	}
	if app.Region != "iad" || app.Extra["regions"] != "iad,lhr" || app.Extra["auto_stop"] != "stop" || len(web.Volumes) != 1 || web.Volumes[0] != (model.Volume{Name: "acme_data", Path: "/data"}) {
		t.Errorf("region/extra: %q %v", app.Region, app.Extra)
	}
	if app.Extra["fly_registry"] == "" || app.Extra["fly_private_hosts"] != "QUEUE_HOST" {
		t.Errorf("extra: %v", app.Extra)
	}
	if app.HasEnv("FLY_PROCESS_GROUP") || app.HasEnv("PRIMARY_REGION") {
		t.Error("Fly's own variables must not be copied")
	}
	if got := app.SecretNames(); strings.Join(got, ",") != "DATABASE_URL,SESSION_SECRET" {
		t.Errorf("secrets: %v", got)
	}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			t.Errorf("%s: Fly never returns secret values", e.Key)
		}
	}
}

func TestAPIErrors(t *testing.T) {
	srv := fakeAPI(t)
	t.Setenv(TokenEnv, "wrong")
	_, err := (&APISource{BaseURL: srv.URL}).Load(context.Background(), "fly:acme-web")
	if err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Errorf("401 must name %s: %v", TokenEnv, err)
	}
	t.Setenv(TokenEnv, "fly-test-token")
	if _, err := (&APISource{BaseURL: srv.URL}).Load(context.Background(), "fly:nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("404: %v", err)
	}
	t.Setenv(TokenEnv, "")
	if _, err := (&APISource{BaseURL: srv.URL}).Load(context.Background(), "fly:acme-web"); err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Errorf("missing token: %v", err)
	}
}

func TestAPIList(t *testing.T) {
	t.Setenv(TokenEnv, "fly-test-token")
	t.Setenv("FLY_ORG", "acme")
	apps, err := (&APISource{BaseURL: fakeAPI(t).URL}).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].Ref != "fly:acme-web" || !strings.Contains(apps[0].Detail, "5 machine(s)") {
		t.Errorf("apps: %+v", apps)
	}
}

func TestFlyTokenScheme(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"apps":[]}`))
	}))
	defer srv.Close()
	c := &Client{Token: "FlyV1 fm2_abc", BaseURL: srv.URL}
	if _, err := c.Apps(context.Background(), "personal"); err != nil || got != "FlyV1 fm2_abc" {
		t.Errorf("auth header %q, %v", got, err)
	}
}

// TestDeployable runs the compose runtime on both forms of a Fly app.
func TestDeployable(t *testing.T) {
	app := loadToml(t, "acme-api")
	b := adaptertest.Runtime(t, composert.Runtime{}, app)
	var yml, deploy string
	for _, f := range b.Files {
		switch f.Path {
		case "compose.yml":
			yml = string(f.Content)
		case "deploy.sh":
			deploy = string(f.Content)
		}
	}
	if !strings.Contains(yml, "bundle exec sidekiq") || !strings.Contains(deploy, "run --rm release") {
		t.Errorf("compose.yml / deploy.sh miss the worker or the release job:\n%s", yml)
	}
	t.Setenv(TokenEnv, "fly-test-token")
	live, err := (&APISource{BaseURL: fakeAPI(t).URL}).Load(context.Background(), "fly:acme-web")
	if err != nil {
		t.Fatal(err)
	}
	lb, err := composert.Runtime{}.Generate(live, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range lb.Files {
		if f.Path == "crontab" && strings.Contains(string(f.Content), "@daily") {
			found = true
		}
	}
	if !found {
		t.Error("the scheduled Machine isn't in the crontab")
	}
}
