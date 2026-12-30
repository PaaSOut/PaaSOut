package dokku

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/adaptertest"
	"github.com/paasout/paasout/internal/dbenv"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/sources/digitalocean"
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

func TestContract(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		adaptertest.Runtime(t, Runtime{}, load(t, fx))
	}
}

func TestLaravel(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	d := file(t, b, "deploy.sh")
	for _, want := range []string{
		`dokku apps:exists "$APP" >/dev/null 2>&1 || dokku apps:create "$APP"`,
		`dokku builder:set "$APP" selected dockerfile`,
		`dokku builder-dockerfile:set "$APP" dockerfile-path '.do/Dockerfile'`,
		`dokku domains:set "$APP" 'shop.example.com' "$PAASOUT_PREVIEW_DOMAIN"`,
		`grep -qw 'http:80:8080' || dokku ports:set "$APP" http:80:8080`,
		`dokku ps:scale --skip-deploy "$APP" web=1 scheduler=1 queue=1`,
		`PRICE_NOTE='costs $5 a month'`,
		`dokku config:set --no-restart "$APP" APP_BUILD="${PAASOUT_COMMIT}" >/dev/null
log "building`,
		`dokku git:sync --build "$APP" "$PWD/src/acme-shop" paasout-deploy`,
		`https://dokku.com/install/` + Version + `/bootstrap.sh`,
		`SECRET_KEYS=(APP_KEY DB_HOST DB_PASSWORD DO_API_TOKEN)`,
		// web had no run command but there are workers: its line comes from the image's CMD.
		`img=$(docker build -q -f src/acme-shop/.do/Dockerfile src/acme-shop)`,
		`printf 'web: %s\n' "$cmd"; } > src/acme-shop/.paasout/Procfile`,
		`dokku config:import --no-restart "$APP" -`,
	} {
		if !strings.Contains(d, want) {
			t.Errorf("deploy.sh lacks %q", want)
		}
	}
	if strings.Contains(d, "APP_KEY=") {
		t.Error("a secret is set on a command line")
	}
	var a appJSON
	if err := json.Unmarshal([]byte(file(t, b, "app.json")), &a); err != nil {
		t.Fatal(err)
	}
	if a.Scripts == nil || a.Scripts.Dokku["predeploy"] != "php artisan migrate --force" {
		t.Errorf("predeploy: %+v", a.Scripts)
	}
	if hc := a.Healthchecks["web"]; len(hc) != 1 || hc[0].Path != "/up" || hc[0].InitialDelay != 20 {
		t.Errorf("healthchecks: %+v", a.Healthchecks)
	}
	p := file(t, b, "Procfile")
	if !strings.Contains(p, "scheduler: sh -c 'cd /app && php artisan schedule:work'\n") || !strings.Contains(p, "queue: php artisan queue:work --tries=3\n") || strings.Contains(p, "\nweb:") {
		t.Errorf("Procfile:\n%s", p)
	}
	if len(b.SecretKeys) != 4 || b.Manifest.Health != "/up" || b.Manifest.MemoryMB != 2560 {
		t.Errorf("secrets %v manifest %+v", b.SecretKeys, b.Manifest)
	}
	if hasFile(b, NotesFile) {
		t.Errorf("laravel carries over completely, got:\n%s", file(t, b, NotesFile))
	}
	if !hasFile(b, "extras/github-actions-deploy.yml") {
		t.Error("no deploy-on-push workflow")
	}
}

func TestNodeBuildpack(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	d := file(t, b, "deploy.sh")
	for _, want := range []string{
		`dokku builder:set "$APP" selected herokuish`,
		`dokku builder:set "$APP" build-dir 'api'`,
		`plugin postgres https://github.com/dokku/dokku-postgres.git ` + PluginVersion,
		`dokku postgres:create 'notes-db' --image-version '16'`,
		// ${db.DATABASE_URL} is set by the link itself: the URL never passes through PaaSOut.
		`dokku postgres:link 'notes-db' "$APP" --no-restart --env-var DATABASE_URL`,
		`dsn DB_DB "$(dokku postgres:info 'notes-db' --dsn)"`,
		`dokku ps:scale --skip-deploy "$APP" web=2`,
		`mkdir -p src/notes/api/.paasout`,
	} {
		if !strings.Contains(d, want) {
			t.Errorf("deploy.sh lacks %q", want)
		}
	}
	if strings.Contains(d, "DATABASE_URL=") {
		t.Error("DATABASE_URL must come from the link")
	}
	var a appJSON
	_ = json.Unmarshal([]byte(file(t, b, "app.json")), &a)
	if len(a.Cron) != 1 || a.Cron[0].Schedule != "0 3 * * *" || a.Cron[0].Command != "npm run cleanup" {
		t.Errorf("cron: %+v", a.Cron)
	}
	if !strings.Contains(file(t, b, "Procfile"), "web: npm start\n") {
		t.Errorf("Procfile:\n%s", file(t, b, "Procfile"))
	}
	notes := file(t, b, NotesFile)
	if !strings.Contains(notes, "Static site frontend") || !strings.Contains(notes, "/api") {
		t.Errorf("notes:\n%s", notes)
	}
	found := false
	for _, k := range b.SecretKeys {
		found = found || k == "MYSTERY"
	}
	if !found {
		t.Errorf("an unresolvable binding must be required from the env file: %v", b.SecretKeys)
	}
	plan := Runtime{}.PlanServer(runtimes.ServerState{New: true, Bundle: b})
	if !hasFinding(plan, "dokku-not-migrated", gotchas.Warning) {
		t.Errorf("no warning for what isn't carried over: %+v", plan.Findings)
	}
}

func TestBindingsToDatabase(t *testing.T) {
	app := load(t, "node-buildpack.yaml")
	app.Env = append(app.Env, model.EnvVar{Key: "PGHOST", Value: "${db.HOSTNAME}"}, model.EnvVar{Key: "PGPASSWORD", Value: "${db.PASSWORD}"})
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	d := file(t, b, "deploy.sh")
	// A password from the database goes through the secret path, never config:set.
	if !strings.Contains(d, `emit PGPASSWORD "${PAASOUT_DB_DB_PASSWORD}" "$1"`) || strings.Contains(d, "PGPASSWORD=") {
		t.Errorf("database password not handled as a secret:\n%s", d)
	}
}

func TestVolumes(t *testing.T) {
	d := file(t, adaptertest.Runtime(t, Runtime{}, adaptertest.VolumesApp()), "deploy.sh")
	for _, want := range []string{
		`[ -d '/var/lib/dokku/data/storage/acme-shop--uploads' ] || dokku storage:ensure-directory 'acme-shop--uploads'`,
		`dokku storage:list "$APP" | grep -qF -- '/var/lib/dokku/data/storage/acme-shop--uploads:/app/uploads' || dokku storage:mount "$APP" '/var/lib/dokku/data/storage/acme-shop--uploads:/app/uploads'`,
		`dokku storage:mount "$APP" '/var/lib/dokku/data/storage/acme-shop--acme-db:/data'`,
	} {
		if !strings.Contains(d, want) {
			t.Errorf("deploy.sh lacks %q", want)
		}
	}
	if strings.Count(d, "storage:mount") != 2 || strings.Index(d, "storage:mount") > strings.Index(d, "dokku git:sync --build") {
		t.Error("each volume is mounted once, before the deploy")
	}
}

func TestScriptsParse(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		b := generate(t, fx)
		p := filepath.Join(t.TempDir(), "deploy.sh")
		_ = os.WriteFile(p, []byte(file(t, b, "deploy.sh")), 0o755)
		if out, err := exec.Command("bash", "-n", p).CombinedOutput(); err != nil {
			t.Errorf("%s: deploy.sh: %v\n%s", fx, err, out)
		}
	}
}

func TestDeployScriptSafety(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml", "ingress-hosts.yaml"} {
		d := file(t, generate(t, fx), "deploy.sh")
		if strings.Contains(d, "http.extraHeader=") || strings.Contains(d, "x-access-token:${") || strings.Contains(d, "git:auth") {
			t.Errorf("%s: a git token could reach a command line or disk", fx)
		}
		if strings.Contains(d, "set -x") {
			t.Errorf("%s: tracing would print secrets", fx)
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

func hasAction(p runtimes.ServerPlan, id string) bool {
	for _, a := range p.Actions {
		if a.ID == id {
			return true
		}
	}
	return false
}

func TestPlanServer(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	cases := []struct {
		name    string
		st      runtimes.ServerState
		install bool
		blocker string
	}{
		{"new server", runtimes.ServerState{New: true}, true, ""},
		{"fresh ubuntu", runtimes.ServerState{Facts: &runtimes.Facts{OS: "Ubuntu 24.04 LTS", Markers: map[string]bool{}}}, true, ""},
		{"dokku already there", runtimes.ServerState{Facts: &runtimes.Facts{OS: "Ubuntu 24.04 LTS", Port80: "nginx", Markers: map[string]bool{"dokku": true}}}, false, ""},
		{"compose edge", runtimes.ServerState{Facts: &runtimes.Facts{Port80: "docker-proxy", Markers: map[string]bool{"edge": true}}}, true, "other-platform"},
		{"coolify", runtimes.ServerState{Facts: &runtimes.Facts{Markers: map[string]bool{"coolify": true}}}, true, "other-platform"},
		{"nginx on 80", runtimes.ServerState{Facts: &runtimes.Facts{Port80: "nginx", Markers: map[string]bool{}}}, true, "port-in-use"},
		{"not debian", runtimes.ServerState{Facts: &runtimes.Facts{OS: "Rocky Linux 9", Markers: map[string]bool{}}}, true, "dokku-os"},
	}
	for _, c := range cases {
		c.st.Bundle = b
		p := Runtime{}.PlanServer(c.st)
		if hasAction(p, "install-dokku") != c.install {
			t.Errorf("%s: install-dokku = %v, want %v", c.name, !c.install, c.install)
		}
		if c.blocker != "" && !hasFinding(p, c.blocker, gotchas.Blocker) {
			t.Errorf("%s: no %s blocker: %+v", c.name, c.blocker, p.Findings)
		}
		if c.blocker == "" {
			for _, f := range p.Findings {
				if f.Severity == gotchas.Blocker {
					t.Errorf("%s: unexpected blocker %+v", c.name, f)
				}
			}
		}
		if !hasAction(p, "deploy") {
			t.Errorf("%s: no deploy action", c.name)
		}
	}
}

// fakeServer records what Deploy does.
type fakeServer struct {
	uploads map[string][]byte
	modes   map[string]uint32
	scripts []string
	// rootDir is the mysql service's directory (with ROOTPASSWORD) the fake plugin reports.
	rootDir string
	infos   int
}

// fakePlugins answers `dokku <plugin>:info <service> --<flag>` like the datastore plugins.
const fakePlugins = `dokku() {
  case "$1 $2 $3" in
    "postgres:info notes-db --id") echo 3f2a9c1d0e8b ;;
    "postgres:info notes-db --dsn") echo postgres://postgres:pgpass333333@dokku-postgres-notes-db:5432/notes_db ;;
    "postgres:info notes-db --version") echo postgres:16.4 ;;
    "mysql:info blog-db --id") echo 9b8c7d6e5f4a ;;
    "mysql:info blog-db --dsn") echo mysql://mysql:mypass444444@dokku-mysql-blog-db:3306/blog_db ;;
    "mysql:info blog-db --version") echo mysql:8.4.2 ;;
    "mysql:info blog-db --service-root") echo "$ROOT_DIR" ;;
    *) echo "unknown: $*" >&2; return 1 ;;
  esac
}
`

func (s *fakeServer) Run(ctx context.Context, script string, out io.Writer) error {
	if strings.Contains(script, ":info ") {
		s.infos++
		cmd := exec.CommandContext(ctx, "bash", "-c", fakePlugins+script)
		cmd.Env = append(os.Environ(), "ROOT_DIR="+s.rootDir)
		cmd.Stdout = out
		return cmd.Run()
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
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if !(Runtime{}).Info().DataMove {
		t.Error("DataMove off")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ROOTPASSWORD"), []byte("rootpass555555\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	blog, err := Runtime{}.Generate(movedApp(t), runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// The app's rewired variables come from the plugin's DSN, the way secrets go.
	d := file(t, blog, "deploy.sh")
	for _, want := range []string{`dokku mysql:create 'blog-db'`, `emit DB_HOST "${PAASOUT_DB_DB_HOST}" "$1"`, `emit DB_PORT "${PAASOUT_DB_DB_PORT}" "$1"`,
		`emit DB_DATABASE "${PAASOUT_DB_DB_NAME}" "$1"`, `emit DB_USERNAME "${PAASOUT_DB_DB_USER}" "$1"`, `emit DB_PASSWORD "${PAASOUT_DB_DB_PASSWORD}" "$1"`} {
		if !strings.Contains(d, want) {
			t.Errorf("deploy.sh lacks %s", want)
		}
	}
	notes := generate(t, "node-buildpack.yaml")
	cases := []struct {
		b    *runtimes.Bundle
		want runtimes.DBEndpoint
	}{
		{blog, runtimes.DBEndpoint{Engine: model.EngineMySQL, Version: "8.4", Network: "container:dokku.mysql.blog-db", Host: "127.0.0.1", Port: "3306",
			User: "root", Password: "rootpass555555", Database: "blog_db"}},
		{notes, runtimes.DBEndpoint{Engine: model.EnginePostgres, Version: "16", Network: "container:dokku.postgres.notes-db", Host: "127.0.0.1", Port: "5432",
			User: "postgres", Password: "pgpass333333", Database: "notes_db"}},
	}
	for _, c := range cases {
		srv := &fakeServer{uploads: map[string][]byte{}, modes: map[string]uint32{}, rootDir: root}
		var out bytes.Buffer
		var added []string
		dep := &runtimes.Deployment{Server: srv, Bundle: c.b, Address: "203.0.113.9", Progress: func(string, string) {}, Output: &out,
			AddSecret: func(v ...string) { added = append(added, v...) }}
		if err := (Runtime{}).Deploy(context.Background(), dep); err != nil {
			t.Fatal(err)
		}
		if dep.DBEndpoints["db"] != c.want || !strings.Contains(strings.Join(added, " "), c.want.Password) {
			t.Errorf("%s: deploy reported %+v (secrets %d)", c.b.App, dep.DBEndpoints, len(added))
		}
		for i := 0; i < 2; i++ { // cutover finds them again, as often as it likes
			again := &runtimes.Deployment{Server: srv, Bundle: c.b, Output: &out}
			if err := (Runtime{}).FindDatabases(context.Background(), again); err != nil || again.DBEndpoints["db"] != c.want {
				t.Errorf("%s: find %d: %+v %v", c.b.App, i, again.DBEndpoints, err)
			}
		}
		srv.scripts = nil
		if err := (Runtime{}).Restart(context.Background(), dep); err != nil {
			t.Fatal(err)
		}
		if len(srv.scripts) != 1 || !strings.HasPrefix(srv.scripts[0], "dokku ps:start '"+c.b.App+"' </dev/null && dokku ps:restart '"+c.b.App+"' </dev/null\n") {
			t.Errorf("restart ran %q", srv.scripts)
		}
		if strings.Contains(out.String(), "pass") {
			t.Errorf("a password reached the output:\n%s", out.String())
		}
	}
	// A service the plugin doesn't know is an error, not an empty endpoint.
	missing := *notes
	missing.DBEndpoints = map[string]runtimes.DBEndpoint{"db": {Engine: model.EnginePostgres, Host: "gone"}}
	if err := (Runtime{}).FindDatabases(context.Background(), &runtimes.Deployment{Server: &fakeServer{rootDir: root}, Bundle: &missing}); err == nil {
		t.Error("no error for a missing service")
	}
}

func (s *fakeServer) Upload(ctx context.Context, path string, content []byte, mode uint32) error {
	s.uploads[path] = content
	s.modes[path] = mode
	return nil
}

func (s *fakeServer) Host() string { return "root@203.0.113.9" }

func TestDeploy(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	srv := &fakeServer{uploads: map[string][]byte{}, modes: map[string]uint32{}}
	secret := "s3cr3t-value-very-private"
	env := map[string]string{"APP_KEY": secret, "DB_HOST": "db.example", "DB_PASSWORD": secret + "2", "DO_API_TOKEN": secret + "3"}
	var out bytes.Buffer
	for i := 0; i < 2; i++ { // twice: a redeploy does exactly the same
		err := Runtime{}.Deploy(context.Background(), &runtimes.Deployment{
			Server: srv, Bundle: b, AppEnv: env, Address: "203.0.113.9",
			Settings: map[string]string{"PAASOUT_GIT_TOKEN": "ghp_tok", "DOKKU_LETSENCRYPT_EMAIL": "ops@example.com", "KAMAL_X": "no"},
			Progress: func(string, string) {}, Output: &out,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := runtimes.AppDir("acme-shop")
	if len(srv.scripts) != 2 || srv.scripts[0] != dir+"/deploy.sh\n" || srv.scripts[1] != srv.scripts[0] {
		t.Errorf("scripts: %q", srv.scripts)
	}
	for _, s := range srv.scripts {
		if strings.Contains(s, secret) || strings.Contains(s, "ghp_tok") {
			t.Error("a secret is on the command line")
		}
	}
	if strings.Contains(out.String(), secret) {
		t.Error("a secret reached the output")
	}
	if srv.modes[dir+"/secrets.env"] != 0o600 || !strings.Contains(string(srv.uploads[dir+"/secrets.env"]), "APP_KEY='"+secret+"'") {
		t.Errorf("secrets.env: mode %o", srv.modes[dir+"/secrets.env"])
	}
	own := string(srv.uploads[dir+"/paasout.env"])
	if srv.modes[dir+"/paasout.env"] != 0o600 || !strings.Contains(own, "PAASOUT_GIT_TOKEN='ghp_tok'") || !strings.Contains(own, "DOKKU_LETSENCRYPT_EMAIL=") ||
		!strings.Contains(own, "PAASOUT_SERVER_IP='203.0.113.9'") || strings.Contains(own, "KAMAL_") {
		t.Errorf("paasout.env:\n%s", own)
	}
	if _, ok := srv.uploads[runtimes.ManifestPath("acme-shop")]; !ok {
		t.Error("no manifest uploaded")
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

func TestNoServiceApp(t *testing.T) {
	app := &model.App{Name: "acme-worker", Source: model.Origin{Kind: "test", Ref: "x"}, Components: []model.Component{{
		Name: "jobs", Kind: model.KindWorker, Command: "bin/work",
		Build: model.Build{Image: &model.ImageRef{Registry: "registry.digitalocean.com/acme", Repository: "worker", Tag: "v1"}},
	}}}
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	d := file(t, b, "deploy.sh")
	if !strings.Contains(d, `printf 'FROM %s\n' 'registry.digitalocean.com/acme/worker:v1'`) || !strings.Contains(d, "domains:disable") ||
		!strings.Contains(d, "registry:login --password-stdin") || strings.Contains(d, "ports:set") {
		t.Errorf("deploy.sh:\n%s", d)
	}
	if !strings.Contains(file(t, b, "Procfile"), "jobs: bin/work") {
		t.Error("worker process missing")
	}
}
