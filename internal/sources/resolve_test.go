package sources_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/sources"
	_ "github.com/hillelcoren/paasout/internal/sources/heroku"
	_ "github.com/hillelcoren/paasout/internal/sources/netlify"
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
