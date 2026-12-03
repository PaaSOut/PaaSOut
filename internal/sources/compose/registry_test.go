package compose_test

import (
	"path/filepath"
	"testing"

	_ "github.com/hillelcoren/paasout/internal/cmds" // every adapter, as in the binary
	"github.com/hillelcoren/paasout/internal/sources"
)

// TestRegistryPicksEachFileSource checks that with every source registered, each file (and the
// directory holding it) is read by its own source, not by another that also accepts YAML,
// JSON or TOML.
func TestRegistryPicksEachFileSource(t *testing.T) {
	td := func(p ...string) string {
		return filepath.Join(append([]string{"..", "..", "..", "testdata"}, p...)...)
	}
	for path, want := range map[string]string{
		td("compose", "acme-shop", "compose.yaml"):         "compose-file",
		td("compose", "images-only", "docker-compose.yml"): "compose-file",
		td("compose", "images-only"):                       "compose-file",
		td("fly", "acme-api", "fly.toml"):                  "fly-toml",
		td("fly", "acme-api"):                              "fly-toml",
		td("railway", "config-toml", "railway.toml"):       "railway-config",
		td("railway", "config-json"):                       "railway-config",
		td("vercel", "next-app", "vercel.json"):            "vercel-json",
		td("vercel", "vite-spa"):                           "vercel-json",
		td("netlify", "next-app", "netlify.toml"):          "netlify-toml",
		td("netlify", "vite-spa"):                          "netlify-toml",
		td("digitalocean", "node-buildpack.yaml"):          "digitalocean-spec",
		"railway:prj-1":                                    "railway-api",
		"fly:acme-web":                                     "fly-api",
		"vercel:acme-shop":                                 "vercel-api",
		"netlify:acme-shop":                                "netlify-api",
	} {
		s := sources.For(path)
		if s == nil || s.Info().Name != want {
			got := "nothing"
			if s != nil {
				got = s.Info().Name
			}
			t.Errorf("%s: picked %s, want %s", path, got, want)
		}
	}
}
