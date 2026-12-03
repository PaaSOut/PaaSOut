package vercel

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

var secretValues = []string{"acme-db-pass-123", "acme-cron-s3cret", "eyJ2IjoiZW5jcnlwdGVkIn0="}

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "..", "testdata", "vercel"}, parts...)...)
}

// fakeAPI serves the documented REST responses from testdata/vercel/api. It requires the
// token and, for the team, teamId=team_acme.
func fakeAPI(t *testing.T) *httptest.Server {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(testdata("api", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var decrypted map[string]json.RawMessage
	_ = json.Unmarshal(read("env-decrypted.json"), &decrypted)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer vc-test-token" {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"Not authorized"}}`))
			return
		}
		if r.URL.Query().Get("teamId") != "team_acme" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Project not found"}}`))
			return
		}
		p := r.URL.Path
		var body []byte
		switch {
		case p == "/v9/projects/acme-shop" || p == "/v9/projects/prj_acmeshop":
			body = read("project-next.json")
		case p == "/v9/projects/acme-docs" || p == "/v9/projects/prj_acmedocs":
			body = read("project-vite.json")
		case p == "/v10/projects/prj_acmeshop/env":
			body = read("env.json")
		case p == "/v10/projects/prj_acmedocs/env":
			body = []byte(`{"envs":[]}`)
		case strings.HasPrefix(p, "/v1/projects/prj_acmeshop/env/"):
			body = decrypted[strings.TrimPrefix(p, "/v1/projects/prj_acmeshop/env/")]
		case p == "/v9/projects/prj_acmeshop/domains":
			body = read("domains.json")
		case p == "/v9/projects/prj_acmedocs/domains":
			body = []byte(`{"domains":[],"pagination":{"count":0,"next":null,"prev":null}}`)
		case p == "/v10/projects":
			body = read("projects.json")
		}
		if body == nil {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Not found"}}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func apiSource(t *testing.T) *APISource {
	t.Helper()
	t.Setenv(TokenEnv, "vc-test-token")
	t.Setenv(TeamIDEnv, "team_acme")
	return &APISource{BaseURL: fakeAPI(t).URL}
}

func TestAPIContract(t *testing.T) {
	adaptertest.Source(t, apiSource(t), "vercel:acme-shop", secretValues...)
}

func TestAPINext(t *testing.T) {
	app, err := apiSource(t).Load(context.Background(), "vercel:acme-shop")
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "acme-shop" || app.Source.ID != "prj_acmeshop" || app.Extra["framework"] != "nextjs" {
		t.Errorf("app: %q %+v %v", app.Name, app.Source, app.Extra)
	}
	web := app.Component("web")
	if web == nil || web.Kind != model.KindService || web.HTTPPort != 3000 || web.Command != "npm start" || web.Build.Dockerfile != "" || web.Build.Buildpack != "node-js" {
		t.Fatalf("web: %+v", web)
	}
	if g := web.Build.Git; g.Repo != "acme/shop" || g.Branch != "main" || !g.DeployOnPush || web.Build.SourceDir != "apps/shop" {
		t.Errorf("git: %+v %q", g, web.Build.SourceDir)
	}
	var crons []string
	for _, c := range app.ComponentsOf(model.KindJob) {
		crons = append(crons, c.Name+"@"+c.Schedule)
		if c.Trigger != model.TriggerSchedule || c.Build.Key() != web.Build.Key() || !strings.Contains(c.Command, "http://web:3000/api/cron/") || strings.Contains(c.Command, "$") {
			t.Errorf("cron job: %+v", c)
		}
		if !strings.Contains(c.Command, "process.env.CRON_SECRET") {
			t.Errorf("the project has CRON_SECRET: the job must send it: %s", c.Command)
		}
	}
	if strings.Join(crons, ",") != "cron-api-cron-cleanup@0 4 * * *,cron-api-cron-digest@30 8 * * 1" {
		t.Errorf("crons: %v", crons)
	}
	env := map[string]model.EnvVar{}
	for _, e := range app.Env {
		env[e.Key] = e
	}
	if e := env["NEXT_PUBLIC_SITE_URL"]; e.Secret || e.Value != "https://shop.acme.test" || !e.InBuild() {
		t.Errorf("plain production var: %+v", e)
	}
	if e := env["DATABASE_URL"]; !e.Secret || !e.FromSource || e.Value != "" {
		t.Errorf("encrypted var: %+v", e)
	}
	if e := env["STRIPE_SECRET_KEY"]; !e.Secret || e.FromSource {
		t.Errorf("sensitive var can't be read: %+v", e)
	}
	for _, k := range []string{"FEATURE_FLAG", "DEBUG", "VERCEL_URL"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s isn't a production variable of the project", k)
		}
	}
	if len(app.Env) != 4 || app.Extra["vercel_unreadable_env"] != "STRIPE_SECRET_KEY" {
		t.Errorf("env: %+v %v", app.Env, app.Extra)
	}
	var doms []string
	for _, d := range app.Domains {
		doms = append(doms, d.Name)
	}
	if strings.Join(doms, ",") != "shop.acme.test,www.shop.acme.test" || !app.Domains[0].Primary {
		t.Errorf("domains: %+v", app.Domains)
	}
	if app.Extra["domain_redirects"] != "old-shop.acme.test->shop.acme.test" {
		t.Errorf("redirects: %v", app.Extra)
	}
}

func TestAPIStatic(t *testing.T) {
	app, err := apiSource(t).Load(context.Background(), "vercel:acme-docs")
	if err != nil {
		t.Fatal(err)
	}
	site := app.Component("site")
	if site == nil || site.Kind != model.KindStaticSite || site.OutputDir != "dist" {
		t.Fatalf("site: %+v", app.Components)
	}
	if !strings.HasSuffix(site.Build.Command, "corepack enable && pnpm install && vite build --mode production") {
		t.Errorf("build command: %q", site.Build.Command)
	}
	if g := site.Build.Git; g.Provider != "gitlab" || g.Repo != "acme/docs" || g.URL != "https://gitlab.com/acme/docs.git" || g.Branch != "trunk" {
		t.Errorf("gitlab link: %+v", g)
	}
}

func TestAPIErrors(t *testing.T) {
	src := apiSource(t)
	t.Setenv(TokenEnv, "nope")
	if _, err := src.Load(context.Background(), "vercel:acme-shop"); err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Errorf("403 must name %s: %v", TokenEnv, err)
	}
	t.Setenv(TokenEnv, "vc-test-token")
	t.Setenv(TeamIDEnv, "")
	if _, err := src.Load(context.Background(), "vercel:acme-shop"); err == nil || !strings.Contains(err.Error(), TeamIDEnv) {
		t.Errorf("404 should suggest %s: %v", TeamIDEnv, err)
	}
	t.Setenv(TokenEnv, "")
	if _, err := src.Load(context.Background(), "vercel:acme-shop"); err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Errorf("missing token: %v", err)
	}
}

func TestSecretValues(t *testing.T) {
	src := apiSource(t)
	app, err := src.Load(context.Background(), "vercel:acme-shop")
	if err != nil {
		t.Fatal(err)
	}
	vals, err := src.SecretValues(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if vals["DATABASE_URL"] != "postgres://acme:acme-db-pass-123@db.acme.test:5432/shop" || vals["CRON_SECRET"] != "acme-cron-s3cret" {
		t.Errorf("decrypted values: %d keys", len(vals))
	}
	if _, ok := vals["STRIPE_SECRET_KEY"]; ok {
		t.Error("a sensitive value can't be read")
	}
}

func TestList(t *testing.T) {
	apps, err := apiSource(t).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].Ref != "vercel:prj_acmeshop" || apps[0].Detail != "nextjs, acme/shop@main" || apps[1].Detail != "vite, acme/docs@trunk" {
		t.Errorf("apps: %+v", apps)
	}
}

// ---- vercel.json ----

func repoWith(t *testing.T, fixture string) string {
	t.Helper()
	root := t.TempDir()
	gittest.Init(t, root, "git@github.com:acme/web.git", "main")
	dir := filepath.Join(root, fixture)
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

func TestJSONContract(t *testing.T) {
	adaptertest.Source(t, jsonFile{}, filepath.Join(repoWith(t, "next-app"), "vercel.json"))
}

func TestJSONNext(t *testing.T) {
	app, err := jsonFile{}.Load(context.Background(), filepath.Join(repoWith(t, "next-app"), "vercel.json"))
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "shop" || app.Extra["framework"] != "nextjs" || app.Region != "iad1" {
		t.Errorf("app: %q %v %q", app.Name, app.Extra, app.Region)
	}
	web := app.Component("web")
	if web.Command != "npm start" || web.Build.SourceDir != "next-app" || web.Build.Git.Repo != "acme/web" {
		t.Errorf("web: %+v", web)
	}
	if app.Extra["vercel_functions"] != "app/api/report/route.ts" || app.Extra["vercel_routing"] != "redirects,headers" || app.Extra["vercel_crons"] != "1" {
		t.Errorf("extra: %v", app.Extra)
	}
	if c := app.Component("cron-api-cron-cleanup"); c == nil || strings.Contains(c.Command, "CRON_SECRET") {
		t.Errorf("cron without a CRON_SECRET in the file: %+v", c)
	}
}

func TestJSONStaticSPA(t *testing.T) {
	app, err := jsonFile{}.Load(context.Background(), filepath.Join(repoWith(t, "vite-spa"), "vercel.json"))
	if err != nil {
		t.Fatal(err)
	}
	site := app.Component("site")
	if site == nil || site.OutputDir != "dist" || site.CatchAll != "index.html" || app.Extra["framework"] != "vite" || app.Name != "acme-dashboard" {
		t.Fatalf("site: %+v %v", app.Components, app.Extra)
	}
	if !strings.Contains(site.Build.Command, "corepack enable && pnpm install --frozen-lockfile && npm run build") {
		t.Errorf("build: %q", site.Build.Command)
	}
	if app.Extra["vercel_routing"] != "" {
		t.Errorf("the SPA rewrite is handled, not a routing note: %v", app.Extra)
	}
	if _, err := ParseJSON([]byte(`{}`), "vercel.json", nil); err == nil || !strings.Contains(err.Error(), "origin remote") {
		t.Errorf("needs a remote: %v", err)
	}
}

func TestCronCommand(t *testing.T) {
	if got := cronCommand("web", "/x'; rm -rf /", true); !strings.Contains(got, `"http://web:3000/"`) {
		t.Errorf("unsafe path not dropped: %s", got)
	}
}

// TestDeployable runs the compose runtime on the Next.js and static apps.
func TestDeployable(t *testing.T) {
	app, err := apiSource(t).Load(context.Background(), "vercel:acme-shop")
	if err != nil {
		t.Fatal(err)
	}
	b := adaptertest.Runtime(t, composert.Runtime{}, app)
	var yml, cron string
	for _, f := range b.Files {
		switch f.Path {
		case "compose.yml":
			yml = string(f.Content)
		case "crontab":
			cron = string(f.Content)
		}
	}
	if !strings.Contains(yml, "PORT: \"3000\"") || !strings.Contains(cron, "0 4 * * *") || !strings.Contains(cron, "run --rm cron-api-cron-cleanup") {
		t.Errorf("compose.yml / crontab:\n%s\n%s", yml, cron)
	}
	for _, v := range secretValues {
		if strings.Contains(yml, v) {
			t.Error("a secret value reached compose.yml")
		}
	}
	site, err := apiSource(t).Load(context.Background(), "vercel:acme-docs")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := composert.Runtime{}.Generate(site, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range sb.Files {
		if f.Path == "Caddyfile.tmpl" && !strings.Contains(string(f.Content), "file_server") {
			t.Errorf("the static site isn't served:\n%s", f.Content)
		}
	}
}

// A package.json with no lockfile: npm ci refuses to run without package-lock.json.
func TestJSONNoLockfile(t *testing.T) {
	root := t.TempDir()
	gittest.Init(t, root, "git@github.com:acme/web.git", "main")
	for name, content := range map[string]string{
		"vercel.json":  `{"outputDirectory":"dist"}`,
		"package.json": `{"name":"acme-web","dependencies":{"vite":"5"}}`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app, err := jsonFile{}.Load(context.Background(), filepath.Join(root, "vercel.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := app.Component("site").Build.Command
	if strings.Contains(cmd, "npm ci") || !strings.Contains(cmd, "npm install && npm run build") {
		t.Errorf("no package-lock.json, so not npm ci: %q", cmd)
	}
}
