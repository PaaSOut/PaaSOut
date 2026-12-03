package compose

import (
	"github.com/hillelcoren/paasout/internal/adaptertest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

func generate(t *testing.T, fixture string) *runtimes.Bundle {
	t.Helper()
	p := filepath.Join("..", "..", "..", "testdata", "digitalocean", fixture)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	app, err := digitalocean.ParseSpec(data, p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func file(t *testing.T, b *runtimes.Bundle, path string) string {
	t.Helper()
	for _, f := range b.Files {
		if f.Path == path {
			return string(f.Content)
		}
	}
	t.Fatalf("no %s", path)
	return ""
}

func TestLaravel(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	if b.Dir != "/opt/paasout/apps/acme-shop" {
		t.Errorf("dir %s", b.Dir)
	}
	c := file(t, b, "compose.yml")
	for _, want := range []string{
		`PRICE_NOTE: "costs $$5 a month"`,     // literal $ escaped for compose
		`APP_BUILD: "${PAASOUT_COMMIT}"`,      // ${_self.COMMIT_HASH}
		"profiles:\n      - jobs",             // the migrate job
		"aliases:\n          - acme-shop-web", // reachable by the edge
		"mem_limit: 512m",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("compose.yml lacks %q", want)
		}
	}
	if strings.Contains(c, "APP_KEY") {
		t.Error("a secret leaked into compose.yml")
	}
	// One image for the four components that share a build.
	if n := strings.Count(file(t, b, "deploy.sh"), "docker build "); n != 1 {
		t.Errorf("%d builds, want 1", n)
	}
	d := file(t, b, "deploy.sh")
	if strings.Index(d, "run --rm migrate") > strings.Index(d, "up -d --remove-orphans") {
		t.Error("the pre-deploy job must run before the containers start")
	}
	caddy := file(t, b, "Caddyfile.tmpl")
	if !strings.Contains(caddy, "shop.example.com, acme-shop.__PAASOUT_SERVER_IP__.sslip.io {") || !strings.Contains(caddy, "health_uri /up") {
		t.Errorf("Caddyfile:\n%s", caddy)
	}
	if len(b.SecretKeys) != 4 || b.Manifest.MemoryMB != 2560 || b.Manifest.Health != "/up" {
		t.Errorf("secrets %v manifest %+v", b.SecretKeys, b.Manifest)
	}
	if file(t, b, "extras/github-actions-deploy.yml") == "" {
		t.Error("no deploy-on-push workflow")
	}
}

func TestNode(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	c := file(t, b, "compose.yml")
	for _, want := range []string{
		`DATABASE_URL: "postgresql://app:${PAASOUT_DB_DB_PASSWORD}@db:5432/app"`,
		"image: postgres:16",
		"entrypoint:\n      - launcher", // buildpack images run commands through the CNB launcher
		"replicas: 2",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("compose.yml lacks %q", want)
		}
	}
	if strings.Contains(c, "MYSTERY") {
		t.Error("an unresolvable binding must come from secrets.env, not compose.yml")
	}
	found := false
	for _, k := range b.SecretKeys {
		found = found || k == "MYSTERY"
	}
	if !found {
		t.Errorf("MYSTERY not required: %v", b.SecretKeys)
	}
	caddy := file(t, b, "Caddyfile.tmpl")
	if strings.Index(caddy, "/api") > strings.Index(caddy, "handle {") || !strings.Contains(caddy, "uri strip_prefix /api") {
		t.Errorf("routes out of order or prefix kept:\n%s", caddy)
	}
	if !strings.Contains(file(t, b, "crontab"), "0 3 * * * root cd /opt/paasout/apps/notes && docker compose run --rm nightly-cleanup") {
		t.Error("cron entry missing")
	}
	d := file(t, b, "deploy.sh")
	if !strings.Contains(d, "gen PAASOUT_DB_DB_PASSWORD") || !strings.Contains(d, `--env 'SENTRY_RELEASE='"$GC"''`) {
		t.Errorf("deploy.sh:\n%s", d)
	}
}

func TestSlug(t *testing.T) {
	if got := Slug("My App_2!"); got != "my-app-2" {
		t.Errorf("%q", got)
	}
	if _, err := (Runtime{}).Generate(&model.App{}, runtimes.Options{}); err == nil {
		t.Error("nameless app must fail")
	}
}

// TestValidWithDocker checks the generated files with the real tools, when Docker is around.
func TestValidWithDocker(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil || exec.Command("docker", "info").Run() != nil || testing.Short() {
		t.Skip("docker not available")
	}
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		b := generate(t, fx)
		dir := t.TempDir()
		for _, f := range b.Files {
			p := filepath.Join(dir, f.Path)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, f.Content, 0o644)
		}
		_ = os.WriteFile(filepath.Join(dir, "secrets.env"), nil, 0o600)
		_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("PAASOUT_TAG=x\nPAASOUT_COMMIT=y\nPAASOUT_PREVIEW_URL=z\nPAASOUT_PREVIEW_DOMAIN=w\nPAASOUT_DB_DB_PASSWORD=p\n"), 0o600)
		cmd := exec.Command("docker", "compose", "config", "-q")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: compose config: %v\n%s", fx, err, out)
		}
		caddy := strings.ReplaceAll(file(t, b, "Caddyfile.tmpl"), IPPlaceholder, "203.0.113.9")
		_ = os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(caddy), 0o644)
		cmd = exec.Command("docker", "run", "--rm", "-v", filepath.Join(dir, "Caddyfile")+":/etc/caddy/Caddyfile:ro", "caddy:2",
			"caddy", "adapt", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: caddy adapt: %v\n%s", fx, err, out)
		}
		cmd = exec.Command("bash", "-n", filepath.Join(dir, "deploy.sh"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: deploy.sh syntax: %v\n%s", fx, err, out)
		}
	}
}

func TestIngressHostsAndBindings(t *testing.T) {
	b := generate(t, "ingress-hosts.yaml")
	caddy := file(t, b, "Caddyfile.tmpl")
	// admin.portal.example only reaches admin; every host reaches web.
	adminBlock := caddy[strings.Index(caddy, "admin.portal.example {"):]
	adminBlock = adminBlock[:strings.Index(adminBlock, "\n}\n")]
	if !strings.Contains(adminBlock, "portal--admin:8000") {
		t.Errorf("admin host doesn't route to admin:\n%s", caddy)
	}
	preview := caddy[strings.Index(caddy, "portal."+IPPlaceholder+".sslip.io {"):]
	if strings.Contains(preview, "portal--admin") || !strings.Contains(preview, "portal--web:3000") {
		t.Errorf("preview host routes wrongly:\n%s", caddy)
	}
	c := file(t, b, "compose.yml")
	if !strings.Contains(c, `API_URL: "http://portal-web:3000"`) {
		t.Error("PRIVATE_URL not resolved")
	}
	// The worker must be able to resolve portal-web: the alias is on the app's own network too.
	mailer := c[strings.Index(c, "  mailer:"):]
	if !strings.Contains(mailer[:strings.Index(mailer, "logging:")], "- portal-mailer") || !strings.Contains(c, "default:\n        aliases:\n          - portal-web") {
		t.Errorf("aliases missing on the default network:\n%s", c)
	}
	if !strings.Contains(c, `SESSION_DOMAIN: "${PAASOUT_PREVIEW_DOMAIN}"`) {
		t.Error("APP_DOMAIN must be a hostname on the preview")
	}
	d := file(t, b, "deploy.sh")
	if !strings.Contains(d, `( export 'DATABASE_URL=mysql://app:'"$PAASOUT_DB_DB_PASSWORD"'@db:3306/app'`) || !strings.Contains(d, "--build-arg DATABASE_URL ") {
		t.Errorf("build-time db binding not expanded:\n%s", d)
	}
	if !strings.Contains(d, "docker login 'registry.digitalocean.com'") {
		t.Error("no registry login for DOCR")
	}
}

func TestDeployScriptSafety(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		d := file(t, generate(t, fx), "deploy.sh")
		if strings.Contains(d, "set-url") || strings.Contains(d, "x-access-token:${") {
			t.Errorf("%s: a git token could be written to disk", fx)
		}
		up := strings.Index(d, "up -d --remove-orphans")
		if env := strings.Index(d, "} > .env"); env < up {
			t.Errorf("%s: .env (the current release) is written before the new containers started", fx)
		}
		if cur := strings.Index(d, ":current\n"); cur >= 0 && cur < up {
			t.Errorf("%s: an image is tagged current before the deploy succeeded", fx)
		}
	}
	d := file(t, generate(t, "node-buildpack.yaml"), "deploy.sh")
	if !strings.Contains(d, "--exclude=.git") || strings.Contains(d, "cp -a") {
		t.Error("static sites must be copied without .git")
	}
	if !strings.Contains(file(t, generate(t, "node-buildpack.yaml"), "Caddyfile.tmpl"), "\thandle_errors {") {
		t.Error("error document not served")
	}
}

func TestContract(t *testing.T) {
	p := filepath.Join("..", "..", "..", "testdata", "digitalocean", "laravel-multi.yaml")
	data, _ := os.ReadFile(p)
	app, err := digitalocean.ParseSpec(data, p)
	if err != nil {
		t.Fatal(err)
	}
	adaptertest.Runtime(t, Runtime{}, app)
}

func TestHostRouteReplacesCatchAll(t *testing.T) {
	app := &model.App{Name: "multi", Domains: []model.Domain{{Name: "api.example.test"}}, Components: []model.Component{
		{Name: "api", Kind: model.KindService, HTTPPort: 4000, Build: model.Build{Image: &model.ImageRef{Repository: "api"}}, Routes: []model.Route{{Path: "/", Domain: "api.example.test"}}},
		{Name: "web", Kind: model.KindService, HTTPPort: 3000, Build: model.Build{Image: &model.ImageRef{Repository: "web"}}, Routes: []model.Route{{Path: "/"}}},
	}}
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	caddy := file(t, b, "Caddyfile.tmpl")
	api := caddy[strings.Index(caddy, "api.example.test {"):]
	api = api[:strings.Index(api, "\n}\n")]
	if strings.Contains(api, "multi--web") || strings.Count(api, "handle {") != 1 {
		t.Errorf("the api host must only reach api:\n%s", caddy)
	}
}

func TestVolumes(t *testing.T) {
	b := adaptertest.Runtime(t, Runtime{}, adaptertest.VolumesApp())
	c := file(t, b, "compose.yml")
	web, worker := c[strings.Index(c, "\n  web:"):strings.Index(c, "\n  worker:")], c[strings.Index(c, "\n  worker:"):]
	for _, want := range []string{"- uploads:/app/uploads", "- acme-db:/data"} {
		if !strings.Contains(web, want) {
			t.Errorf("web lacks %q:\n%s", want, c)
		}
	}
	if !strings.Contains(worker, "- uploads:/app/uploads") || strings.Contains(worker, "/data") {
		t.Errorf("the worker shares uploads only:\n%s", c)
	}
	top := c[strings.LastIndex(c, "\nvolumes:"):]
	for _, want := range []string{"uploads:\n    name: acme-shop--uploads", "acme-db:\n    name: acme-shop--acme-db"} {
		if !strings.Contains(top, want) {
			t.Errorf("compose.yml lacks the named volume %q:\n%s", want, top)
		}
	}
}

func TestMongoAndDollarCommands(t *testing.T) {
	app := &model.App{Name: "m", Databases: []model.Database{{Name: "docs", Engine: model.EngineMongo}, {Name: "search", Engine: model.EngineOther}},
		Components: []model.Component{{Name: "worker", Kind: model.KindWorker, Command: `while :; do run & sleep $((60 - $(date +%s) % 60)); done`,
			Build: model.Build{Image: &model.ImageRef{Repository: "w"}},
			Env:   []model.EnvVar{{Key: "MONGO_URL", Value: "${docs.DATABASE_URL}"}, {Key: "SEARCH_URL", Value: "${search.DATABASE_URL}"}}}}}
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := file(t, b, "compose.yml")
	for _, want := range []string{"image: mongo:7", `MONGO_URL: "mongodb://app:${PAASOUT_DB_DOCS_PASSWORD}@docs:27017/app?authSource=admin"`, `$$((60 - $$(date +%s) % 60))`} {
		if !strings.Contains(c, want) {
			t.Errorf("compose.yml lacks %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "search:") || strings.Contains(c, "redis") {
		t.Error("an unknown engine must not become a container")
	}
	if !strings.Contains(strings.Join(b.SecretKeys, ","), "SEARCH_URL") {
		t.Errorf("SEARCH_URL must come from the env file: %v", b.SecretKeys)
	}
	if !strings.Contains(file(t, b, "deploy.sh"), "gen PAASOUT_DB_DOCS_PASSWORD") {
		t.Error("no mongo password generated")
	}
}
