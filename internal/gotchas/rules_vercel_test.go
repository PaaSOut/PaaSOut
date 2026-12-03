package gotchas

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
	"github.com/hillelcoren/paasout/internal/sources/vercel"
)

func vercelJSON(t *testing.T, dir string) *model.App {
	t.Helper()
	p := filepath.Join(dir, "vercel.json")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	repo := &gitinfo.Repo{Root: dir, Source: &model.GitSource{Provider: "github", Repo: "acme/web", URL: "https://github.com/acme/web.git", Branch: "main"}}
	app, err := vercel.ParseJSON(data, p, repo)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func vercelFixture(name string) string { return filepath.Join("..", "..", "testdata", "vercel", name) }

func TestVercelRules(t *testing.T) {
	next := byRule(Check(Input{App: vercelJSON(t, vercelFixture("next-app")), Runtime: "compose", RepoDir: vercelFixture("next-app")}))
	spa := byRule(Check(Input{App: vercelJSON(t, vercelFixture("vite-spa")), Runtime: "compose", RepoDir: vercelFixture("vite-spa")}))
	for _, c := range []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"vercel-functions", next, Warning}, // Next.js runs them in its server
		{"vercel-image-optimization", next, Warning},
		{"vercel-standalone", next, Info},
		{"vercel-isr-cache", next, Info},
		{"vercel-cron", next, Info},
		{"vercel-system-env", next, Info},
		{"vercel-routing", next, Warning},
		{"vercel-json-only", next, Warning},
		{"scheduled-jobs", next, Info},
		{"static-sites", spa, Info},
	} {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	for _, r := range []string{"vercel-functions", "vercel-image-optimization", "vercel-standalone", "vercel-isr-cache", "vercel-cron", "vercel-routing", "vercel-adapter", "vercel-static-toolchain", "vercel-framework-unsupported"} {
		if _, ok := spa[r]; ok {
			t.Errorf("%s fired on the vite SPA", r)
		}
	}

	// A static site with Vercel Functions in api/ can't run them: a blocker.
	dir := t.TempDir()
	for name, content := range map[string]string{
		"vercel.json":       `{}`,
		"package.json":      `{"name":"acme-site","devDependencies":{"vite":"6"}}`,
		"api/hello.ts":      `export default function handler() {}`,
		"src/middleware.ts": `export const config = {}`,
	} {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fn := byRule(Check(Input{App: vercelJSON(t, dir), RepoDir: dir}))
	if fn["vercel-functions"] != Blocker {
		t.Errorf("functions on a static site: %q", fn["vercel-functions"])
	}

	// API-only app: other framework flags.
	app, err := vercel.Translate(&vercel.Spec{Name: "acme", Framework: "sveltekit", Git: &model.GitSource{Repo: "acme/x", URL: "https://github.com/acme/x.git", Branch: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	got := byRule(Check(Input{App: app}))
	if got["vercel-adapter"] != Warning || got["vercel-functions"] != Info {
		t.Errorf("sveltekit: %v", got)
	}
	hugo, _ := vercel.Translate(&vercel.Spec{Name: "acme", Framework: "hugo", Git: &model.GitSource{Repo: "acme/x", URL: "https://github.com/acme/x.git", Branch: "main"}})
	if byRule(Check(Input{App: hugo}))["vercel-static-toolchain"] != Warning {
		t.Error("hugo toolchain")
	}
	flask, _ := vercel.Translate(&vercel.Spec{Name: "acme", Framework: "flask", Git: &model.GitSource{Repo: "acme/x", URL: "https://github.com/acme/x.git", Branch: "main"}})
	if byRule(Check(Input{App: flask}))["vercel-framework-unsupported"] != Warning {
		t.Error("flask")
	}
}

func TestVercelCodeChecks(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"vercel.json":    `{}`,
		"package.json":   `{"name":"acme-shop","dependencies":{"next":"15","sharp":"0.33"}}`,
		"next.config.js": `module.exports = { output: "standalone" }`,
		"lib/env.ts":     `export const prod = process.env.VERCEL_ENV === "production"`,
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := vercelJSON(t, dir)
	app.Components[0].Instances = 2
	got := byRule(Check(Input{App: app, RepoDir: dir}))
	if got["vercel-image-optimization"] != Info || got["vercel-standalone"] != Info || got["vercel-system-env"] != Warning || got["vercel-isr-cache"] != Warning {
		t.Errorf("code checks: %v", got)
	}
}
