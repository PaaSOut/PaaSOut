package kamal

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/adaptertest"
	"github.com/paasout/paasout/internal/dbenv"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/sources/digitalocean"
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
		Image       string            `yaml:"image"`
		Host        string            `yaml:"host"`
		Directories []string          `yaml:"directories"`
		Labels      map[string]string `yaml:"labels"`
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
	if d := file(t, b, "secrets.derived"); d != "DATABASE_URL=\"postgres://app:${PAASOUT_DB_DB_PASSWORD}@notes-db:5432/app?sslmode=disable\"\n" {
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

func TestVolumes(t *testing.T) {
	b := adaptertest.Runtime(t, Runtime{}, adaptertest.VolumesApp())
	var cfg struct {
		Servers map[string]struct {
			Options map[string]any `yaml:"options"`
		} `yaml:"servers"`
	}
	if err := yaml.Unmarshal([]byte(file(t, b, "config/deploy.yml")), &cfg); err != nil {
		t.Fatal(err)
	}
	uploads, db := "/opt/paasout/volumes/acme-shop/uploads:/app/uploads", "/opt/paasout/volumes/acme-shop/acme-db:/data"
	if got := cfg.Servers["web"].Options["volume"]; !reflect.DeepEqual(got, []any{uploads, db}) {
		t.Errorf("web volumes: %v", got)
	}
	if got := cfg.Servers["worker"].Options["volume"]; !reflect.DeepEqual(got, []any{uploads}) {
		t.Errorf("worker volumes: %v", got)
	}
	if !strings.Contains(file(t, b, "deploy.sh"), "mkdir -p /opt/paasout/volumes/acme-shop/uploads /opt/paasout/volumes/acme-shop/acme-db\n") {
		t.Error("deploy.sh doesn't create the volume directories")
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
	reads   int // reads of generated.env
}

// generatedEnv is what deploy.sh leaves in generated.env on the fake server.
const generatedEnv = "KAMAL_REGISTRY_PASSWORD=regpass000000\nPAASOUT_DB_DB_PASSWORD=apppass111111\nPAASOUT_DB_DB_ROOT_PASSWORD=rootpass222222\n"

func (s *fakeServer) Run(ctx context.Context, script string, out io.Writer) error {
	if strings.HasPrefix(script, "cat ") && strings.Contains(script, "/generated.env") {
		s.reads++
		_, _ = io.WriteString(out, generatedEnv)
		return nil
	}
	s.scripts = append(s.scripts, script)
	_, _ = io.WriteString(out, "==> deployed\n")
	return nil
}

// movedApp is an app whose MySQL database (reached through DB_HOST-style variables) is moved
// onto the server, as `--databases move` does.
func movedApp(t *testing.T) *model.App {
	t.Helper()
	spec := `name: blog
services:
  - name: web
    git: { repo_clone_url: 'https://example.com/acme/blog.git', branch: main }
    dockerfile_path: Dockerfile
    http_port: 8080
envs:
  - { key: DB_CONNECTION, value: mysql }
  - { key: DB_HOST, type: SECRET }
  - { key: DB_PASSWORD, type: SECRET }
`
	app, err := digitalocean.ParseSpec([]byte(spec), "blog.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if dbenv.Infer(app, map[string]string{"DB_HOST": "db-mysql-acme.example.com", "DB_PORT": "25060"}) == nil {
		t.Fatal("no database inferred")
	}
	dbenv.Move(app)
	return app
}

func TestDataMove(t *testing.T) {
	b, err := Runtime{}.Generate(movedApp(t), runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !(Runtime{}).Info().DataMove {
		t.Error("DataMove off")
	}
	want := runtimes.DBEndpoint{Engine: model.EngineMySQL, Version: "8.4", Network: "kamal", Host: "blog-db", Port: "3306", User: "root", Database: "app"}
	if b.DBEndpoints["db"] != want || b.DBPasswordVars["db"] != "PAASOUT_DB_DB_ROOT_PASSWORD" {
		t.Fatalf("bundle endpoints %+v %v", b.DBEndpoints, b.DBPasswordVars)
	}
	c := parse(t, b)
	acc := c.Accessories["db"]
	if strings.Join(acc.Env.Secret, ",") != "MYSQL_PASSWORD:PAASOUT_DB_DB_PASSWORD,MYSQL_ROOT_PASSWORD:PAASOUT_DB_DB_ROOT_PASSWORD" || acc.Env.Clear["MYSQL_RANDOM_ROOT_PASSWORD"] != "" {
		t.Errorf("accessory env %+v", acc.Env)
	}
	if !strings.Contains(file(t, b, "deploy.sh"), "gen PAASOUT_DB_DB_ROOT_PASSWORD\n") {
		t.Error("deploy.sh doesn't make the root password")
	}
	// The app's rewired variables point at the accessory.
	web := c.Servers["web"].Env
	for k, v := range map[string]string{"DB_HOST": "blog-db", "DB_PORT": "3306", "DB_DATABASE": "app", "DB_USERNAME": "app"} {
		if c.Env.Clear[k] != v && web.Clear[k] != v {
			t.Errorf("%s: %q / %q, want %q", k, c.Env.Clear[k], web.Clear[k], v)
		}
	}
	if d := file(t, b, "secrets.derived"); !strings.Contains(d, "DB_PASSWORD=\"${PAASOUT_DB_DB_PASSWORD}\"") {
		t.Errorf("secrets.derived: %q", d)
	}

	srv := &fakeServer{uploads: map[string][]byte{}, modes: map[string]uint32{}}
	var out bytes.Buffer
	var added []string
	d := &runtimes.Deployment{Server: srv, Bundle: b, Address: "203.0.113.9", Progress: func(string, string) {}, Output: &out,
		AddSecret: func(v ...string) { added = append(added, v...) }}
	if err := (Runtime{}).Deploy(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	want.Password = "rootpass222222"
	if d.DBEndpoints["db"] != want || len(added) != 1 || added[0] != want.Password {
		t.Errorf("deploy reported %+v, secrets %v", d.DBEndpoints, added)
	}
	// Cutover finds them again without redeploying, as often as it likes.
	for i := 0; i < 2; i++ {
		again := &runtimes.Deployment{Server: srv, Bundle: b, Output: &out}
		if err := (Runtime{}).FindDatabases(context.Background(), again); err != nil || again.DBEndpoints["db"] != want {
			t.Errorf("find %d: %+v %v", i, again.DBEndpoints, err)
		}
	}
	srv.scripts = nil
	if err := (Runtime{}).Restart(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if len(srv.scripts) != 1 || !strings.HasPrefix(srv.scripts[0], "cd '/opt/paasout/apps/blog' && bin/kamal app boot </dev/null\n") {
		t.Errorf("restart ran %q", srv.scripts)
	}
	if strings.Contains(out.String(), "pass") {
		t.Errorf("a password reached the output:\n%s", out.String())
	}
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
