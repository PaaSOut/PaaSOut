package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	composert "github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo/gittest"
)

var secretValues = []string{"acme-db-pass-123", "acme-session-s3cret", "mail-pass-456"}

// repoWith copies a fixture directory into a fresh git repository (origin on GitHub) and
// returns the copy's path.
func repoWith(t *testing.T, fixture string) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Init(t, dir, "git@github.com:acme/shop.git", "main")
	src := filepath.Join("..", "..", "..", "testdata", "compose", fixture)
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, fixture string) *model.App {
	t.Helper()
	dir := repoWith(t, fixture)
	app, err := sources.Load(context.Background(), dir) // through the registry: finds the file
	if err != nil {
		t.Fatal(err)
	}
	if app.Source.Kind != Kind {
		t.Fatalf("loaded by %s", app.Source.Kind)
	}
	return app
}

func TestContract(t *testing.T) {
	dir := repoWith(t, "acme-shop")
	adaptertest.Source(t, file{}, filepath.Join(dir, "compose.yaml"), secretValues...)
}

func TestShop(t *testing.T) {
	app := load(t, "acme-shop")
	if app.Name != "acme-shop" {
		t.Errorf("name %q", app.Name)
	}
	var names []string
	for _, c := range app.Components {
		names = append(names, c.Name+":"+string(c.Kind))
	}
	if got := strings.Join(names, ","); got != "web:service,api:worker,worker:worker,migrate:job" {
		t.Errorf("components in file order: %s", got)
	}
	web := app.Component("web")
	if web.HTTPPort != 3000 || web.Instances != 2 || web.MemoryMB != 512 || web.CPUs != 0.5 || web.Command != "npm run start" {
		t.Errorf("web: %+v", web)
	}
	if g := web.Build.Git; g == nil || g.Repo != "acme/shop" || g.Branch != "main" || g.URL != "https://github.com/acme/shop.git" {
		t.Errorf("git: %+v", g)
	}
	if web.Build.Dockerfile != "docker/Dockerfile" || web.Build.SourceDir != "" {
		t.Errorf("build: %+v", web.Build)
	}
	if api := app.Component("api"); api.Build.SourceDir != "api" || api.Build.Dockerfile != "api/Dockerfile" {
		t.Errorf("api build: %+v", api.Build)
	}
	if hc := web.HealthCheck; hc == nil || hc.Path != "/healthz" || hc.Port != 0 || hc.PeriodSeconds != 30 || hc.InitialDelaySeconds != 60 || hc.FailureThreshold != 3 {
		t.Errorf("health: %+v", hc)
	}
	if m := app.Component("migrate"); m.Trigger != model.TriggerPreDeploy {
		t.Errorf("migrate: %+v", m)
	}
	env := map[string]model.EnvVar{}
	for _, e := range web.Env {
		env[e.Key] = e
	}
	want := map[string]string{
		"DATABASE_URL": "${db.DATABASE_URL}",
		"REDIS_URL":    "${cache.REDIS_URL}",
		"API_URL":      "http://${api.PRIVATE_DOMAIN}:9000/v1",
		"DB_HOST":      "${db.HOSTNAME}",
		"DB_PASSWORD":  "${db.PASSWORD}",
		"LOG_LEVEL":    "info",
		"PRICE_NOTE":   "costs $$5",
	}
	for k, v := range want {
		if env[k].Value != v || env[k].Secret {
			t.Errorf("%s = %+v, want %q", k, env[k], v)
		}
	}
	for _, k := range []string{"SESSION_SECRET", "STRIPE_KEY", "MAILER_DSN", "SENTRY_DSN"} {
		if !env[k].Secret {
			t.Errorf("%s should be a secret: %+v", k, env[k])
		}
	}
	if e := env["NODE_ENV"]; e.Scope != model.ScopeBuild || e.Value != "production" {
		t.Errorf("build arg: %+v", e)
	}
	if len(app.Databases) != 2 {
		t.Fatalf("databases: %+v", app.Databases)
	}
	db, cache := app.Databases[0], app.Databases[1]
	if db.Name != "db" || db.Engine != model.EnginePostgres || db.Version != "16" || db.DBUser != "acme" || db.DBName != "acme" || db.Managed {
		t.Errorf("db: %+v", db)
	}
	if cache.Engine != model.EngineRedis || cache.Version != "7.2" {
		t.Errorf("cache: %+v", cache)
	}
	if len(app.Domains) != 2 || app.Domains[0].Name != "shop.acme.test" || !app.Domains[0].Primary {
		t.Errorf("domains: %+v", app.Domains)
	}
	if v := app.Component("web").Volumes; len(v) != 1 || v[0] != (model.Volume{Name: "uploads", Path: "/app/uploads"}) {
		t.Errorf("web volumes: %+v", v)
	}
	if app.Extra["database_volumes"] != "db" || app.Extra["env_files"] != ".env.production" || app.Extra["host_files"] != "" {
		t.Errorf("extra: %v", app.Extra)
	}
}

func TestVolumeOf(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string // name:path, "" when not a volume the service writes to
	}{
		{"uploads:/app/uploads", "uploads:/app/uploads"},
		{"./media:/srv/media:rw", "./media:/srv/media"},
		{"/var/lib/app", "app:/var/lib/app"},
		{"./nginx.conf:/etc/nginx/nginx.conf:ro", ""},
		{"/var/run/docker.sock:/var/run/docker.sock", ""},
		{map[string]any{"type": "bind", "source": "./data", "target": "/data"}, "./data:/data"},
		{map[string]any{"type": "volume", "source": "cache", "target": "/cache", "read_only": true}, ""},
		{map[string]any{"type": "tmpfs", "target": "/tmp"}, ""},
	} {
		v, ok := volumeOf(c.in)
		got := ""
		if ok {
			got = v.Name + ":" + v.Path
		}
		if got != c.want {
			t.Errorf("%v: %q, want %q", c.in, got, c.want)
		}
	}
}

func TestImagesOnly(t *testing.T) {
	// No build services: no git repository needed.
	p := filepath.Join("..", "..", "..", "testdata", "compose", "images-only", "docker-compose.yml")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	app, err := Parse(data, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "images-only" {
		t.Errorf("default name is the directory: %q", app.Name)
	}
	c := app.Component("app")
	if c.Kind != model.KindService || c.HTTPPort != 8000 || c.Build.Image == nil || c.Build.Image.Registry != "ghcr.io" || c.Build.Image.Repository != "acme/app" || c.Build.Image.Tag != "1.4.2" {
		t.Errorf("app: %+v %+v", c, c.Build.Image)
	}
	if len(app.Databases) != 2 || app.Databases[0].Engine != model.EngineMySQL || app.Databases[0].Version != "" || app.Databases[1].Engine != model.EngineMongo {
		t.Errorf("databases: %+v", app.Databases)
	}
	if app.Databases[0].DBUser != "app" || app.Extra["mariadb"] != "mariadb" {
		t.Errorf("mariadb: %+v %v", app.Databases[0], app.Extra)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Key] = e.Value
	}
	if env["MONGO_URL"] != "${mongo.DATABASE_URL}" || env["DB_HOST"] != "${mariadb.HOSTNAME}" || env["DB_USERNAME"] != "app" {
		t.Errorf("env: %v", env)
	}
}

// Abbreviated credential names (PASS, AUTH) are secrets, and a database password repeated in
// one binds to the database's.
func TestCredentialKeyAbbreviations(t *testing.T) {
	yml := `services:
  app:
    image: ghcr.io/acme/app:1
    ports: ["8000:8000"]
    environment:
      DB_PASS: acme-db-pass-123
      PGPASS: acme-db-pass-123
      SMTP_PASS: mail-pass-456
      BASIC_AUTH: "admin:acme-session-s3cret"
      PASSENGER_APP_ENV: production
      AUTHOR: acme
  db:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: acme-db-pass-123
`
	app, err := Parse([]byte(yml), filepath.Join(t.TempDir(), "compose.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]model.EnvVar{}
	for _, e := range app.Component("app").Env {
		env[e.Key] = e
	}
	for _, k := range []string{"DB_PASS", "PGPASS"} {
		if e := env[k]; e.Value != "${db.PASSWORD}" {
			t.Errorf("%s must bind to the database's password: %+v", k, e)
		}
	}
	for _, k := range []string{"SMTP_PASS", "BASIC_AUTH"} {
		if e := env[k]; !e.Secret || e.Value != "" {
			t.Errorf("%s must be a secret: %+v", k, e)
		}
	}
	for _, k := range []string{"PASSENGER_APP_ENV", "AUTHOR"} {
		if e := env[k]; e.Secret {
			t.Errorf("%s isn't a credential: %+v", k, e)
		}
	}
}

func TestBuildNeedsRemote(t *testing.T) {
	p := filepath.Join("..", "..", "..", "testdata", "compose", "acme-shop", "compose.yaml")
	data, _ := os.ReadFile(p)
	if _, err := Parse(data, p, nil); err == nil || !strings.Contains(err.Error(), "origin remote") {
		t.Errorf("expected a clear error, got %v", err)
	}
}

func TestRefusesGenerated(t *testing.T) {
	app := load(t, "acme-shop")
	b, err := composert.Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var generated []byte
	for _, f := range b.Files {
		if f.Path == "compose.yml" {
			generated = f.Content
		}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(p, generated, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (file{}).Load(context.Background(), p); err == nil || !strings.Contains(err.Error(), "generated by PaaSOut") {
		t.Errorf("expected a refusal, got %v", err)
	}
}

// TestDeployable runs the compose runtime on the loaded app.
func TestDeployable(t *testing.T) {
	app := load(t, "acme-shop")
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
	for _, want := range []string{
		`DATABASE_URL: "postgresql://acme:${PAASOUT_DB_DB_PASSWORD}@db:5432/acme"`,
		`API_URL: "http://acme-shop-api:9000/v1"`,
		`REDIS_URL: "redis://cache:6379"`,
		"image: postgres:16",
		"image: redis:7",
	} {
		if !strings.Contains(yml, want) {
			t.Errorf("compose.yml lacks %q\n%s", want, yml)
		}
	}
	for _, v := range secretValues {
		if strings.Contains(yml, v) || strings.Contains(deploy, v) {
			t.Error("a secret value reached the generated files")
		}
	}
	if !strings.Contains(deploy, "run --rm migrate") {
		t.Error("the migrate job isn't run before deploy")
	}
}
