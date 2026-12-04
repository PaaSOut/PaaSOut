package gotchas

import (
	"strings"
	"unicode"

	"github.com/paasout/paasout/internal/model"
)

// NixpacksBareImage reports whether a buildpack hint (model.Build.Buildpack) names a language
// that Nixpacks runs in a bare image: Go and Rust. Their providers start the compiled binary in
// plain ubuntu:noble (StartPhase.run_in_slim_image), which has neither curl nor wget, and no
// Nixpacks setting adds packages there (NIXPACKS_APT_PKGS and NIXPACKS_PKGS only reach the
// build stage). So a health check run inside the container, as Coolify's is, can't pass.
func NixpacksBareImage(hint string) bool {
	words := strings.FieldsFunc(strings.ToLower(hint), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, w := range words {
		if w == "go" || w == "golang" || w == "rust" {
			return true
		}
	}
	return false
}

// checkHealth says who checks the app's HTTP health checks on the target runtime. Compose,
// Dokku and Kamal check from outside the container over HTTP, so any image works. Coolify runs
// its check inside the container with curl or wget, which not every image has. Dokploy leaves
// them off (its own plan note says so).
func checkHealth(in Input) []Finding {
	var comps []string
	for _, c := range in.App.ComponentsOf(model.KindService) {
		if c.HealthCheck != nil && c.HealthCheck.Path != "" {
			comps = append(comps, c.Name)
		}
	}
	if len(comps) == 0 {
		return nil
	}
	kept := func(detail string) []Finding {
		return []Finding{{Severity: Info, Handled: true, Components: comps, Detail: "HTTP health checks are kept: " + detail}}
	}
	switch in.Runtime {
	case "coolify":
		return coolifyHealth(in)
	case "dokploy":
		return nil
	case "kamal":
		return kept("kamal-proxy checks them over HTTP and only sends traffic to a new version once it is healthy.")
	case "dokku":
		return kept("Dokku checks them over HTTP from the host and only sends traffic to a new version once it is healthy.")
	}
	return kept("Caddy checks them and only sends traffic to healthy containers, and deploys wait for them.")
}

// coolifyHealth says, per kind of build, whether Coolify's health check can run. Coolify runs
// `curl ... || wget ...` inside the new container and rolls back when it fails. Coolify adds
// both to Nixpacks builds, but Go and Rust apps run in a bare image without them; Dockerfile
// and image builds have them only if the image does.
func coolifyHealth(in Input) []Finding {
	var bare, nixpacks, images []string
	for _, c := range in.App.ComponentsOf(model.KindService) {
		if c.HealthCheck == nil || c.HealthCheck.Path == "" {
			continue
		}
		switch {
		case c.Build.Git != nil && c.Build.Dockerfile == "" && NixpacksBareImage(c.Build.Buildpack):
			bare = append(bare, c.Name)
		case c.Build.Git != nil && c.Build.Dockerfile == "":
			nixpacks = append(nixpacks, c.Name)
		default:
			images = append(images, c.Name)
		}
	}
	const off = "PaaSOut then turns Coolify's check off for it and deploys again. New versions then replace old ones as soon as they start, without waiting for the check; `paasout verify` checks the health path over HTTPS."
	var out []Finding
	if len(bare) > 0 {
		out = append(out, Finding{Severity: Info, Handled: true, Components: bare, Title: "Coolify's health check is off for Go and Rust buildpack apps",
			Detail: "Coolify runs its health check inside the container with curl or wget. Nixpacks starts Go and Rust apps in a bare Ubuntu image that has neither, and nothing adds them there, so the check could never pass. PaaSOut leaves it off: new versions replace old ones as soon as they start. `paasout verify` checks the health path over HTTPS.",
			Fix:    "To keep Coolify's check, build with a Dockerfile whose final image has curl or wget."})
	}
	if len(nixpacks) > 0 {
		out = append(out, Finding{Severity: Info, Handled: true, Components: nixpacks, Title: "Coolify checks health from inside the container",
			Detail: "Coolify runs its health check with curl or wget inside the container. Nixpacks images have both, except those of Go and Rust apps, which run in a bare Ubuntu image. For a Go or Rust app the first deploy fails the check. " + off})
	}
	if len(images) > 0 {
		out = append(out, Finding{Severity: Warning, Components: images, Title: "Coolify's health check needs curl or wget in the image",
			Detail: "Coolify runs its health check inside the container with curl or wget. Many images have neither (distroless, scratch, and slim images such as node:*-slim or python:*-slim; Alpine images have wget), and there the check fails however healthy the app is. " + off,
			Fix:    "To keep Coolify's check (it rolls back a new version that isn't healthy), install curl in the image, e.g. `RUN apt-get update && apt-get install -y --no-install-recommends curl` on Debian or Ubuntu."})
	}
	return out
}
