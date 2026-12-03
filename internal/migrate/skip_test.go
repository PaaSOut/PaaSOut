package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/runtimes"

	_ "github.com/hillelcoren/paasout/internal/sources/render"
)

func TestSkipNames(t *testing.T) {
	Features["acme-feature"] = "a test feature"
	defer delete(Features, "acme-feature")
	got, err := SkipNames([]string{"acme-feature", " acme-feature,"})
	if err != nil || len(got) != 1 || got[0] != "acme-feature" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := SkipNames([]string{"nope"}); err == nil {
		t.Fatal("an unknown feature must be refused")
	}
	if !(Inputs{Skip: got}).Skipped("acme-feature") || (Inputs{}).Skipped("acme-feature") {
		t.Fatal("Skipped")
	}
}

// A Render disk becomes a volume on the server, in the plan's actions and the compose file;
// --skip volumes leaves it out, and the gotcha says files written there are lost.
func TestVolumesAndSkip(t *testing.T) {
	_, facts := setup(t)
	f := readyFacts(8192)
	f.DiskFreeGB = 20
	facts["root@203.0.113.5"] = f
	src := filepath.Join(t.TempDir(), "acme-web", "render.yaml") // the app is named after its directory
	os.MkdirAll(filepath.Dir(src), 0o755)
	os.WriteFile(src, []byte("services:\n  - type: web\n    name: acme-web\n    runtime: image\n    image:\n      url: docker.io/acme/web:1\n"+
		"    disk:\n      name: uploads\n      mountPath: /var/data\n      sizeGB: 50\n"), 0o644)
	finding := func(p *Plan, rule string) *gotchas.Finding {
		for i, g := range p.Gotchas {
			if g.Rule == rule {
				return &p.Gotchas[i]
			}
		}
		return nil
	}
	composeYML := func(b *Built) string {
		for _, f := range b.Bundle.Files {
			if f.Path == "compose.yml" {
				return string(f.Content)
			}
		}
		return ""
	}

	b, err := BuildPlan(context.Background(), Inputs{Source: src, Host: "root@203.0.113.5"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var vol *runtimes.Action
	for i, a := range b.Plan.Actions {
		if a.ID == "volumes" {
			vol = &b.Plan.Actions[i]
		}
	}
	if vol == nil || !strings.Contains(vol.Title, "uploads at /var/data (acme-web)") {
		t.Errorf("no volumes action: %s", actionIDs(b.Plan))
	}
	if !strings.Contains(composeYML(b), "name: acme-web--uploads") || !hasRule(b.Plan, "volume-disk") {
		t.Errorf("volume or disk note missing:\n%s", composeYML(b))
	}
	if g := finding(b.Plan, "render-persistent-disks"); g == nil || !strings.Contains(g.Detail+g.Fix, "acme-web--uploads") {
		t.Errorf("render-persistent-disks: %+v", g)
	}

	s, err := BuildPlan(context.Background(), Inputs{Source: src, Host: "root@203.0.113.5", Skip: []string{"volumes"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(actionIDs(s.Plan), "volumes") || strings.Contains(composeYML(s), "uploads") || hasRule(s.Plan, "volume-disk") {
		t.Errorf("--skip volumes still mounts: %s\n%s", actionIDs(s.Plan), composeYML(s))
	}
	if g := finding(s.Plan, "render-persistent-disks"); g == nil || g.Severity != gotchas.Warning || !strings.Contains(g.Detail, "lost on every redeploy") {
		t.Errorf("skipped: %+v", g)
	}
	if s.Plan.PlanID == b.Plan.PlanID {
		t.Error("--skip volumes must change the plan id")
	}
}

// The plan shows deploy on push as an action; --skip deploy-on-push drops it and its files, and
// the gotcha goes back to a warning.
func TestPlanDeployOnPush(t *testing.T) {
	_, facts := setup(t)
	facts["root@198.51.100.7"] = readyFacts(8192)
	for _, skip := range []bool{false, true} {
		in := Inputs{Source: laravel, Host: "root@198.51.100.7"}
		if skip {
			in.Skip = []string{"deploy-on-push"}
		}
		b, err := BuildPlan(context.Background(), in, nil)
		if err != nil {
			t.Fatal(err)
		}
		title := ""
		for _, a := range b.Plan.Actions {
			if a.ID == "deploy-on-push" {
				title = a.Title
			}
		}
		script := false
		for _, f := range b.Plan.Files {
			script = script || f.Path == "autodeploy.sh"
		}
		var g gotchas.Finding
		for _, f := range b.Plan.Gotchas {
			if f.Rule == "deploy-on-push" {
				g = f
			}
		}
		if skip {
			if title != "" || script || g.Severity != gotchas.Warning {
				t.Errorf("skipped: action %q, autodeploy.sh %v, finding %+v", title, script, g)
			}
			continue
		}
		if title != "Redeploy on push to main, checked every minute" || !script || g.Severity != gotchas.Info || !g.Handled {
			t.Errorf("action %q, autodeploy.sh %v, finding %+v", title, script, g)
		}
	}
}

// With --name the app has another name on the server: the volume gotcha must name the volume the
// runtime mounts (<name>--<volume>), so its restore command fills that one and not another app's.
func TestVolumeGotchaUsesNameOnServer(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	src := filepath.Join(t.TempDir(), "acme-web", "render.yaml")
	os.MkdirAll(filepath.Dir(src), 0o755)
	os.WriteFile(src, []byte("services:\n  - type: web\n    name: acme-web\n    runtime: image\n    image:\n      url: docker.io/acme/web:1\n"+
		"    disk:\n      name: uploads\n      mountPath: /var/data\n"), 0o644)
	for _, rt := range []string{"compose", "kamal", "dokku"} {
		b, err := BuildPlan(context.Background(), Inputs{Source: src, Host: "root@203.0.113.5", Name: "acme-staging", Runtime: rt}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var text string
		for _, g := range b.Plan.Gotchas {
			if g.Rule == "render-persistent-disks" {
				text += g.Detail + g.Fix
			}
		}
		want := map[string]string{"compose": "acme-staging--uploads", "kamal": "/opt/paasout/volumes/acme-staging/uploads", "dokku": "/var/lib/dokku/data/storage/acme-staging--uploads"}[rt]
		if !strings.Contains(text, want) || strings.Contains(text, "acme-web--uploads") || strings.Contains(text, "volumes/acme-web/") {
			t.Errorf("%s: the volume gotcha doesn't name %s:\n%s", rt, want, text)
		}
	}
}
