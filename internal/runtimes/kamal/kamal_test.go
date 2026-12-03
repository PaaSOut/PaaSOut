package kamal

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources/digitalocean"
	"gopkg.in/yaml.v3"
)

func load(t *testing.T, fixture string) *model.App {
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
	return app
}

func generate(t *testing.T, fixture string) *runtimes.Bundle {
	t.Helper()
	b, err := Runtime{}.Generate(load(t, fixture), runtimes.Options{})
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

func hasFile(b *runtimes.Bundle, path string) bool {
	for _, f := range b.Files {
		if f.Path == path {
			return true
		}
	}
	return false
}

// deployConfig is the part of config/deploy.yml the tests look at.
type deployConfig struct {
	Service       string `yaml:"service"`
	Image         string `yaml:"image"`
	PrimaryRole   string `yaml:"primary_role"`
	DeployTimeout int    `yaml:"deploy_timeout"`
	HooksOutput   string `yaml:"hooks_output"`
	Servers       map[string]struct {
		Hosts   []string          `yaml:"hosts"`
		Cmd     string            `yaml:"cmd"`
		Options map[string]string `yaml:"options"`
		Proxy   *bool             `yaml:"proxy"`
		Env     struct {
			Clear  map[string]string `yaml:"clear"`
			Secret []string          `yaml:"secret"`
		} `yaml:"env"`
	} `yaml:"servers"`
	Proxy *struct {
		Hosts       []string `yaml:"hosts"`
		AppPort     int      `yaml:"app_port"`
		SSL         bool     `yaml:"ssl"`
		Healthcheck struct {
			Path     string `yaml:"path"`
			Interval int    `yaml:"interval"`
			Timeout  int    `yaml:"timeout"`
		} `yaml:"healthcheck"`
	} `yaml:"proxy"`
	Registry struct {
		Server   string   `yaml:"server"`
		Username string   `yaml:"username"`
		Password []string `yaml:"password"`
	} `yaml:"registry"`
	Builder struct {
		Arch       string            `yaml:"arch"`
		Driver     string            `yaml:"driver"`
		Context    string            `yaml:"context"`
		Dockerfile string            `yaml:"dockerfile"`
		Args       map[string]string `yaml:"args"`
		Secrets    []string          `yaml:"secrets"`
		Pack       *struct {
			Builder    string   `yaml:"builder"`
			Buildpacks []string `yaml:"buildpacks"`
		} `yaml:"pack"`
	} `yaml:"builder"`
	Env struct {
		Clear  map[string]string `yaml:"clear"`
		Secret []string          `yaml:"secret"`
	} `yaml:"env"`
	Accessories map[string]struct {
		Image       string   `yaml:"image"`
		Host        string   `yaml:"host"`
		Directories []string `yaml:"directories"`
		Env         struct {
			Clear  map[string]string `yaml:"clear"`
			Secret []string          `yaml:"secret"`
		} `yaml:"env"`
	} `yaml:"accessories"`
	SSH struct {
		User string `yaml:"user"`
	} `yaml:"ssh"`
}

func parse(t *testing.T, b *runtimes.Bundle) deployConfig {
	t.Helper()
	var c deployConfig
	dec := yaml.NewDecoder(strings.NewReader(file(t, b, "config/deploy.yml")))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		t.Fatalf("config/deploy.yml: %v\n%s", err, file(t, b, "config/deploy.yml"))
	}
	return c
}

func TestContract(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		adaptertest.Runtime(t, Runtime{}, load(t, fx))
	}
}

func TestLaravel(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	c := parse(t, b)
	if c.Service != "acme-shop" || c.Image != "acme-shop" || c.PrimaryRole != "" || c.SSH.User != "root" {
		t.Errorf("service/image/primary: %+v", c)
	}
	web, queue := c.Servers["web"], c.Servers["queue"]
	if len(c.Servers) != 3 || len(web.Hosts) != 1 || web.Hosts[0] != ipERB || web.Cmd != "" || web.Options["memory"] != "1024m" {
		t.Errorf("web role: %+v", c.Servers)
	}
	if queue.Cmd != "php artisan queue:work --tries=3" || c.Servers["scheduler"].Cmd != "sh -c 'cd /app && php artisan schedule:work'" {
		t.Errorf("worker roles: %+v", c.Servers)
	}
	if web.Env.Clear["APP_BUILD"] != commitERB {
		t.Errorf("commit binding: %+v", web.Env)
	}
	p := c.Proxy
	if p == nil || p.AppPort != 8080 || !p.SSL || p.Healthcheck.Path != "/up" || len(p.Hosts) != 2 || p.Hosts[0] != "shop.example.com" || p.Hosts[1] != "acme-shop."+ipERB+".sslip.io" {
		t.Errorf("proxy: %+v", p)
	}
	if c.Registry.Server != Registry || c.Registry.Password[0] != "KAMAL_REGISTRY_PASSWORD" {
		t.Errorf("registry: %+v", c.Registry)
	}
	if c.Builder.Driver != "docker" || c.Builder.Context != "src/acme-shop" || c.Builder.Dockerfile != "src/acme-shop/.do/Dockerfile" || c.Builder.Arch != archERB {
		t.Errorf("builder: %+v", c.Builder)
	}
	if c.Env.Clear["PRICE_NOTE"] != "costs $5 a month" || strings.Join(c.Env.Secret, ",") != "APP_KEY,DB_HOST,DB_PASSWORD,DO_API_TOKEN" {
		t.Errorf("env: %+v", c.Env)
	}
	pre := file(t, b, ".kamal/hooks/pre-deploy")
	if !strings.Contains(pre, `kamal app exec --roles web --version "$KAMAL_VERSION" 'php artisan migrate --force'`) {
		t.Errorf("pre-deploy hook:\n%s", pre)
	}
	if !strings.Contains(file(t, b, ".kamal/hooks/post-deploy"), "PAASOUT_FIRST_DEPLOY") {
		t.Error("the first deploy's jobs must run after boot")
	}
	sec := file(t, b, ".kamal/secrets")
	if !strings.Contains(sec, "APP_KEY=$APP_KEY\n") || !strings.Contains(sec, "KAMAL_REGISTRY_PASSWORD=$KAMAL_REGISTRY_PASSWORD") {
		t.Errorf(".kamal/secrets:\n%s", sec)
	}
	if hasFile(b, NotesFile) || !hasFile(b, "extras/github-actions-deploy.yml") || b.Manifest.MemoryMB != 2560 || b.Manifest.Health != "/up" {
		t.Errorf("files/manifest: %+v", b.Manifest)
	}
}

func TestNodeBuildpack(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	c := parse(t, b)
	api := c.Servers["api"]
	if c.PrimaryRole != "api" || api.Cmd != "npm start" || api.Options["entrypoint"] != "launcher" {
		t.Errorf("api role: %+v / %s", api, c.PrimaryRole)
	}
	if c.Builder.Pack == nil || c.Builder.Pack.Builder != "heroku/builder:24" || c.Builder.Pack.Buildpacks[0] != "heroku/nodejs" || c.Builder.Context != "src/notes/api" {
		t.Errorf("builder: %+v", c.Builder)
	}
	db := c.Accessories["db"]
	if db.Image != "postgres:16" || db.Env.Secret[0] != "POSTGRES_PASSWORD:PAASOUT_DB_DB_PASSWORD" || db.Directories[0] != "data:/var/lib/postgresql/data" {
		t.Errorf("accessory: %+v", c.Accessories)
	}
	if strings.Join(api.Env.Secret, ",") != "DATABASE_URL,MYSTERY" || api.Env.Clear["PUBLIC_URL"] != "https://notes."+ipERB+".sslip.io" {
		t.Errorf("api env: %+v", api.Env)
	}
	if d := file(t, b, "secrets.derived"); d != "DATABASE_URL=\"postgres://app:${PAASOUT_DB_DB_PASSWORD}@notes-db:5432/app\"\n" {
		t.Errorf("secrets.derived: %q", d)
	}
	if c.Builder.Args["SENTRY_RELEASE"] != commitERB || len(c.Builder.Secrets) != 0 {
		t.Errorf("build args: %+v", c.Builder)
	}
	cron := file(t, b, "crontab")
	if !strings.Contains(cron, "0 3 * * * root cd /opt/paasout/apps/notes && bin/kamal app exec --roles api 'npm run cleanup'") {
		t.Errorf("crontab:\n%s", cron)
	}
	if !strings.Contains(file(t, b, NotesFile), "Static site frontend") || !hasFile(b, "kamal.Dockerfile") {
		t.Error("missing notes or the pack image")
	}
	plan := Runtime{}.PlanServer(runtimes.ServerState{New: true, Bundle: b})
	if !hasFinding(plan, "kamal-not-migrated", gotchas.Warning) {
		t.Errorf("no warning: %+v", plan.Findings)
	}
}

func TestERBEscaping(t *testing.T) {
	app := load(t, "laravel-multi.yaml")
	app.Env = append(app.Env, model.EnvVar{Key: "TEMPLATE", Value: `<%= not ruby %> "quoted"`})
	b, err := Runtime{}.Generate(app, runtimes.Options{ServerIP: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	c := parse(t, b)
	if c.Env.Clear["TEMPLATE"] != `<%%= not ruby %> "quoted"` {
		t.Errorf("literal ERB not escaped: %q", c.Env.Clear["TEMPLATE"])
	}
	if c.Servers["web"].Hosts[0] != "203.0.113.9" {
		t.Errorf("a known IP is written as is: %v", c.Servers["web"].Hosts)
	}
}

func TestScriptsParse(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		b := generate(t, fx)
		dir := t.TempDir()
		for _, f := range b.Files {
			if f.Path != "deploy.sh" && f.Path != "bin/kamal" && !strings.HasPrefix(f.Path, ".kamal/hooks/") {
				continue
			}
			p := filepath.Join(dir, filepath.Base(f.Path))
			_ = os.WriteFile(p, f.Content, 0o755)
			shell := "sh"
			if f.Path == "deploy.sh" {
				shell = "bash"
			}
			if out, err := exec.Command(shell, "-n", p).CombinedOutput(); err != nil {
				t.Errorf("%s: %s: %v\n%s", fx, f.Path, err, out)
			}
		}
		d := file(t, b, "deploy.sh")
		if strings.Contains(d, "http.extraHeader=") || strings.Contains(d, "set -x") {
			t.Errorf("%s: a token could reach a command line", fx)
		}
		if strings.Index(d, `echo "$COMMIT" > .version`) < strings.Index(d, "bin/kamal setup") {
			t.Errorf("%s: the version is promoted before the deploy succeeded", fx)
		}
	}
}

func hasFinding(p runtimes.ServerPlan, rule string, sev gotchas.Severity) bool {
	for _, f := range p.Findings {
		if f.Rule == rule && f.Severity == sev {
			return true
		}
	}
	return false
}

func TestPlanServer(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	cases := []struct {
		name    string
		facts   *runtimes.Facts
		blocker string
	}{
		{"new server", nil, ""},
		{"fresh", &runtimes.Facts{Arch: "x86_64", Markers: map[string]bool{}}, ""},
		{"kamal-proxy already there", &runtimes.Facts{Arch: "aarch64", Port80: "docker-proxy", Port443: "docker-proxy", Markers: map[string]bool{"kamal-proxy": true}}, ""},
		{"compose edge", &runtimes.Facts{Port80: "docker-proxy", Markers: map[string]bool{"edge": true}}, "other-platform"},
		{"dokku", &runtimes.Facts{Port80: "nginx", Markers: map[string]bool{"dokku": true}}, "other-platform"},
		{"nginx on 443", &runtimes.Facts{Port443: "nginx", Markers: map[string]bool{}}, "port-in-use"},
		{"odd cpu", &runtimes.Facts{Arch: "riscv64", Markers: map[string]bool{}}, "kamal-arch"},
	}
	for _, c := range cases {
		p := Runtime{}.PlanServer(runtimes.ServerState{New: c.facts == nil, Facts: c.facts, Bundle: b})
		if c.blocker != "" && !hasFinding(p, c.blocker, gotchas.Blocker) {
			t.Errorf("%s: no %s blocker: %+v", c.name, c.blocker, p.Findings)
		}
		for _, f := range p.Findings {
			if c.blocker == "" && f.Severity == gotchas.Blocker {
				t.Errorf("%s: unexpected blocker %+v", c.name, f)
			}
		}
	}
}

type fakeServer struct {
	uploads map[string][]byte
	modes   map[string]uint32
	scripts []string
}

func (s *fakeServer) Run(ctx context.Context, script string, out io.Writer) error {
	s.scripts = append(s.scripts, script)
	_, _ = io.WriteString(out, "==> deployed\n")
	return nil
}

func (s *fakeServer) Upload(ctx context.Context, path string, content []byte, mode uint32) error {
	s.uploads[path] = content
	s.modes[path] = mode
	return nil
}

func (s *fakeServer) Host() string { return "root@203.0.113.9" }

func TestDeploy(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	srv := &fakeServer{uploads: map[string][]byte{}, modes: map[string]uint32{}}
	secret := "very-private-value-42"
	var out bytes.Buffer
	for i := 0; i < 2; i++ {
		err := Runtime{}.Deploy(context.Background(), &runtimes.Deployment{
			Server: srv, Bundle: b, AppEnv: map[string]string{"MYSTERY": secret}, Address: "203.0.113.9",
			Settings: map[string]string{"PAASOUT_GIT_TOKEN": "ghp_tok", "DOKKU_X": "no"},
			Progress: func(string, string) {}, Output: &out,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := runtimes.AppDir("notes")
	if len(srv.scripts) != 2 || srv.scripts[0] != dir+"/deploy.sh\n" || srv.scripts[0] != srv.scripts[1] {
		t.Errorf("scripts: %q", srv.scripts)
	}
	if strings.Contains(strings.Join(srv.scripts, ""), secret) || strings.Contains(out.String(), secret) {
		t.Error("a secret reached a command line or the output")
	}
	if _, ok := srv.uploads[dir+"/.kamal/secrets"]; ok {
		t.Error("the names-only .kamal/secrets must not replace the server's")
	}
	if srv.modes[dir+"/secrets.env"] != 0o600 || !strings.Contains(string(srv.uploads[dir+"/secrets.env"]), secret) {
		t.Error("secrets.env not uploaded 0600")
	}
	own := string(srv.uploads[dir+"/paasout.env"])
	if !strings.Contains(own, "PAASOUT_GIT_TOKEN='ghp_tok'") || !strings.Contains(own, "PAASOUT_SERVER_IP='203.0.113.9'") || strings.Contains(own, "DOKKU_") {
		t.Errorf("paasout.env:\n%s", own)
	}
	if srv.modes[dir+"/bin/kamal"] != 0o755 || srv.modes[dir+"/.kamal/hooks/pre-deploy"] != 0 && srv.modes[dir+"/.kamal/hooks/pre-deploy"] != 0o755 {
		t.Error("scripts must be executable")
	}
	if _, ok := srv.uploads[runtimes.ManifestPath("notes")]; !ok {
		t.Error("no manifest")
	}
	for path, content := range srv.uploads {
		if !strings.HasSuffix(path, "/secrets.env") && bytes.Contains(content, []byte(secret)) {
			t.Errorf("a secret value is in %s", path)
		}
	}
}

// TestDump prints the generated files: DUMP=laravel-multi.yaml go test -run TestDump -v
func TestDump(t *testing.T) {
	if os.Getenv("DUMP") == "" {
		t.Skip("set DUMP to a fixture name")
	}
	for _, f := range generate(t, os.Getenv("DUMP")).Files {
		t.Logf("==== %s\n%s", f.Path, f.Content)
	}
}
