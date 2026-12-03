package netlify

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/model"
	composert "github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo/gittest"
)

const (
	shopID = "0f6a1c2e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	docsID = "9e8d7c6b-5a4f-4e3d-9c2b-1a0f9e8d7c6b"
)

var secretValues = []string{"acme-db-pass-123", "acme-sentry-tok-456", "acme-stripe-dev-789"}

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "..", "testdata", "netlify"}, parts...)...)
}

// fakeAPI serves the documented responses from testdata/netlify/api. It requires the token,
// and pages the site list one site per page with a Link rel="next" header.
func fakeAPI(t *testing.T) *httptest.Server {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(testdata("api", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer nf-test-token" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"code":401,"message":"Access Denied"}`))
			return
		}
		q := r.URL.Query()
		var body []byte
		switch p := r.URL.Path; {
		case p == "/sites/"+shopID:
			body = read("site-shop.json")
		case p == "/sites/"+docsID:
			body = read("site-docs.json")
		case p == "/sites":
			sites := []string{string(read("site-shop.json")), string(read("site-docs.json"))}
			if n := q.Get("name"); n != "" { // a substring filter, as far as the docs say
				var keep []string
				for _, s := range sites {
					if strings.Contains(s, `"name": "`+n) {
						keep = append(keep, s)
					}
				}
				sites = keep
			}
			if q.Get("page") == "1" && len(sites) > 1 {
				w.Header().Set("Link", `<`+r.URL.Path+`?page=2&per_page=100>; rel="next"`)
				body = []byte("[" + sites[0] + "]")
			} else if q.Get("page") == "2" && len(sites) > 1 {
				body = []byte("[" + sites[1] + "]")
			} else {
				body = []byte("[" + strings.Join(sites, ",") + "]")
			}
		case p == "/accounts/acct_acme/env" && q.Get("site_id") == shopID:
			body = read("env-shop.json")
		case p == "/sites/"+shopID+"/forms":
			body = read("forms-shop.json")
		case p == "/sites/"+shopID+"/traffic_splits":
			body = read("splits-shop.json")
		case p == "/accounts/acct_acme/env", strings.HasPrefix(p, "/sites/"+docsID+"/"):
			body = []byte(`[]`)
		}
		if body == nil {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":404,"message":"Not Found"}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func apiSource(t *testing.T) *APISource {
	t.Helper()
	t.Setenv(TokenEnv, "nf-test-token")
	return &APISource{BaseURL: fakeAPI(t).URL}
}

func TestAPIContract(t *testing.T) {
	adaptertest.Source(t, apiSource(t), "netlify:acme-shop", secretValues...)
}

func TestAPINext(t *testing.T) {
	app, err := apiSource(t).Load(context.Background(), "netlify:"+shopID)
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "acme-shop" || app.Source.ID != shopID || app.Source.Kind != Kind || app.Extra["framework"] != "nextjs" {
		t.Errorf("app: %q %+v %v", app.Name, app.Source, app.Extra)
	}
	web := app.Component("web")
	if web == nil || web.Kind != model.KindService || web.HTTPPort != 3000 || web.Command != "npm start" || web.Build.Buildpack != "node-js" || web.Build.Command != "npm run build" {
		t.Fatalf("web: %+v", web)
	}
	if g := web.Build.Git; g.Provider != "github" || g.Repo != "acme/shop" || g.URL != "https://github.com/acme/shop.git" || g.Branch != "main" || !g.DeployOnPush {
		t.Errorf("git: %+v", g)
	}
	env := map[string]model.EnvVar{}
	for _, e := range app.Env {
		env[e.Key] = e
		if !e.Secret || e.Value != "" {
			t.Errorf("API variables are names only: %+v", e)
		}
	}
	if e := env["DATABASE_URL"]; !e.FromSource || e.Scope != model.ScopeBoth {
		t.Errorf("readable var: %+v", e)
	}
	if e := env["SENTRY_AUTH_TOKEN"]; e.Scope != model.ScopeBuild {
		t.Errorf("builds-only var: %+v", e)
	}
	if e := env["STRIPE_SECRET_KEY"]; e.FromSource || e.Scope != model.ScopeRuntime {
		t.Errorf("a secret value can't be read back: %+v", e)
	}
	if _, ok := env["PREVIEW_ONLY"]; ok || len(app.Env) != 4 {
		t.Errorf("only variables with a production value: %+v", app.Env)
	}
	for k, want := range map[string]string{
		"netlify_unreadable_env": "STRIPE_SECRET_KEY",
		"netlify_env_contexts":   "NEXT_PUBLIC_SITE_URL,PREVIEW_ONLY,STRIPE_SECRET_KEY",
		"netlify_env_scopes":     "SENTRY_AUTH_TOKEN (builds),STRIPE_SECRET_KEY (functions)",
		"netlify_forms":          "contact",
		"netlify_split_test":     "set",
		"netlify_scheduled":      "nightly (0 3 * * *)",
		"netlify_functions_dir":  "netlify/functions",
	} {
		if app.Extra[k] != want {
			t.Errorf("extra %s = %q, want %q", k, app.Extra[k], want)
		}
	}
	var doms []string
	for _, d := range app.Domains {
		doms = append(doms, d.Name)
	}
	if strings.Join(doms, ",") != "shop.acme.test,www.shop.acme.test" || !app.Domains[0].Primary || app.Domains[1].Primary {
		t.Errorf("domains: %+v", app.Domains)
	}
}

func TestAPIByNameAndStatic(t *testing.T) {
	app, err := apiSource(t).Load(context.Background(), "netlify:acme-docs")
	if err != nil {
		t.Fatal(err)
	}
	site := app.Component("site")
	if site == nil || site.Kind != model.KindStaticSite || site.OutputDir != "dist" || !strings.HasSuffix(site.Build.Command, " && npm run build") {
		t.Fatalf("site: %+v", app.Components)
	}
	// Netlify installs a package.json's dependencies before the build command; the API doesn't
	// say whether there is one, so the build installs them when there is.
	if !strings.Contains(site.Build.Command, "[ ! -f package.json ] || npm install") {
		t.Errorf("no install before the build: %q", site.Build.Command)
	}
	if g := site.Build.Git; g.Provider != "gitlab" || g.Repo != "acme/docs" || g.Branch != "trunk" || g.DeployOnPush {
		t.Errorf("gitlab, builds stopped: %+v", g)
	}
	if len(app.Domains) != 0 || len(app.Env) != 0 || app.Extra["netlify_forms"] != "" {
		t.Errorf("docs: %+v %+v %v", app.Domains, app.Env, app.Extra)
	}
	if _, err := apiSource(t).Load(context.Background(), "netlify:acme"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("a name filter match isn't an exact match: %v", err)
	}
}

func TestAPIErrors(t *testing.T) {
	src := apiSource(t)
	t.Setenv(TokenEnv, "nope")
	if _, err := src.Load(context.Background(), "netlify:"+shopID); err == nil || !strings.Contains(err.Error(), TokenEnv) || err.(*APIError).Hint() == "" {
		t.Errorf("401 must name %s: %v", TokenEnv, err)
	}
	t.Setenv(TokenEnv, "")
	if _, err := src.Load(context.Background(), "netlify:acme-shop"); err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Errorf("missing token: %v", err)
	}
}

func TestSecretValues(t *testing.T) {
	src := apiSource(t)
	app, err := src.Load(context.Background(), "netlify:acme-shop")
	if err != nil {
		t.Fatal(err)
	}
	vals, err := src.SecretValues(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if vals["DATABASE_URL"] != "postgres://acme:acme-db-pass-123@db.acme.test:5432/shop" || vals["NEXT_PUBLIC_SITE_URL"] != "https://shop.acme.test" || vals["SENTRY_AUTH_TOKEN"] != "acme-sentry-tok-456" {
		t.Errorf("production values: %d keys", len(vals))
	}
	if _, ok := vals["STRIPE_SECRET_KEY"]; ok {
		t.Error("a secret value can't be read")
	}
}

func TestList(t *testing.T) {
	apps, err := apiSource(t).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].Ref != "netlify:"+shopID || apps[0].Detail != "next, acme/shop@main, shop.acme.test" || apps[1].Detail != "vite, acme/docs@trunk" {
		t.Errorf("apps (two pages): %+v", apps)
	}
}

// ---- netlify.toml ----

// repoWith copies a fixture (with its subdirectories) into a git repo.
func repoWith(t *testing.T, fixture string) string {
	t.Helper()
	root := t.TempDir()
	gittest.Init(t, root, "git@github.com:acme/web.git", "main")
	dir := filepath.Join(root, fixture)
	err := filepath.WalkDir(testdata(fixture), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(testdata(fixture), p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTOMLContract(t *testing.T) {
	adaptertest.Source(t, tomlFile{}, filepath.Join(repoWith(t, "next-app"), "netlify.toml"))
}

func TestTOMLNext(t *testing.T) {
	app, err := tomlFile{}.Load(context.Background(), filepath.Join(repoWith(t, "next-app"), "netlify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "shop" || app.Extra["framework"] != "nextjs" || app.Source.Kind != Kind {
		t.Errorf("app: %q %v", app.Name, app.Extra)
	}
	web := app.Component("web")
	if web == nil || web.Command != "npm start" || web.Build.SourceDir != "next-app" || web.Build.Git.Repo != "acme/web" || !web.Build.Git.DeployOnPush {
		t.Fatalf("web: %+v", web)
	}
	if web.Build.Command != "npm run build:prod" {
		t.Errorf("[context.production] overrides the build command: %q", web.Build.Command)
	}
	for k, want := range map[string]string{
		"netlify_toml":                "set",
		"netlify_plugins":             "@netlify/plugin-lighthouse",
		"netlify_routing":             "headers,redirects",
		"netlify_redirect_conditions": "Country",
		"netlify_proxies":             "/api/legacy/* -> legacy.acme.test",
		"netlify_functions":           "netlify/functions/",
		"netlify_scheduled":           "nightly (0 3 * * *),report (@daily)",
		"netlify_edge_functions":      "netlify/edge-functions/,[[edge_functions]] in netlify.toml",
		"netlify_image_cdn":           "netlify.toml [images]",
		"netlify_contexts":            "deploy-preview",
	} {
		if app.Extra[k] != want {
			t.Errorf("extra %s = %q, want %q", k, app.Extra[k], want)
		}
	}
	if len(app.Env) != 1 || app.Env[0].Key != "NEXT_TELEMETRY_DISABLED" || app.Env[0].Value != "1" || app.Env[0].Scope != model.ScopeBuild {
		t.Errorf("only [build.environment], build-time: %+v", app.Env)
	}
}

func TestTOMLStaticSPA(t *testing.T) {
	app, err := tomlFile{}.Load(context.Background(), filepath.Join(repoWith(t, "vite-spa"), "netlify.toml"))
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
	for _, k := range []string{"netlify_routing", "netlify_functions", "netlify_edge_functions", "netlify_plugins", "netlify_adapter"} {
		if app.Extra[k] != "" {
			t.Errorf("%s set on a plain SPA: %q", k, app.Extra[k])
		}
	}
	if _, err := ParseTOML([]byte(``), "netlify.toml", nil); err == nil || !strings.Contains(err.Error(), "origin remote") {
		t.Errorf("needs a remote: %v", err)
	}
}

// A plain site with no build: base set in the file, a _redirects file, an Astro adapter.
func TestTOMLBaseRedirectsAdapter(t *testing.T) {
	root := t.TempDir()
	gittest.Init(t, root, "git@github.com:acme/web.git", "main")
	for name, content := range map[string]string{
		"netlify.toml":            "[build]\n  base = \"site\"\n",
		"site/index.html":         "<h1>acme</h1>",
		"site/_redirects":         "# comment\n/docs/*  /guide/:splat  301!\n/app/*  /app/index.html  200\n/  /fr  302  Language=fr\n/*  /index.html  200\n",
		"astro/netlify.toml":      "[build]\n  command = \"astro build\"\n  publish = \"dist\"\n",
		"astro/package.json":      `{"name":"acme-blog","dependencies":{"astro":"5","@astrojs/netlify":"6"}}`,
		"astro/package-lock.json": `{}`,
		"hugo/netlify.toml":       "[build]\n  publish = \"public\"\n",
		"hugo/hugo.toml":          "title = 'acme'\n",
		"bad/netlify.toml":        "[build\n",
		"proxy/netlify.toml":      "[[redirects]]\n  from = \"/api/*\"\n  to = \"https://api.acme.test/:splat\"\n  status = 200\n  signed = \"API_SIGNATURE_TOKEN\"\n",
		"proxy/public/_headers":   "/*\n  X-Frame-Options: DENY\n",
		"envref/netlify.toml":     "[build.environment]\n  API = \"${API_URL}\"\n",
	} {
		p := filepath.Join(root, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	load := func(rel string) *model.App {
		t.Helper()
		app, err := tomlFile{}.Load(context.Background(), filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	app := load("netlify.toml")
	site := app.Component("site")
	if site.Build.SourceDir != "site" || site.OutputDir != "." || site.Build.Command != "" || site.CatchAll != "index.html" {
		t.Errorf("base dir, no build: %+v", site)
	}
	if app.Extra["netlify_routing"] != "redirects,rewrites" || app.Extra["netlify_redirect_conditions"] != "Language" {
		t.Errorf("_redirects: %v", app.Extra)
	}
	astro := load("astro/netlify.toml")
	if astro.Extra["netlify_adapter"] != "astro" || astro.Component("site").OutputDir != "dist" {
		t.Errorf("astro: %v %+v", astro.Extra, astro.Components)
	}
	hugo := load("hugo/netlify.toml")
	if hugo.Extra["static_toolchain"] != "hugo" || hugo.Component("site").Build.Command != "hugo" {
		t.Errorf("hugo: %v %+v", hugo.Extra, hugo.Components)
	}
	proxy := load("proxy/netlify.toml")
	if proxy.Extra["netlify_proxies"] != "/api/* (signed),/api/* -> api.acme.test" || proxy.Extra["netlify_routing"] != "headers" {
		t.Errorf("proxy: %v", proxy.Extra)
	}
	if e := load("envref/netlify.toml").Env; len(e) != 1 || !e[0].Secret || e[0].Value != "" {
		t.Errorf("${...} isn't expanded by Netlify: %+v", e)
	}
	if _, err := (tomlFile{}).Load(context.Background(), filepath.Join(root, "bad", "netlify.toml")); err == nil {
		t.Error("invalid TOML")
	}
}

// TestDeployable runs the compose runtime on the API's Next.js site and the static SPA.
func TestDeployable(t *testing.T) {
	app, err := apiSource(t).Load(context.Background(), "netlify:acme-shop")
	if err != nil {
		t.Fatal(err)
	}
	b := adaptertest.Runtime(t, composert.Runtime{}, app)
	for _, f := range b.Files {
		for _, v := range secretValues {
			if strings.Contains(string(f.Content), v) {
				t.Errorf("a secret value reached %s", f.Path)
			}
		}
	}
	spa, err := tomlFile{}.Load(context.Background(), filepath.Join(repoWith(t, "vite-spa"), "netlify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sb := adaptertest.Runtime(t, composert.Runtime{}, spa)
	for _, f := range sb.Files {
		if f.Path == "Caddyfile.tmpl" && !strings.Contains(string(f.Content), "file_server") {
			t.Errorf("the static site isn't served:\n%s", f.Content)
		}
	}
}

// _redirects puts query parameters between from and to ("/store id=:id /blog/:id 301"): the
// target is the token after them, so a proxy written that way is still a proxy.
func TestRedirectsFileQueryParams(t *testing.T) {
	p := filepath.Join(t.TempDir(), "_redirects")
	if err := os.WriteFile(p, []byte("/api/*  q=:q  https://api.acme.test/:splat  200\n/store id=:id  /blog/:id  301\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rules := parseRedirectsFile(p)
	if len(rules) != 2 || rules[0].To != "https://api.acme.test/:splat" || rules[1].To != "/blog/:id" {
		t.Fatalf("rules: %+v", rules)
	}
	spec := &Spec{Extra: map[string]string{}}
	classifyRoutes(rules, false, spec)
	if spec.Extra["netlify_proxies"] != "/api/* -> api.acme.test" || spec.Extra["netlify_routing"] != "redirects" {
		t.Errorf("extra: %v", spec.Extra)
	}
}

// A package.json with no lockfile: npm ci refuses to run without package-lock.json, so the
// build installs with npm install (as Netlify does).
func TestTOMLNoLockfile(t *testing.T) {
	root := t.TempDir()
	gittest.Init(t, root, "git@github.com:acme/web.git", "main")
	for name, content := range map[string]string{
		"netlify.toml": "[build]\n  command = \"npm run build\"\n  publish = \"dist\"\n",
		"package.json": `{"name":"acme-web","dependencies":{"vite":"5"}}`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app, err := tomlFile{}.Load(context.Background(), filepath.Join(root, "netlify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := app.Component("site").Build.Command
	if strings.Contains(cmd, "npm ci") || !strings.Contains(cmd, "npm install && npm run build") {
		t.Errorf("no package-lock.json, so not npm ci: %q", cmd)
	}
}
