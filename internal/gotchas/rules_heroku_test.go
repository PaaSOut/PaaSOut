package gotchas

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/heroku"
)

// herokuFixture loads a testdata/heroku repo, copied outside this git repo so its remote
// isn't read.
func herokuFixture(t *testing.T, name, file string) *model.App {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "heroku", name)
	dst := filepath.Join(t.TempDir(), name)
	os.MkdirAll(dst, 0o755)
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(src, e.Name()))
		os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644)
	}
	app, err := heroku.Repo{}.Load(context.Background(), filepath.Join(dst, file))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestHerokuRules(t *testing.T) {
	web := byRule(Check(Input{App: herokuFixture(t, "acme-web", "app.json"), Runtime: "compose"}))
	docker := byRule(Check(Input{App: herokuFixture(t, "acme-docker", "heroku.yml"), Runtime: "compose"}))
	// A live app on eco dynos, built from heroku.yml, whose code reads DYNO.
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "index.js"), []byte("const n = process.env.DYNO;\n"), 0o644)
	live := &model.App{Name: "acme-live", Source: model.Origin{Kind: heroku.Kind, Ref: "heroku:acme-live"},
		Extra:      map[string]string{"live": "1", "eco": "web", "container_stack": "1"},
		Components: []model.Component{{Name: "web", Kind: model.KindService, HTTPPort: 5000}}}
	liveFs := byRule(Check(Input{App: live, Runtime: "compose", RepoDir: repo}))
	// A minimal Heroku app that triggers none of the optional rules.
	plain := &model.App{Name: "acme-plain", Source: model.Origin{Kind: heroku.Kind, Ref: "Procfile"}, Extra: map[string]string{},
		Components: []model.Component{{Name: "web", Kind: model.KindService, HTTPPort: 5000}}}
	plainFs := byRule(Check(Input{App: plain, Runtime: "compose", RepoDir: t.TempDir()}))
	do := byRule(Check(Input{App: fixture(t, "laravel-multi.yaml"), Runtime: "compose"}))

	cases := []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"heroku-release-phase", web, Info},
		{"heroku-ephemeral-filesystem", web, Info},
		{"heroku-data-addons", web, Warning},
		{"heroku-data-addons", docker, Warning},
		{"heroku-scheduler", web, Warning},
		{"heroku-postdeploy-once", web, Warning},
		{"heroku-addons", web, Warning},
		{"heroku-optional-env", web, Info},
		{"heroku-scaled-to-zero", web, Info},
		{"heroku-repo-unknown", docker, Blocker},
		{"heroku-release-phase", docker, Info},
		{"heroku-eco-sleep", liveFs, Info},
		{"heroku-platform-vars", liveFs, Warning},
		{"heroku-container-stack", liveFs, Warning},
	}
	for _, c := range cases {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	for _, r := range []string{"heroku-repo-unknown", "heroku-release-phase", "heroku-data-addons", "heroku-scheduler", "heroku-eco-sleep",
		"heroku-platform-vars", "heroku-postdeploy-once", "heroku-addons", "heroku-container-stack", "heroku-optional-env", "heroku-scaled-to-zero"} {
		if _, ok := plainFs[r]; ok {
			t.Errorf("%s fired on a plain Heroku app", r)
		}
	}
	for _, r := range []string{"heroku-repo-unknown", "heroku-container-stack"} {
		if _, ok := web[r]; ok {
			t.Errorf("%s fired on acme-web (it has a repository and no heroku.yml)", r)
		}
	}
	for r := range do {
		if len(r) > 7 && r[:7] == "heroku-" {
			t.Errorf("%s fired on an App Platform app", r)
		}
	}
}
