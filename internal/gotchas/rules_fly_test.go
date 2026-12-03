package gotchas

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/fly"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

func flyToml(t *testing.T, name string) *model.App {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "fly", name, "fly.toml")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	repo := &gitinfo.Repo{Root: filepath.Dir(p), Source: &model.GitSource{Provider: "github", Repo: "acme/api", URL: "https://github.com/acme/api.git", Branch: "main"}}
	app, err := fly.ParseConfig(data, p, repo)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func flyMachines(t *testing.T) *model.App {
	t.Helper()
	var ms []fly.Machine
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fly", "api", "machines.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &ms); err != nil {
		t.Fatal(err)
	}
	return fly.TranslateMachines("acme-web", ms, nil)
}

func TestFlyRules(t *testing.T) {
	api := byRule(Check(Input{App: flyToml(t, "acme-api"), Runtime: "compose"}))
	minimal := byRule(Check(Input{App: flyToml(t, "minimal"), Runtime: "compose"}))
	live := byRule(Check(Input{App: flyMachines(t), Runtime: "compose"}))
	for _, c := range []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"fly-volumes", api, Warning},
		{"fly-auto-stop", api, Warning},
		{"fly-private-network", api, Warning},
		{"fly-platform-env", api, Info},
		{"fly-certificates", api, Warning},
		{"fly-multi-region", live, Warning},
		{"fly-registry", live, Warning},
		{"release-jobs", api, Info},
	} {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	for _, r := range []string{"fly-volumes", "fly-auto-stop", "fly-private-network", "fly-multi-region", "fly-registry", "fly-tcp-services"} {
		if _, ok := minimal[r]; ok {
			t.Errorf("%s fired on the minimal fly.toml", r)
		}
	}
	for _, r := range []string{"fly-multi-region", "fly-registry"} {
		if _, ok := api[r]; ok {
			t.Errorf("%s fired on acme-api's fly.toml", r)
		}
	}

	tcp := flyToml(t, "minimal")
	tcp.Extra["tcp_services"] = "5432"
	if byRule(Check(Input{App: tcp}))["fly-tcp-services"] != Warning {
		t.Error("fly-tcp-services didn't fire")
	}
}

func TestFlyEnvInCode(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "boot.rb"), []byte(`region = ENV["FLY_REGION"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := byRule(Check(Input{App: flyToml(t, "minimal"), RepoDir: dir}))
	if got["fly-platform-env"] != Warning {
		t.Errorf("fly-platform-env with code reading FLY_REGION: %q", got["fly-platform-env"])
	}
}

func TestFlyAutoStopWording(t *testing.T) {
	for mode, want := range map[string]string{"stop": "Fly stopped idle Machines", "suspend": "Fly suspended idle Machines"} {
		fs := checkFlyAutoStop(Input{App: &model.App{Extra: map[string]string{"auto_stop": mode}}})
		if len(fs) != 1 || !strings.HasPrefix(fs[0].Detail, want) {
			t.Errorf("%s: %+v", mode, fs)
		}
	}
}
