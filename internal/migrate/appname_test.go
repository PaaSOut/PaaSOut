package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/state"
)

// Two apps on a server never share a volume: acme---staging and acme-staging would both get
// acme-staging--<volume>, so a server app name is lowercase letters, digits and single hyphens,
// and plan refuses one that isn't, naming one that is.
func TestAppNamesThatWouldShareVolumesAreRefused(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(4096)
	if err := state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Provider: "ssh"}); err != nil {
		t.Fatal(err)
	}
	plan := func(name, source string) (*Plan, error) {
		b, err := BuildPlan(context.Background(), Inputs{Source: source, Server: "apps-1", Name: name}, nil)
		if err != nil {
			return nil, err
		}
		return b.Plan, nil
	}
	ok, err := plan("acme-staging", node)
	if err != nil || ok.App != "acme-staging" {
		t.Fatalf("acme-staging: %v", err)
	}
	for _, name := range []string{"acme---staging", "acme--staging", "Acme_-Staging"} {
		p, err := plan(name, node)
		if err == nil {
			if model.VolumeName(p.App, "data") == model.VolumeName(ok.App, "data") {
				t.Errorf("%s (on the server: %s) shares volume %s with acme-staging", name, p.App, model.VolumeName(p.App, "data"))
			} else {
				t.Errorf("%s planned as %s", name, p.App)
			}
			continue
		}
		if ce := commands.AsError(err); ce == nil || ce.Code != "BAD_FLAG" || !strings.Contains(ce.Hint, "--name acme-staging") {
			t.Errorf("%s: %v (hint %q)", name, err, commands.AsError(err).Hint)
		}
	}
	// The source's own name is held to the same rule, and --name fixes it.
	spec, err := os.ReadFile(node)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "app.yaml")
	if err := os.WriteFile(src, []byte(strings.Replace(string(spec), "name: notes", "name: acme---staging", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plan("", src); err == nil || commands.AsError(err).Code != "BAD_APP" || !strings.Contains(commands.AsError(err).Hint, "--name acme-staging") {
		t.Errorf("source name acme---staging: %v", err)
	}
	if p, err := plan("acme-staging-2", src); err != nil || p.App != "acme-staging-2" {
		t.Errorf("--name acme-staging-2: %v", err)
	}
	// remove never takes such a name either: /etc/cron.d/paasout-shop--backup is shop's.
	e, _ := testEnv()
	if _, err := Remove(context.Background(), e, "apps-1", "shop--backup", false, nil, func(Binding) error { return nil }); commands.AsError(err).Code != "BAD_APP" {
		t.Errorf("remove shop--backup: %v", err)
	}
}
