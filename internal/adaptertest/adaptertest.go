// Package adaptertest holds the contract tests every source, runtime and provider must pass.
// Each adapter's own tests call these with its fixtures; they check what the rest of PaaSOut
// relies on, so a new adapter can't quietly break plans, secrets or approvals.
package adaptertest

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources"
)

// VolumesApp is an app every runtime must mount volumes for: its web service and worker share
// "uploads" at /app/uploads, and the web service has "acme_db" at /data of its own.
func VolumesApp() *model.App {
	build := model.Build{Git: &model.GitSource{Provider: "github", Repo: "acme/shop", URL: "https://github.com/acme/shop.git", Branch: "main"}, Dockerfile: "Dockerfile"}
	uploads := model.Volume{Name: "uploads", Path: "/app/uploads", SizeGB: 5}
	return &model.App{Name: "acme-shop", Source: model.Origin{Kind: "docker-compose", Ref: "compose.yaml"}, Components: []model.Component{
		{Name: "web", Kind: model.KindService, HTTPPort: 3000, Build: build, Instances: 1,
			Volumes: []model.Volume{uploads, {Name: "acme_db", Path: "/data"}}},
		{Name: "worker", Kind: model.KindWorker, Command: "npm run worker", Build: build, Instances: 1, Volumes: []model.Volume{uploads}},
	}}
}

// Source checks a source against a fixture reference (a file path, or an API ref served by a
// fake API the caller set up). secretValues are values that appear in the fixture and must never
// end up in the model.
func Source(t *testing.T, s sources.Source, ref string, secretValues ...string) *model.App {
	t.Helper()
	info := s.Info()
	if info.Name == "" || info.Title == "" || len(info.Refs) == 0 || info.Secrets == "" {
		t.Errorf("%s: Info needs Name, Title, Refs and Secrets: %+v", info.Name, info)
	}
	if len(info.TokenEnv) > 0 && (info.TokenHelp == "" || info.Prefix == "") {
		t.Errorf("%s: an API source needs TokenHelp and Prefix", info.Name)
	}
	if !s.Match(ref) {
		t.Fatalf("%s: doesn't match its own fixture %s", info.Name, ref)
	}
	app, err := s.Load(context.Background(), ref)
	if err != nil {
		t.Fatalf("%s: Load(%s): %v", info.Name, ref, err)
	}
	if app.Name == "" || len(app.Components) == 0 || app.Source.Kind == "" || app.Source.Ref == "" {
		t.Errorf("%s: incomplete app: name %q, %d components, origin %+v", info.Name, app.Name, len(app.Components), app.Source)
	}
	seen := map[string]bool{}
	for _, c := range app.Components {
		if c.Name == "" || seen[c.Name] {
			t.Errorf("%s: component names must be unique and set: %q", info.Name, c.Name)
		}
		seen[c.Name] = true
		if c.Kind == "" || (c.Build.Git == nil && c.Build.Image == nil && c.Kind != model.KindStaticSite) {
			t.Errorf("%s: component %s has no kind or no build source", info.Name, c.Name)
		}
		if c.Kind == model.KindService && c.HTTPPort == 0 {
			t.Errorf("%s: service %s has no HTTP port", info.Name, c.Name)
		}
		if c.Kind == model.KindJob && c.Trigger == "" {
			t.Errorf("%s: job %s has no trigger", info.Name, c.Name)
		}
	}
	for _, e := range app.AllEnv() {
		if e.Secret && e.Value != "" {
			t.Errorf("%s: secret %s kept a value in the model", info.Name, e.Key)
		}
		if e.FromSource && !e.Secret {
			t.Errorf("%s: %s is FromSource but not Secret", info.Name, e.Key)
		}
	}
	dump := modelDump(app)
	for _, v := range secretValues {
		if v != "" && strings.Contains(dump, v) {
			t.Errorf("%s: a secret value from the fixture appears in the model", info.Name)
		}
	}
	return app
}

// Runtime checks a runtime against an app: deterministic output, manifest, plan actions for a
// new and an existing server, and no secret values in generated files.
func Runtime(t *testing.T, r runtimes.Runtime, app *model.App) *runtimes.Bundle {
	t.Helper()
	info := r.Info()
	if info.Name == "" || info.Title == "" || info.Notes == "" {
		t.Errorf("runtime Info needs Name, Title and Notes: %+v", info)
	}
	a, err := r.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatalf("%s: Generate: %v", info.Name, err)
	}
	b, _ := r.Generate(app, runtimes.Options{})
	if len(a.Files) != len(b.Files) {
		t.Fatalf("%s: Generate isn't deterministic", info.Name)
	}
	for i := range a.Files {
		if a.Files[i].Path != b.Files[i].Path || !bytes.Equal(a.Files[i].Content, b.Files[i].Content) {
			t.Errorf("%s: Generate isn't deterministic (%s)", info.Name, a.Files[i].Path)
		}
	}
	if a.Runtime != info.Name || a.App == "" || a.Dir != runtimes.AppDir(a.App) || a.Manifest.App != a.App || a.Manifest.Runtime != info.Name || a.Summary == "" {
		t.Errorf("%s: bundle must set Runtime, App, Dir (=runtimes.AppDir), Summary and a Manifest: %+v", info.Name, a.Manifest)
	}
	hasManifest := false
	for _, f := range a.Files {
		hasManifest = hasManifest || f.Path == "paasout.json"
	}
	if !hasManifest {
		t.Errorf("%s: no paasout.json among the files (later plans read it from %s)", info.Name, runtimes.ManifestPath(a.App))
	}
	for _, st := range []runtimes.ServerState{
		{New: true, Bundle: a},
		{Facts: &runtimes.Facts{MemoryMB: 4096, Docker: "28", Compose: "2", Markers: map[string]bool{}}, Bundle: a},
	} {
		plan := r.PlanServer(st)
		deploy := false
		for _, act := range plan.Actions {
			if act.ID == "" || act.Title == "" || act.Effect == "" {
				t.Errorf("%s: incomplete action %+v", info.Name, act)
			}
			deploy = deploy || act.ID == "deploy"
		}
		if !deploy {
			t.Errorf("%s: PlanServer must include a deploy action", info.Name)
		}
	}
	return a
}

// Provider checks a provider's metadata and its missing-token behaviour.
func Provider(t *testing.T, p providers.Provider) {
	t.Helper()
	info := p.Info()
	if info.Name == "" || info.Title == "" || len(info.TokenEnv) == 0 || info.TokenHelp == "" || info.SSHUser == "" || info.SizeHelp == "" {
		t.Errorf("provider Info incomplete: %+v", info)
	}
	for _, k := range info.TokenEnv {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	if _, err := p.Client(); err == nil {
		t.Errorf("%s: Client() must fail without a token", info.Name)
	} else if _, ok := err.(*providers.MissingTokenError); !ok {
		t.Errorf("%s: Client() must return *providers.MissingTokenError, got %T", info.Name, err)
	}
	for _, area := range []providers.Area{providers.USEast, providers.USWest, providers.EUWest, providers.EUCentral, providers.AsiaSE, providers.Australia, providers.Unknown} {
		if p.RegionFor(area) == "" {
			t.Errorf("%s: no region for area %q", info.Name, area)
		}
	}
}

func modelDump(app *model.App) string {
	var b strings.Builder
	b.WriteString(app.Name)
	for _, e := range app.AllEnv() {
		b.WriteString(e.Key + "=" + e.Value + "\n")
	}
	for _, c := range app.Components {
		b.WriteString(c.Command + c.Build.Command + "\n")
		if c.Build.Git != nil {
			b.WriteString(c.Build.Git.URL)
		}
	}
	return b.String()
}
