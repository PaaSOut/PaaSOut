package heroku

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
	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/sources"
)

const appID = "8a1b2c3d-0000-4000-8000-0123456789ab"

var fixtureSecrets = []string{"p4ss-acme-fixture", "redis-acme-fixture", "acme-fixture-secret-key-base", "acme-fixture-papertrail"}

// fakeHeroku serves the documented Platform API responses in testdata/heroku/api.json.
func fakeHeroku(t *testing.T) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "heroku", "api.json"))
	if err != nil {
		t.Fatal(err)
	}
	var routes map[string]json.RawMessage
	if err := json.Unmarshal(data, &routes); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.heroku+json; version=3" {
			w.WriteHeader(406)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(401)
			w.Write([]byte(`{"id":"unauthorized","message":"Invalid credentials provided."}`))
			return
		}
		p := strings.Replace(r.URL.Path, "/apps/"+appID, "/apps/acme-api", 1)
		body, ok := routes[p]
		if !ok {
			w.WriteHeader(404)
			w.Write([]byte(`{"id":"not_found","message":"Couldn't find that app."}`))
			return
		}
		// Page /apps two ways, like the API does with Range/Next-Range.
		if p == "/apps" {
			var apps []json.RawMessage
			json.Unmarshal(body, &apps)
			if r.Header.Get("Range") == "" {
				w.Header().Set("Next-Range", "]acme-api..; max=1")
				w.WriteHeader(206)
				b, _ := json.Marshal(apps[:1])
				w.Write(b)
				return
			}
			b, _ := json.Marshal(apps[1:])
			w.Write(b)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAPIContract(t *testing.T) {
	t.Setenv("HEROKU_API_KEY", "test-key")
	src := API{BaseURL: fakeHeroku(t).URL}
	app := adaptertest.Source(t, src, "heroku:acme-api@acme/api#production", fixtureSecrets...)
	if app.Source.Kind != Kind || app.Source.ID != appID || app.Region != "eu" || app.Extra["live"] != "1" {
		t.Errorf("origin: %+v region %q", app.Source, app.Region)
	}
	web := app.Component("web")
	if web == nil || web.Kind != model.KindService || web.Instances != 2 || web.MemoryMB != 1024 || web.HTTPPort != WebPort || web.Command != "bundle exec puma -C config/puma.rb" {
		t.Fatalf("web: %+v", web)
	}
	if g := web.Build.Git; g.Repo != "acme/api" || g.Branch != "production" || g.URL != "https://github.com/acme/api.git" || g.DeployOnPush || !g.DeployOnPushUnknown {
		t.Errorf("git: %+v", g)
	}
	if web.Build.Buildpack != "heroku/nodejs,heroku/ruby" || web.Build.Dockerfile != "" {
		t.Errorf("buildpacks in ordinal order: %+v", web.Build)
	}
	if w := app.Component("worker"); w == nil || w.Kind != model.KindWorker || w.MemoryMB != 512 {
		t.Errorf("worker: %+v", w)
	}
	if r := app.Component("release"); r == nil || r.Trigger != model.TriggerPreDeploy || r.Command != "bin/rails db:migrate" {
		t.Errorf("release phase from the slug's process_types: %+v", r)
	}
	if app.Component("console") != nil || app.Extra["scaled_to_zero"] != "console" {
		t.Error("a process type scaled to 0 must be left out")
	}
	if got := strings.Join(app.SecretNames(), ","); got != "DATABASE_URL,PAPERTRAIL_API_TOKEN,RAILS_ENV,REDIS_URL,SECRET_KEY_BASE" {
		t.Errorf("secrets: %s", got)
	}
	for _, e := range app.AllEnv() {
		if !e.FromSource {
			t.Errorf("%s: config vars are read from Heroku at apply", e.Key)
		}
	}
	if len(app.Databases) != 2 || app.Databases[0].Engine != model.EnginePostgres || !app.Databases[0].Managed || app.Databases[1].Engine != model.EngineRedis {
		t.Errorf("databases: %+v", app.Databases)
	}
	if app.Extra["scheduler"] != "1" || app.Extra["addons"] != "papertrail:choklad" || app.Extra["eco"] != "worker" || app.Extra["needs_repo"] != "" {
		t.Errorf("extra: %v", app.Extra)
	}
	if len(app.Domains) != 1 || app.Domains[0].Name != "api.example.com" {
		t.Errorf("only custom domains: %+v", app.Domains)
	}
	if _, err := (compose.Runtime{}).Generate(app, runtimes.Options{}); err != nil {
		t.Errorf("compose: %v", err)
	}
}

func TestAPIWithoutRepo(t *testing.T) {
	t.Setenv("HEROKU_API_KEY", "test-key")
	app, err := API{BaseURL: fakeHeroku(t).URL}.Load(context.Background(), "heroku:acme-api")
	if err != nil {
		t.Fatal(err)
	}
	if app.Extra["needs_repo"] != "1" || app.Component("web").Build.Git.URL != "https://git.heroku.com/acme-api.git" {
		t.Errorf("no repo: %v %+v", app.Extra, app.Component("web").Build.Git)
	}
}

func TestSecretValues(t *testing.T) {
	t.Setenv("HEROKU_API_KEY", "test-key")
	src := API{BaseURL: fakeHeroku(t).URL}
	app, err := src.Load(context.Background(), "heroku:acme-api")
	if err != nil {
		t.Fatal(err)
	}
	var reader sources.SecretReader = src
	vals, err := reader.SecretValues(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 5 || vals["SECRET_KEY_BASE"] != "acme-fixture-secret-key-base" {
		t.Errorf("values: %d keys", len(vals))
	}
	// Only variables the model asks for.
	app.Env = app.Env[:1]
	vals, _ = reader.SecretValues(context.Background(), app)
	if len(vals) != 1 {
		t.Errorf("want only the model's FromSource keys, got %d", len(vals))
	}
}

func TestList(t *testing.T) {
	t.Setenv("HEROKU_API_KEY", "test-key")
	apps, err := API{BaseURL: fakeHeroku(t).URL}.List(context.Background())
	if err != nil || len(apps) != 2 {
		t.Fatalf("list (two pages): %v %+v", err, apps)
	}
	if apps[0].Ref != "heroku:acme-api" || !strings.Contains(apps[0].Detail, "eu") || !strings.Contains(apps[1].Detail, "container") {
		t.Errorf("refs: %+v", apps)
	}
}

func TestTokenErrors(t *testing.T) {
	srv := fakeHeroku(t)
	t.Setenv("HEROKU_API_KEY", "")
	if _, err := (API{BaseURL: srv.URL}).Load(context.Background(), "heroku:acme-api"); err == nil || !strings.Contains(err.Error(), "HEROKU_API_KEY") {
		t.Errorf("missing: %v", err)
	}
	t.Setenv("HEROKU_API_KEY", "bad-key-value")
	_, err := API{BaseURL: srv.URL}.Load(context.Background(), "heroku:acme-api")
	if err == nil || !strings.Contains(err.Error(), "HEROKU_API_KEY") || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "bad-key-value") {
		t.Errorf("refused: %v", err)
	}
	if _, ok := err.(interface{ Hint() string }); !ok {
		t.Error("token errors carry a hint")
	}
}

func TestParseRef(t *testing.T) {
	for ref, want := range map[string][3]string{
		"heroku:acme":                                {"acme", "", ""},
		"heroku:acme@acme/web#dev":                   {"acme", "acme/web", "dev"},
		"heroku:acme@git@github.com:acme/web.git#v2": {"acme", "git@github.com:acme/web.git", "v2"},
	} {
		a, r, b := ParseRef(ref)
		if [3]string{a, r, b} != want {
			t.Errorf("%s: %q %q %q", ref, a, r, b)
		}
	}
}

func TestGitSource(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:acme/web.git":                "https://github.com/acme/web.git",
		"https://user:tok3n@gitlab.com/acme/web.git": "https://gitlab.com/acme/web.git",
		"ssh://git@git.example.com:2222/acme/web":    "https://git.example.com/acme/web.git",
		"acme/web":                           "https://github.com/acme/web.git",
		"https://github.com/acme/web":        "https://github.com/acme/web.git",
		"https://bitbucket.org/acme/web.git": "https://bitbucket.org/acme/web.git",
	} {
		g := GitSource(in, "")
		if g == nil || g.URL != want {
			t.Errorf("%s: %+v", in, g)
		}
		if g != nil && strings.Contains(g.URL, "tok3n") {
			t.Errorf("%s: credentials kept", in)
		}
	}
	if GitSource("", "") != nil || GitSource("not a repo", "") != nil {
		t.Error("garbage must give nil")
	}
}

func TestMemory(t *testing.T) {
	for size, want := range map[string]int{"eco": 512, "Standard-2X": 1024, "performance-l": 14336, "dyno-2c-8gb": 8192, "": 512} {
		if got, _, ok := Memory(size); !ok || got != want {
			t.Errorf("%s: %d", size, got)
		}
	}
	if _, _, ok := Memory("mystery-9x"); ok {
		t.Error("unknown sizes aren't guessed")
	}
}

// copyFixture copies testdata/heroku/<name> into a temp dir outside any git repo.
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("..", "..", "..", "testdata", "heroku", name)
	dst := filepath.Join(t.TempDir(), name)
	os.MkdirAll(dst, 0o755)
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(src, e.Name()))
		os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644)
	}
	return dst
}

func gitInit(t *testing.T, root, remote, branch string) {
	t.Helper()
	os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644)
	os.WriteFile(filepath.Join(root, ".git", "config"), []byte("[core]\n\tbare = false\n[remote \"heroku\"]\n\turl = https://git.heroku.com/acme-web.git\n[remote \"origin\"]\n\turl = "+remote+"\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n[branch \""+branch+"\"]\n\tremote = origin\n"), 0o644)
}

func TestRepoContract(t *testing.T) {
	dir := copyFixture(t, "acme-web")
	app := adaptertest.Source(t, Repo{}, filepath.Join(dir, "app.json"))
	if app.Name != "acme-web" || app.Source.Kind != Kind || app.Extra["live"] != "" {
		t.Errorf("app: %q %+v", app.Name, app.Source)
	}
	web := app.Component("web")
	if web.Kind != model.KindService || web.Instances != 2 || web.MemoryMB != 1024 || web.Command != "node server.js" || web.Build.Buildpack != "heroku/nodejs" {
		t.Errorf("web: %+v", web)
	}
	// No git checkout: app.json's repository.
	if g := web.Build.Git; g == nil || g.URL != "https://github.com/acme/web.git" || g.Branch != "main" || !g.DeployOnPushUnknown {
		t.Errorf("repository from app.json: %+v", g)
	}
	if w := app.Component("worker"); w.Kind != model.KindWorker || w.MemoryMB != 512 || w.Instances != 1 {
		t.Errorf("worker: %+v", w)
	}
	if app.Component("clock") != nil {
		t.Error("clock is scaled to 0 in app.json")
	}
	if r := app.Component("release"); r.Trigger != model.TriggerPreDeploy || r.Command != "npm run migrate" {
		t.Errorf("release: %+v", r)
	}
	if p := app.Component("postdeploy"); p == nil || p.Trigger != model.TriggerManual || p.Command != "npm run seed" {
		t.Errorf("postdeploy runs once at app creation, so it's a manual job: %+v", p)
	}
	if got := strings.Join(app.SecretNames(), ","); got != "DATABASE_URL,REDIS_URL,SESSION_SECRET,STRIPE_KEY" {
		t.Errorf("secrets: %s", got)
	}
	if app.Extra["optional_env"] != "SENTRY_DSN" || app.Extra["scheduler"] != "1" || app.Extra["addons"] != "sendgrid:starter" {
		t.Errorf("extra: %v", app.Extra)
	}
	if len(app.Databases) != 2 || app.Databases[0].Version != "16" || !app.Databases[0].Managed {
		t.Errorf("databases: %+v", app.Databases)
	}
	if _, ok := sources.Source(Repo{}).(sources.SecretReader); ok {
		t.Error("a repo can't read secret values")
	}
	if _, err := (compose.Runtime{}).Generate(app, runtimes.Options{}); err != nil {
		t.Errorf("compose: %v", err)
	}
}

func TestRepoGitRemote(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "services", "acme-web")
	os.MkdirAll(dir, 0o755)
	src := copyFixture(t, "acme-web")
	for _, f := range []string{"app.json", "Procfile"} {
		data, _ := os.ReadFile(filepath.Join(src, f))
		os.WriteFile(filepath.Join(dir, f), data, 0o644)
	}
	gitInit(t, root, "git@github.com:acme/monorepo.git", "deploy")
	app, err := Repo{}.Load(context.Background(), filepath.Join(dir, "Procfile"))
	if err != nil {
		t.Fatal(err)
	}
	b := app.Component("web").Build
	if b.Git.URL != "https://github.com/acme/monorepo.git" || b.Git.Branch != "deploy" || b.SourceDir != "services/acme-web" {
		t.Errorf("the checkout's origin (not the heroku remote), branch and subdirectory: %+v %+v", b, b.Git)
	}
}

func TestRepoHerokuYML(t *testing.T) {
	dir := copyFixture(t, "acme-docker")
	app := adaptertest.Source(t, Repo{}, filepath.Join(dir, "heroku.yml"))
	if app.Name != "acme-docker" || app.Extra["needs_repo"] != "1" {
		t.Errorf("no repo anywhere: %q %v", app.Name, app.Extra)
	}
	web, worker, rel := app.Component("web"), app.Component("worker"), app.Component("release")
	if web.Build.Dockerfile != "Dockerfile" || web.Command != "bundle exec puma -C config/puma.rb" {
		t.Errorf("web: %+v", web)
	}
	if worker.Build.Dockerfile != "worker/Dockerfile" || worker.Build.SourceDir != "worker" || worker.Command != "python myworker.py" {
		t.Errorf("worker: %+v", worker.Build)
	}
	if rel.Trigger != model.TriggerPreDeploy || rel.Command != "./bin/release-tasks.sh" || rel.Build.Dockerfile != "Dockerfile" {
		t.Errorf("release: %+v", rel)
	}
	var build, run bool
	for _, e := range app.Env {
		build = build || (e.Key == "RAILS_ENV" && e.Scope == model.ScopeBuild)
		run = run || (e.Key == "S3_BUCKET" && e.Value == "acme-uploads")
	}
	if !build || !run || !app.HasEnv("DATABASE_URL") {
		t.Errorf("env: %+v", app.Env)
	}
}

func TestRepoMatch(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(content), 0o644)
		return p
	}
	expo := write("app.json", `{"expo": {"name": "acme"}}`)
	if (Repo{}).Match(expo) {
		t.Error("an Expo app.json isn't a Heroku one")
	}
	proc := write("Procfile", "web: node server.js\n")
	if !(Repo{}).Match(proc) {
		t.Error("a plain Procfile marks a Heroku-style repo")
	}
	write("render.yaml", "services: []\n")
	if (Repo{}).Match(proc) {
		t.Error("a Procfile next to render.yaml belongs to the render source")
	}
	if (Repo{}).Match(dir) || (Repo{}).Match(write("other.json", `{"env": {}}`)) {
		t.Error("directories and other files never match")
	}
}

func TestParseProcfile(t *testing.T) {
	got := ParseProcfile("# c\nweb: bundle exec puma -p $PORT\n\nworker:sidekiq -C x.yml\nnot a line\n")
	if len(got) != 2 || got["web"] != "bundle exec puma -p $PORT" || got["worker"] != "sidekiq -C x.yml" {
		t.Errorf("%v", got)
	}
}

// A data add-on's database says which config var carries its connection, so --databases move
// rewires it and dbenv.Infer doesn't add a second database for the same DATABASE_URL.
func TestAddonDatabaseEnvKeys(t *testing.T) {
	t.Setenv("HEROKU_API_KEY", "test-key")
	api, err := API{BaseURL: fakeHeroku(t).URL}.Load(context.Background(), "heroku:acme-api")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := Repo{}.Load(context.Background(), filepath.Join(copyFixture(t, "acme-web"), "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, app := range map[string]*model.App{"api": api, "repo": repo} {
		want := map[model.Engine]string{model.EnginePostgres: "DATABASE_URL", model.EngineRedis: "REDIS_URL"}
		for _, d := range app.Databases {
			if d.EnvKeys["url"] != want[d.Engine] {
				t.Errorf("%s: %s env keys: %v", name, d.Name, d.EnvKeys)
			}
		}
		n := len(app.Databases)
		if d := dbenv.Infer(app, nil); d != nil || len(app.Databases) != n {
			t.Errorf("%s: a second database inferred for the add-on's variable: %+v", name, d)
		}
		dbenv.Move(app)
		for _, e := range app.AllEnv() {
			if e.Key == "DATABASE_URL" && (e.Secret || len(e.Bindings) != 1) {
				t.Errorf("%s: DATABASE_URL not rewired on move: %+v", name, e)
			}
		}
	}
}
