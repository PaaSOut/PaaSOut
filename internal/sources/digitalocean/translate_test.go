package digitalocean

import (
	"github.com/hillelcoren/paasout/internal/adaptertest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
)

func load(t *testing.T, name string) *model.App {
	t.Helper()
	p := filepath.Join("..", "..", "..", "testdata", "digitalocean", name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	app, err := ParseSpec(data, p)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestLaravelMulti(t *testing.T) {
	app := load(t, "laravel-multi.yaml")
	if app.Name != "acme-shop" || app.Region != "nyc" {
		t.Fatalf("name/region: %q %q", app.Name, app.Region)
	}
	if got := len(app.Components); got != 4 {
		t.Fatalf("components: %d", got)
	}
	web := app.Component("web")
	if web.Kind != model.KindService || web.HTTPPort != 8080 || web.MemoryMB != 1024 || web.Instances != 1 {
		t.Errorf("web: %+v", web)
	}
	if web.HealthCheck == nil || web.HealthCheck.Path != "/up" {
		t.Errorf("health: %+v", web.HealthCheck)
	}
	if web.Build.Git.Repo != "acme/shop" || !web.Build.Git.DeployOnPush || web.Build.Dockerfile != ".do/Dockerfile" {
		t.Errorf("build: %+v %+v", web.Build, web.Build.Git)
	}
	if m := app.Component("migrate"); m.Kind != model.KindJob || m.Trigger != model.TriggerPreDeploy {
		t.Errorf("migrate: %+v", m)
	}
	if s := app.Component("scheduler"); s.MemoryMB != 512 || s.Command == "" {
		t.Errorf("scheduler: %+v", s)
	}
	// Secrets: names kept, values never.
	for _, e := range app.Env {
		if e.Secret && e.Value != "" {
			t.Errorf("secret %s kept a value", e.Key)
		}
	}
	if got := app.SecretNames(); len(got) != 4 {
		t.Errorf("secrets: %v", got)
	}
	if b := web.Env[0].Bindings; len(b) != 1 || b[0] != "_self.COMMIT_HASH" {
		t.Errorf("bindings: %v", b)
	}
	if len(app.Domains) != 1 || app.Domains[0].Name != "shop.example.com" || !app.Domains[0].Primary {
		t.Errorf("domains (DEFAULT must be dropped): %+v", app.Domains)
	}
	if app.Extra["alerts"] == "" {
		t.Error("alerts not noted")
	}
	if app.TotalMemoryMB() != 2560 {
		t.Errorf("memory: %d", app.TotalMemoryMB())
	}
}

func TestNodeBuildpack(t *testing.T) {
	app := load(t, "node-buildpack.yaml")
	api := app.Component("api")
	if api.Build.Dockerfile != "" || api.Build.Buildpack != "node-js" || api.Build.SourceDir != "api" || api.Instances != 2 {
		t.Errorf("api: %+v", api)
	}
	if len(api.Routes) != 1 || api.Routes[0].Path != "/api" || api.Routes[0].PreservePathPrefix {
		t.Errorf("routes: %+v", api.Routes)
	}
	if j := app.Component("nightly-cleanup"); j.Trigger != model.TriggerSchedule || j.Schedule != "0 3 * * *" {
		t.Errorf("cron job: %+v", j)
	}
	if s := app.Component("frontend"); s.Kind != model.KindStaticSite || s.OutputDir != "dist" || s.CatchAll != "index.html" {
		t.Errorf("static: %+v", s)
	}
	if len(app.Databases) != 1 || app.Databases[0].Engine != model.EnginePostgres || app.Databases[0].Managed {
		t.Errorf("db: %+v", app.Databases)
	}
	if len(app.Unmapped) != 1 || app.Unmapped[0] != "some_future_setting" {
		t.Errorf("unmapped: %v", app.Unmapped)
	}
}

func TestSize(t *testing.T) {
	for slug, want := range map[string]int{"apps-s-1vcpu-0.5gb": 512, "apps-d-2vcpu-8gb": 8192, "basic-xs": 1024, "": 512} {
		if got, _, ok := Size(slug); !ok || got != want {
			t.Errorf("%s: %d", slug, got)
		}
	}
}

func TestRejectsNonSpec(t *testing.T) {
	if _, err := ParseSpec([]byte("foo: bar\n"), "x.yaml"); err == nil {
		t.Error("expected an error")
	}
}

// TestRealSpecs parses real App Platform specs listed in PAASOUT_REAL_SPECS (colon-separated
// paths), so private specs can be checked locally without committing them.
func TestRealSpecs(t *testing.T) {
	list := os.Getenv("PAASOUT_REAL_SPECS")
	if list == "" {
		t.Skip("set PAASOUT_REAL_SPECS to check real specs")
	}
	for _, p := range filepath.SplitList(list) {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		app, err := ParseSpec(data, p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if len(app.Components) == 0 {
			t.Errorf("%s: no components", p)
		}
		t.Logf("%s: %d components, %d MB, unmapped %v", p, len(app.Components), app.TotalMemoryMB(), app.Unmapped)
	}
}

func TestContract(t *testing.T) {
	adaptertest.Source(t, specFile{}, filepath.Join("..", "..", "..", "testdata", "digitalocean", "laravel-multi.yaml"), "EV[1:abc:def]")
}

// App Platform's default env scope is RUN_AND_BUILD_TIME: an unscoped variable (secret or not)
// reaches the build too.
func TestEnvScopeDefault(t *testing.T) {
	app, err := ParseSpec([]byte("name: acme\nservices:\n- name: web\n  image: {registry_type: DOCKER_HUB, repository: nginx}\n  envs:\n  - {key: PLAIN, value: x}\n  - {key: TOKEN, type: SECRET, value: 'EV[1:abc]'}\n  - {key: RUN, value: y, scope: RUN_TIME}\n  - {key: BUILD, value: z, scope: BUILD_TIME}\n  - {key: BOTH, value: w, scope: RUN_AND_BUILD_TIME}\n"), "app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]model.EnvScope{"PLAIN": model.ScopeBoth, "TOKEN": model.ScopeBoth, "RUN": model.ScopeRuntime, "BUILD": model.ScopeBuild, "BOTH": model.ScopeBoth}
	for _, e := range app.Component("web").Env {
		if e.Scope != want[e.Key] {
			t.Errorf("%s: scope %q, want %q", e.Key, e.Scope, want[e.Key])
		}
	}
}
