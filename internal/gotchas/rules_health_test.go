package gotchas

import (
	"strings"
	"testing"
)

func TestNixpacksBareImage(t *testing.T) {
	for hint, want := range map[string]bool{
		"go": true, "Go": true, "golang": true, "rust": true, "heroku/go": true, "digitalocean/go": true,
		"https://github.com/heroku/heroku-buildpack-go": true, "node-js": false, "python": false, "django": false,
		"mongo": false, "cargo": false, "": false,
	} {
		if got := NixpacksBareImage(hint); got != want {
			t.Errorf("%q: got %v", hint, got)
		}
	}
}

func TestHealthChecksPerRuntime(t *testing.T) {
	app := fixture(t, "acme-health.yaml")

	// Coolify: the Go buildpack API has the check off (handled), the unnamed buildpack app is
	// told what happens if it's Go or Rust, and the image is warned it needs curl or wget.
	fs := findings(Check(Input{App: app, Runtime: "coolify"}), "health-checks", "")
	if len(fs) != 3 {
		t.Fatalf("coolify: want 3 findings, got %+v", fs)
	}
	bare, nixpacks, image := fs[1], fs[2], fs[0] // warnings sort first
	if image.Severity != Warning || strings.Join(image.Components, ",") != "admin" || !strings.Contains(image.Detail, "curl or wget") || !strings.Contains(image.Fix, "install curl") {
		t.Errorf("image: %+v", image)
	}
	if bare.Severity != Info || !bare.Handled || strings.Join(bare.Components, ",") != "api" || !strings.Contains(bare.Detail, "bare Ubuntu image") {
		t.Errorf("go: %+v", bare)
	}
	if nixpacks.Severity != Info || strings.Join(nixpacks.Components, ",") != "web" || !strings.Contains(nixpacks.Detail, "turns Coolify's check off") {
		t.Errorf("buildpack: %+v", nixpacks)
	}

	// The runtimes that check from outside the container keep every health check, warn about none.
	for rt, who := range map[string]string{"compose": "Caddy", "kamal": "kamal-proxy", "dokku": "Dokku", "": "Caddy"} {
		fs := findings(Check(Input{App: app, Runtime: rt}), "health-checks", "")
		if len(fs) != 1 || fs[0].Severity != Info || !fs[0].Handled || !strings.Contains(fs[0].Detail, who) || len(fs[0].Components) != 3 {
			t.Errorf("%s: %+v", rt, fs)
		}
	}
	// Dokploy leaves health checks off and says so in its own note.
	if fs := findings(Check(Input{App: app, Runtime: "dokploy"}), "health-checks", ""); len(fs) != 0 {
		t.Errorf("dokploy: %+v", fs)
	}
	// No health checks: nothing to say on Coolify either.
	if fs := findings(Check(Input{App: fixture(t, "node-buildpack.yaml"), Runtime: "coolify"}), "health-checks", ""); len(fs) != 0 {
		t.Errorf("node-buildpack: %+v", fs)
	}
	// A Dockerfile app with a health check gets the image warning on Coolify.
	if fs := findings(Check(Input{App: fixture(t, "laravel-multi.yaml"), Runtime: "coolify"}), "health-checks", Warning); len(fs) != 1 {
		t.Errorf("laravel-multi: %+v", fs)
	}
}
