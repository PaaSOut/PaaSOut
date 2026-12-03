package gotchas

import (
	"os"
	"path/filepath"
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
