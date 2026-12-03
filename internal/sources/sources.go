// Package sources is the registry of inputs: everything PaaSOut can read an app from.
// A source turns a reference (a file, a repo directory, an API app id) into the canonical
// model. New sources register themselves in init() and need nothing else to appear in the
// CLI, MCP and docs.
package sources

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// Source reads apps from one kind of input.
type Source interface {
	Info() Info
	// Match reports whether ref looks like this source's input (cheap, no network).
	Match(ref string) bool
	Load(ctx context.Context, ref string) (*model.App, error)
}

// Info describes a source for people and agents.
type Info struct {
	Name    string   `json:"name"`              // e.g. "digitalocean"
	Title   string   `json:"title"`             // e.g. "DigitalOcean App Platform"
	Status  string   `json:"status"`            // available, planned
	Refs    []string `json:"refs"`              // accepted reference forms, as examples
	Secrets string   `json:"secrets,omitempty"` // how secret values are obtained
}

var registry []Source

// Register adds a source.
func Register(s Source) { registry = append(registry, s) }

// All returns every source, available ones first.
func All() []Info {
	var out []Info
	for _, s := range registry {
		out = append(out, s.Info())
	}
	out = append(out, planned...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Status == "available" && out[j].Status != "available" })
	return out
}

// planned sources, listed so people and agents can see what's coming.
var planned = []Info{
	{Name: "digitalocean-api", Title: "DigitalOcean App Platform (API, read-only token)", Status: "planned", Refs: []string{"do:<app-id>"}},
	{Name: "render", Title: "Render (API and render.yaml)", Status: "planned", Refs: []string{"render.yaml", "render:<service-id>"}},
	{Name: "railway", Title: "Railway (API and railway.json)", Status: "planned", Refs: []string{"railway:<project-id>"}},
	{Name: "heroku", Title: "Heroku (Platform API, app.json, Procfile)", Status: "planned", Refs: []string{"heroku:<app-name>"}},
	{Name: "fly", Title: "Fly.io (Machines API and fly.toml)", Status: "planned", Refs: []string{"fly.toml"}},
	{Name: "vercel", Title: "Vercel (static and Node only)", Status: "planned", Refs: []string{"vercel:<project>"}},
}

// Load finds the source for ref and reads the app. A directory is searched for a known
// spec file.
func Load(ctx context.Context, ref string) (*model.App, error) {
	resolved, err := resolve(ref)
	if err != nil {
		return nil, err
	}
	for _, s := range registry {
		if s.Match(resolved) {
			return s.Load(ctx, resolved)
		}
	}
	return nil, &UnknownError{Ref: ref}
}

// UnknownError means no source recognises the reference.
type UnknownError struct{ Ref string }

func (e *UnknownError) Error() string {
	return fmt.Sprintf("no source recognises %q", e.Ref)
}

// specFiles are looked for, in order, when ref is a directory.
var specFiles = []string{".do/app.yaml", ".do/app.yml", ".do/deploy.template.yaml", "app.yaml"}

func resolve(ref string) (string, error) {
	if strings.Contains(ref, ":") && !strings.HasPrefix(ref, "/") && !filepath.IsAbs(ref) && !strings.HasPrefix(ref, ".") {
		return ref, nil // an API reference such as do:<id>
	}
	st, err := os.Stat(ref)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", ref, err)
	}
	if !st.IsDir() {
		return ref, nil
	}
	for _, f := range specFiles {
		p := filepath.Join(ref, f)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", &UnknownError{Ref: ref}
}
