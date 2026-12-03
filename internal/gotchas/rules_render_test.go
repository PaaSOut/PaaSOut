package gotchas

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/render"
)

// renderFixture loads a testdata/render Blueprint, copied outside this git repo so its remote
// isn't read.
func renderFixture(t *testing.T, name string) *model.App {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "render", name, "render.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), name)
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "render.yaml")
	os.WriteFile(p, data, 0o644)
	app, err := render.ParseBlueprint(data, p)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestRenderRules(t *testing.T) {
	shop := byRule(Check(Input{App: renderFixture(t, "acme-shop"), Runtime: "compose"}))
	blog := byRule(Check(Input{App: renderFixture(t, "acme-blog"), Runtime: "compose"}))
	// A live app: two web services without domains, an initial deploy hook, a suspended service.
	live := &model.App{Name: "acme-live", Source: model.Origin{Kind: render.Kind, Ref: "render:srv-a,srv-b"},
		Extra:      map[string]string{"live": "1", "unrouted": "admin", "initial_deploy_hook": "web-initial-deploy", "suspended": "admin"},
		Components: []model.Component{{Name: "web", Kind: model.KindService, HTTPPort: 10000}, {Name: "admin", Kind: model.KindService, HTTPPort: 10000}}}
	liveFs := byRule(Check(Input{App: live, Runtime: "compose"}))
	cases := []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"render-private-services", shop, Info},
		{"render-postgres", shop, Warning},
		{"render-preview-environments", shop, Warning},
		{"render-cron-utc", shop, Info},
		{"render-persistent-disks", blog, Warning},
		{"render-free-sleep", blog, Info},
		{"render-repo-unknown", blog, Blocker}, // no repo: and no git remote in the copy
		{"render-unrouted-services", liveFs, Warning},
		{"render-initial-deploy-hook", liveFs, Warning},
		{"render-suspended", liveFs, Info},
	}
	for _, c := range cases {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	for _, r := range []string{"render-persistent-disks", "render-free-sleep", "render-repo-unknown", "render-unrouted-services", "render-initial-deploy-hook", "render-suspended"} {
		if _, ok := shop[r]; ok {
			t.Errorf("%s fired on acme-shop", r)
		}
	}
	for _, r := range []string{"render-private-services", "render-postgres", "render-preview-environments", "render-cron-utc"} {
		if _, ok := blog[r]; ok {
			t.Errorf("%s fired on acme-blog", r)
		}
	}
	for r := range byRule(Check(Input{App: fixture(t, "node-buildpack.yaml"), Runtime: "compose"})) {
		if strings.HasPrefix(r, "render-") {
			t.Errorf("%s fired on an App Platform app", r)
		}
	}
}
