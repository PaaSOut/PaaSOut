package gotchas

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/sources/digitalocean"
)

func fixture(t *testing.T, name string) *model.App {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "digitalocean", name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	app, err := digitalocean.ParseSpec(data, p)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func byRule(fs []Finding) map[string]Severity {
	m := map[string]Severity{}
	for _, f := range fs {
		if old, ok := m[f.Rule]; !ok || f.Severity.rank() < old.rank() {
			m[f.Rule] = f.Severity
		}
	}
	return m
}

func TestTriggers(t *testing.T) {
	laravel := byRule(Check(Input{App: fixture(t, "laravel-multi.yaml"), Runtime: "compose"}))
	node := byRule(Check(Input{App: fixture(t, "node-buildpack.yaml"), Runtime: "compose"}))
	cases := []struct {
		rule string
		got  map[string]Severity
		want Severity
	}{
		{"app-calls-paas-api", laravel, Warning},
		{"managed-database", laravel, Warning},
		{"deploy-on-push", laravel, Info}, // compose checks the branch every minute
		{"release-jobs", laravel, Info},
		{"real-ip-header", laravel, Info},
		{"health-checks", laravel, Info},
		{"secrets-required", laravel, Info},
		{"platform-extras", laravel, Warning},
		{"buildpack-build", node, Warning},
		{"scheduled-jobs", node, Warning}, // the jobs run on both sides until the old app stops
		{"bindable-variables", node, Warning},
		{"scaling", node, Info},
		{"static-sites", node, Info},
		{"unmapped-settings", node, Warning},
		{"managed-database", node, Info}, // a dev database is recreated
	}
	for _, c := range cases {
		if got, ok := c.got[c.rule]; !ok || got != c.want {
			t.Errorf("%s: got %q (present %v), want %q", c.rule, got, ok, c.want)
		}
	}
	// Negative: rules that must not fire.
	for _, r := range []string{"buildpack-build", "scheduled-jobs", "unmapped-settings", "static-sites", "scaling"} {
		if _, ok := laravel[r]; ok {
			t.Errorf("%s fired on laravel-multi", r)
		}
	}
	for _, r := range []string{"app-calls-paas-api", "deploy-on-push", "release-jobs", "real-ip-header"} {
		if _, ok := node[r]; ok {
			t.Errorf("%s fired on node-buildpack", r)
		}
	}
}

func TestIngressFixture(t *testing.T) {
	fs := Check(Input{App: fixture(t, "ingress-hosts.yaml"), Runtime: "compose"})
	var tz, registry bool
	for _, f := range fs {
		tz = tz || (f.Rule == "scheduled-jobs" && f.Title == "Scheduled job time zone")
		registry = registry || f.Rule == "private-registry"
	}
	if !tz || !registry {
		t.Errorf("time zone warning %v, registry warning %v", tz, registry)
	}
}

// Apply turns scheduled jobs on while the old app still runs them: one warning, saying how to turn
// them off on the target runtime. An app with no scheduled jobs doesn't get it.
func TestScheduledJobsRunTwice(t *testing.T) {
	find := func(file, runtime string) []Finding {
		var out []Finding
		for _, f := range Check(Input{App: fixture(t, file), Name: "acme-app", Runtime: runtime}) {
			if f.Rule == "scheduled-jobs" && strings.Contains(f.Title, "both sides") {
				out = append(out, f)
			}
		}
		return out
	}
	for rt, how := range map[string]string{
		"":        "depends on the runtime",
		"compose": "rm /etc/cron.d/paasout-acme-app`",
		"kamal":   "/opt/paasout/apps/acme-app/crontab",
		"coolify": "Scheduled Tasks in Coolify",
		"dokploy": "Schedules in Dokploy",
		"dokku":   "dokku cron:set acme-app maintenance true",
	} {
		fs := find("node-buildpack.yaml", rt)
		if len(fs) != 1 || fs[0].Severity != Warning || fs[0].Handled || len(fs[0].Components) == 0 || !strings.Contains(fs[0].Fix, how) {
			t.Errorf("%q: want one warning whose fix has %q, got %+v", rt, how, fs)
		}
		if fs := find("laravel-multi.yaml", rt); len(fs) != 0 {
			t.Errorf("%q: fired on an app with no scheduled jobs: %+v", rt, fs)
		}
	}
}

func TestCoolifyHandlesDeployOnPush(t *testing.T) {
	got := byRule(Check(Input{App: fixture(t, "laravel-multi.yaml"), Runtime: "coolify"}))
	if _, ok := got["deploy-on-push"]; ok {
		t.Errorf("deploy-on-push on coolify must be left to the runtime's own plan finding")
	}
}

func TestRepoAccessPerRuntime(t *testing.T) {
	app := fixture(t, "node-buildpack.yaml")
	find := func(runtime string) Finding {
		t.Helper()
		for _, f := range Check(Input{App: app, Runtime: runtime}) {
			if f.Rule == "private-repo-access" {
				return f
			}
		}
		t.Fatalf("no private-repo-access finding for %q", runtime)
		return Finding{}
	}
	for _, rt := range []string{"compose", "dokku", "kamal"} {
		f := find(rt)
		if !strings.Contains(f.Fix, "Contents: Read") || strings.Contains(f.Fix, "Administration") ||
			!strings.Contains(f.Fix, "paasout.env") || strings.Contains(f.Fix, "never left on disk") {
			t.Errorf("%s: %s", rt, f.Fix)
		}
		if !strings.Contains(f.Detail, "The server clones") {
			t.Errorf("%s lost the detail: %s", rt, f.Detail)
		}
	}
	for _, rt := range []string{"coolify", "dokploy"} {
		f := find(rt)
		if !strings.Contains(f.Fix, "Administration: Read and write") || !strings.Contains(f.Fix, "deploy key") ||
			strings.Contains(f.Fix, "never left on disk") {
			t.Errorf("%s: %s", rt, f.Fix)
		}
	}
	if f := find("coolify"); !strings.Contains(f.Fix, "HTTPS credentials") {
		t.Errorf("coolify should say what other git hosts get: %s", f.Fix)
	}
	if f := find(""); !strings.Contains(f.Fix, "Contents: Read") || !strings.Contains(f.Fix, "Administration: Read and write") ||
		!strings.Contains(f.Fix, "coolify") || !strings.Contains(f.Fix, "kamal") {
		t.Errorf("no runtime chosen should say what each needs: %s", f.Fix)
	}
}

func TestDeployOnPushPerRuntime(t *testing.T) {
	app := fixture(t, "laravel-multi.yaml")
	find := func(in Input) Finding {
		t.Helper()
		for _, f := range Check(in) {
			if f.Rule == "deploy-on-push" {
				return f
			}
		}
		t.Fatalf("no deploy-on-push finding for %+v", in.Runtime)
		return Finding{}
	}
	if f := find(Input{App: app, Runtime: "compose"}); f.Severity != Info || !f.Handled || !strings.Contains(f.Detail, "main") {
		t.Errorf("compose: %+v", f)
	}
	if f := find(Input{App: app, Runtime: "compose", Skip: []string{"deploy-on-push"}}); f.Severity != Warning || f.Handled || !strings.Contains(f.Fix, "deploy.sh") {
		t.Errorf("compose with --skip deploy-on-push: %+v", f)
	}
	if f := find(Input{App: app, Runtime: "kamal"}); f.Severity != Warning || !strings.Contains(f.Fix, "`kamal deploy`") {
		t.Errorf("kamal: %+v", f)
	}
	if f := find(Input{App: app, Runtime: "dokku"}); f.Severity != Warning || !strings.Contains(f.Fix, "git push dokku") {
		t.Errorf("dokku: %+v", f)
	}
	for i := range app.Components {
		if g := app.Components[i].Build.Git; g != nil {
			g.DeployOnPush, g.DeployOnPushUnknown = false, true
		}
	}
	if f := find(Input{App: app, Runtime: "compose"}); f.Severity != Warning || !strings.Contains(f.Detail, "leaves deploy on push off") {
		t.Errorf("unknown: %+v", f)
	}
}

func TestBlockersFirst(t *testing.T) {
	app := fixture(t, "node-buildpack.yaml")
	app.Extra["functions"] = "1"
	fs := Check(Input{App: app})
	if fs[0].Severity != Blocker {
		t.Errorf("first finding is %s", fs[0].Severity)
	}
}

func TestCatalogDocumented(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Catalog() {
		if r.ID == "" || r.Title == "" || r.Check == nil || seen[r.ID] {
			t.Errorf("bad rule %+v", r)
		}
		seen[r.ID] = true
	}
}

// managed-database says a recreated database starts empty, and only calls that harmless for a
// PaaS dev database: a Render Key Value or a compose-file database may hold real data, which
// is not copied (a Warning, not a handled Info).
func TestUnmanagedDatabaseData(t *testing.T) {
	dbFinding := func(app *model.App, name string) Finding {
		for _, f := range Check(Input{App: app, Runtime: "compose"}) {
			if f.Rule == "managed-database" && strings.Contains(f.Detail, `"`+name+`"`) {
				return f
			}
		}
		t.Fatalf("no managed-database finding for %s", name)
		return Finding{}
	}
	for _, c := range []struct {
		app  *model.App
		name string
	}{
		{renderFixture(t, "acme-shop"), "cache"},
		{composeFixture(t, "acme-shop/compose.yaml"), "db"},
	} {
		f := dbFinding(c.app, c.name)
		if f.Severity != Warning || f.Handled || !strings.Contains(f.Detail, "NOT copied") || strings.Contains(f.Detail, "no data worth moving") {
			t.Errorf("%s/%s: %+v", c.app.Source.Kind, c.name, f)
		}
	}
	// An App Platform dev database is still a handled Info.
	if f := dbFinding(fixture(t, "node-buildpack.yaml"), "db"); f.Severity != Info || !f.Handled {
		t.Errorf("dev database: %+v", f)
	}
}
