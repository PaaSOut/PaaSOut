package gotchas

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
	"github.com/hillelcoren/paasout/internal/sources/netlify"
)

func netlifyTOML(t *testing.T, dir string) *model.App {
	t.Helper()
	p := filepath.Join(dir, "netlify.toml")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	repo := &gitinfo.Repo{Root: dir, Source: &model.GitSource{Provider: "github", Repo: "acme/web", URL: "https://github.com/acme/web.git", Branch: "main"}}
	app, err := netlify.ParseTOML(data, p, repo)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func netlifyFixture(name string) string {
	return filepath.Join("..", "..", "testdata", "netlify", name)
}

func TestNetlifyRules(t *testing.T) {
	next := byRule(Check(Input{App: netlifyTOML(t, netlifyFixture("next-app")), Runtime: "compose", RepoDir: netlifyFixture("next-app")}))
	spa := byRule(Check(Input{App: netlifyTOML(t, netlifyFixture("vite-spa")), Runtime: "compose", RepoDir: netlifyFixture("vite-spa")}))
	for _, c := range []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"netlify-functions", next, Blocker},
		{"netlify-forms", next, Warning},
		{"netlify-identity", next, Warning},
		{"netlify-blobs", next, Warning},
		{"netlify-image-cdn", next, Warning},
		{"netlify-build-plugins", next, Warning},
		{"netlify-redirects", next, Warning},
		{"netlify-deploy-previews", next, Info},
		{"netlify-system-env", next, Warning},
		{"netlify-toml-only", next, Warning},
		{"deploy-on-push", next, Info},
		{"netlify-deploy-previews", spa, Info},
		{"netlify-toml-only", spa, Warning},
		{"static-sites", spa, Info},
	} {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	for _, r := range []string{"netlify-functions", "netlify-forms", "netlify-identity", "netlify-blobs", "netlify-image-cdn", "netlify-split-testing",
		"netlify-build-plugins", "netlify-redirects", "netlify-env-contexts", "netlify-system-env", "netlify-adapter", "netlify-static-toolchain", "netlify-base-dir"} {
		if _, ok := spa[r]; ok {
			t.Errorf("%s fired on the vite SPA", r)
		}
	}

	// From the API: no checkout, builds stopped.
	git := &model.GitSource{Repo: "acme/x", URL: "https://github.com/acme/x.git", Branch: "main"}
	app, err := netlify.Translate(&netlify.Spec{Name: "acme", Framework: "sveltekit", Git: git, Extra: map[string]string{
		"netlify_api": "set", "netlify_unreadable_env": "STRIPE_SECRET_KEY", "netlify_env_contexts": "API_URL",
		"netlify_split_test": "set", "netlify_forms": "contact", "netlify_redirect_conditions": "Role",
	}})
	if err != nil {
		t.Fatal(err)
	}
	api := byRule(Check(Input{App: app}))
	for rule, want := range map[string]Severity{
		"netlify-env-contexts": Warning, "netlify-split-testing": Warning, "netlify-forms": Warning, "netlify-identity": Warning,
		"netlify-functions": Info, "netlify-system-env": Info, "netlify-adapter": Warning, "netlify-base-dir": Info,
	} {
		if api[rule] != want {
			t.Errorf("API %s: got %q, want %q", rule, api[rule], want)
		}
	}
	for _, r := range []string{"netlify-deploy-previews", "netlify-toml-only", "netlify-build-plugins", "netlify-static-toolchain"} {
		if _, ok := api[r]; ok {
			t.Errorf("%s fired on the API site", r)
		}
	}
	hugo, _ := netlify.Translate(&netlify.Spec{Name: "acme", Framework: "hugo", Git: git})
	if byRule(Check(Input{App: hugo}))["netlify-static-toolchain"] != Warning {
		t.Error("hugo toolchain")
	}

	// An API analysis with --repo finds functions in Netlify's default directories.
	withRepo := byRule(Check(Input{App: app, RepoDir: netlifyFixture("next-app")}))
	if withRepo["netlify-functions"] != Blocker {
		t.Errorf("functions in the checkout: %q", withRepo["netlify-functions"])
	}

	// ... and in the functions directory the site's build settings name.
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "api", "hello.mjs"), []byte("export default () => new Response('hi')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	custom, _ := netlify.Translate(&netlify.Spec{Name: "acme", Git: git, Extra: map[string]string{"netlify_api": "set", "netlify_functions_dir": "api"}})
	if got := byRule(Check(Input{App: custom, RepoDir: repo}))["netlify-functions"]; got != Blocker {
		t.Errorf("functions in the site's functions directory: %q", got)
	}
}
