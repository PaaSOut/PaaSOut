package gotchas

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/compose"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

func composeFixture(t *testing.T, rel string) *model.App {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "compose", rel)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	repo := &gitinfo.Repo{Root: filepath.Dir(p), Source: &model.GitSource{Provider: "github", Repo: "acme/shop", URL: "https://github.com/acme/shop.git", Branch: "main"}}
	app, err := compose.Parse(data, p, repo)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestComposeRules(t *testing.T) {
	shop := byRule(Check(Input{App: composeFixture(t, "acme-shop/compose.yaml"), Runtime: "compose"}))
	images := byRule(Check(Input{App: composeFixture(t, "images-only/docker-compose.yml"), Runtime: "compose"}))
	for rule, want := range map[string]Severity{
		"compose-volumes": Warning, "compose-database-data": Warning, "compose-env-files": Info, "compose-hostnames": Warning,
	} {
		if shop[rule] != want {
			t.Errorf("%s on acme-shop: %q, want %q", rule, shop[rule], want)
		}
		if _, ok := images[rule]; ok {
			t.Errorf("%s fired on images-only", rule)
		}
	}
	if images["compose-database-engine"] == Blocker { // mongo now runs on the server as a dev database
		t.Errorf("compose-database-engine: %q", images["compose-database-engine"])
	}
	if _, ok := shop["compose-database-engine"]; ok {
		t.Error("compose-database-engine fired on acme-shop")
	}

	worker := &model.App{Name: "w", Source: model.Origin{Kind: composeKind}, Extra: map[string]string{"no_http_service": "set", "healthcheck_commands": "web"}}
	got := byRule(Check(Input{App: worker}))
	if got["compose-no-http"] != Warning || got["compose-healthcheck-command"] != Info {
		t.Errorf("no-http / healthcheck: %v", got)
	}
	for _, r := range []string{"compose-no-http", "compose-healthcheck-command"} {
		if _, ok := shop[r]; ok {
			t.Errorf("%s fired on acme-shop", r)
		}
	}
}

// The archive command must name the Docker volume the old host really has: the file's own name:
// for a volume, the volume itself when it's external, else <project>_<volume> with Compose's
// project name (the directory's, lowercased with characters other than a-z, 0-9, _ and - left
// out). A wrong name makes `docker run -v` create an empty volume, and an empty archive.
func TestComposeVolumeArchiveNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Acme.Shop")
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "compose.yaml")
	data := []byte(`services:
  web:
    image: acme/web:1
    ports: ["8080:80"]
    volumes:
      - uploads:/app/uploads
      - media:/app/media
      - cache:/app/cache
volumes:
  uploads:
    name: acme-uploads-prod
  media:
    external: true
  cache: {}
`)
	os.WriteFile(p, data, 0o644)
	app, err := compose.Parse(data, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	fs := findings(Check(Input{App: app, Runtime: "compose"}), "compose-volumes", Warning)
	if len(fs) != 1 {
		t.Fatalf("%+v", fs)
	}
	for _, want := range []string{"docker run --rm -v acme-uploads-prod:/v alpine tar cz -C /v . > uploads.tgz",
		"docker run --rm -v media:/v alpine tar cz -C /v . > media.tgz", "docker run --rm -v acmeshop_cache:/v alpine tar cz -C /v . > cache.tgz"} {
		if !strings.Contains(fs[0].Fix, want) {
			t.Errorf("no %q in:\n%s", want, fs[0].Fix)
		}
	}
}
