package gotchas

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
	"github.com/hillelcoren/paasout/internal/sources/railway"
)

// railwaySnapshot builds the API fixture's snapshot without a server.
func railwaySnapshot(t *testing.T) *model.App {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "railway", "api", "acme-store.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Instances map[string]struct {
			ServiceInstance *railway.Instance `json:"serviceInstance"`
		} `json:"instances"`
		Variables map[string]struct {
			Variables map[string]string `json:"variables"`
		} `json:"variables"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	snap := &railway.Snapshot{Project: railway.Project{ID: "prj", Name: "acme-store"}, Environment: railway.Named{ID: "env", Name: "production"}}
	names := map[string]string{"svc-web": "web", "svc-worker": "worker", "svc-cleanup": "cleanup", "svc-pg": "Postgres", "svc-redis": "Redis"}
	for _, id := range []string{"svc-web", "svc-worker", "svc-cleanup", "svc-pg", "svc-redis"} {
		sd := railway.ServiceData{ID: id, Name: names[id], Instance: fx.Instances[id].ServiceInstance, Variables: fx.Variables[id].Variables, Domains: &railway.Domains{}}
		if id == "svc-web" {
			sd.Domains = &railway.Domains{Custom: []string{"shop.acme.test"}}
			sd.Mounts = []model.Volume{{Name: "uploads", Path: "/app/uploads"}}
		}
		snap.Services = append(snap.Services, sd)
	}
	return railway.Translate(snap, "railway:prj")
}

func railwayConfig(t *testing.T, name string) *model.App {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "railway", name)
	entries, _ := os.ReadDir(p)
	file := filepath.Join(p, entries[0].Name())
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	repo := &gitinfo.Repo{Root: p, Source: &model.GitSource{Provider: "github", Repo: "acme/store", URL: "https://github.com/acme/store.git", Branch: "main"}}
	app, err := railway.ParseConfig(data, file, repo)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestRailwayRules(t *testing.T) {
	api := byRule(Check(Input{App: railwaySnapshot(t), Runtime: "compose"}))
	toml := byRule(Check(Input{App: railwayConfig(t, "config-toml"), Runtime: "compose"}))
	for _, c := range []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"railway-internal-hosts", api, Warning},
		{"railway-platform-env", api, Warning},
		{"railway-volumes", api, Warning},
		{"railway-builder", api, Warning},
		{"railway-database-access", api, Warning},
		{"railway-conflicting-variables", api, Warning},
		{"railway-sleep", api, Info},
		{"railway-config-only", toml, Warning},
		{"railway-platform-env", toml, Info},
		{"managed-database", api, Warning},
		{"bindable-variables", api, Warning}, // the managed database's bindings come from the user
	} {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	for _, r := range []string{"railway-internal-hosts", "railway-volumes", "railway-builder", "railway-database-access", "railway-conflicting-variables", "railway-sleep", "railway-no-source", "railway-unrouted", "railway-multi-region"} {
		if _, ok := toml[r]; ok {
			t.Errorf("%s fired on railway.toml", r)
		}
	}
	if _, ok := api["railway-config-only"]; ok {
		t.Error("railway-config-only fired on the API app")
	}

	odd := railwaySnapshot(t)
	odd.Extra["railway_no_source"] = "web"
	odd.Extra["railway_unrouted"] = "api"
	odd.Extra["regions"] = "us-west2,europe-west4-drams3a"
	got := byRule(Check(Input{App: odd}))
	if got["railway-no-source"] != Blocker || got["railway-unrouted"] != Warning || got["railway-multi-region"] != Warning {
		t.Errorf("no-source / unrouted / regions: %v", got)
	}
}
