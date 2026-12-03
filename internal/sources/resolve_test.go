package sources_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/sources"
	_ "github.com/hillelcoren/paasout/internal/sources/compose"
	_ "github.com/hillelcoren/paasout/internal/sources/digitalocean"
	_ "github.com/hillelcoren/paasout/internal/sources/fly"
	_ "github.com/hillelcoren/paasout/internal/sources/heroku"
	_ "github.com/hillelcoren/paasout/internal/sources/netlify"
	_ "github.com/hillelcoren/paasout/internal/sources/railway"
	_ "github.com/hillelcoren/paasout/internal/sources/render"
	_ "github.com/hillelcoren/paasout/internal/sources/vercel"
)

// A directory resolves to the first spec file a source accepts, not the first that exists: an
// Expo app.json (which the Heroku source declines) doesn't hide a vercel.json.
func TestResolveSkipsUnacceptedSpecFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"expo": {"name": "acme"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, "vercel.json"), []byte(`{"framework": "nextjs"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name": "acme", "dependencies": {"next": "15.0.0"}}`), 0o644)
	if s := sources.For(dir); s == nil || s.Info().Name == "heroku-repo" {
		t.Fatalf("source for an Expo + Vercel repo: %v", s)
	}
	if _, err := sources.Load(context.Background(), dir); err != nil {
		if _, unknown := err.(*sources.UnknownError); unknown {
			t.Errorf("load: %v", err)
		}
	}
}

// A repo directory with a netlify.toml resolves to it; one that also has a vercel.json keeps
// resolving to vercel.json (the netlify.toml can still be passed by path).
func TestResolveNetlify(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "netlify.toml"), []byte("[build]\n  publish = \"dist\"\n"), 0o644)
	if s := sources.For(dir); s == nil || s.Info().Name != "netlify-toml" {
		t.Fatalf("source for a Netlify repo: %v", s)
	}
	os.WriteFile(filepath.Join(dir, "vercel.json"), []byte(`{}`), 0o644)
	if s := sources.For(dir); s == nil || s.Info().Name != "vercel-json" {
		t.Errorf("source for a repo with vercel.json and netlify.toml: %v", s)
	}
	if s := sources.For(filepath.Join(dir, "netlify.toml")); s == nil || s.Info().Name != "netlify-toml" {
		t.Errorf("source for the netlify.toml itself: %v", s)
	}
}

// A directory with several spec files resolves in the order the sources docs give (fly.toml,
// railway.json, vercel.json, netlify.toml, then Heroku's files, then Compose's, then
// render.yaml), not in the order Go happens to initialise the source packages: a platform repo
// with a docker-compose.yml for local development is read as the platform's app.
func TestResolveOrderOfSeveralSpecFiles(t *testing.T) {
	files := map[string]string{
		"fly.toml":           "app = \"acme\"\n",
		"railway.json":       `{"build": {"builder": "NIXPACKS"}}`,
		"vercel.json":        `{}`,
		"netlify.toml":       "[build]\n",
		"Procfile":           "web: npm start\n",
		"docker-compose.yml": "services:\n  db:\n    image: postgres:16\n",
		"render.yaml":        "services:\n  - type: web\n    name: web\n    runtime: node\n",
	}
	for _, c := range []struct{ files, want string }{
		{"fly.toml docker-compose.yml", "fly-toml"},
		{"railway.json docker-compose.yml", "railway-config"},
		{"vercel.json docker-compose.yml", "vercel-json"},
		{"netlify.toml docker-compose.yml", "netlify-toml"},
		{"Procfile docker-compose.yml", "heroku-repo"},
		{"railway.json Procfile", "railway-config"},
		{"vercel.json Procfile", "vercel-json"},
		{"netlify.toml Procfile", "netlify-toml"},
		{"docker-compose.yml render.yaml", "compose-file"},
	} {
		dir := t.TempDir()
		for _, f := range strings.Fields(c.files) {
			os.WriteFile(filepath.Join(dir, f), []byte(files[f]), 0o644)
		}
		if s := sources.For(dir); s == nil || s.Info().Name != c.want {
			t.Errorf("%s: %v, want %s", c.files, s, c.want)
		}
	}
}
