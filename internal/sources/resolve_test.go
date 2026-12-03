package sources_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/sources"
	_ "github.com/hillelcoren/paasout/internal/sources/heroku"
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
