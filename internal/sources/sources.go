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
	"slices"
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

// SecretReader is implemented by sources that can read secret values themselves (Heroku config
// vars, Render env vars, ...). It's called only at apply time; the values go straight to the
// server and are never shown. Variables it can read are marked EnvVar.FromSource by Load.
type SecretReader interface {
	SecretValues(ctx context.Context, app *model.App) (map[string]string, error)
}

// Lister is implemented by API sources that can list the apps in an account.
type Lister interface {
	List(ctx context.Context) ([]AppRef, error)
}

// AppRef is one app in an account.
type AppRef struct {
	Ref    string `json:"ref"` // what to pass to analyze/plan, e.g. do:7f3a...
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"` // region, components, last deploy, ...
}

// Info describes a source for people and agents.
type Info struct {
	Name string `json:"name"` // e.g. "digitalocean-api"
	// Kind is the platform the source reads (model.Origin.Kind, which gotcha rules match on),
	// e.g. "digitalocean-app-platform": a platform's API and file sources share it.
	Kind  string   `json:"kind"`
	Title string   `json:"title"` // e.g. "DigitalOcean App Platform (API)"
	Refs  []string `json:"refs"`  // accepted reference forms, as examples
	// TokenEnv lists env vars an API source reads its token from (empty for files).
	TokenEnv []string `json:"token_env,omitempty"`
	// TokenHelp says where to create a (read-only) token.
	TokenHelp string `json:"token_help,omitempty"`
	// Secrets says how secret values are obtained.
	Secrets string `json:"secrets,omitempty"`
	// Prefix is the reference prefix of an API source ("do", "heroku", ...), "" for files.
	Prefix string `json:"prefix,omitempty"`
}

var registry []Source

// Register adds a source.
func Register(s Source) { registry = append(registry, s) }

// All returns every source, by name.
func All() []Info {
	var out []Info
	for _, s := range registry {
		out = append(out, s.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ByName returns a source by its Info name or API prefix.
func ByName(name string) (Source, bool) {
	for _, s := range registry {
		if i := s.Info(); i.Name == name || (i.Prefix != "" && i.Prefix == name) {
			return s, true
		}
	}
	return nil, false
}

// For returns the source that reads ref (after resolving a directory), or nil.
func For(ref string) Source {
	resolved, err := resolve(ref)
	if err != nil {
		return nil
	}
	for _, s := range registry {
		if s.Match(resolved) {
			return s
		}
	}
	return nil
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

// specFiles are looked for, in order, when ref is a directory: the order `paasout docs sources`
// gives (Go initialises the source packages in import-path order, so registration order can't
// set it). File sources add theirs with RegisterSpecFile; a file not listed here goes last.
var specFiles = []string{".do/app.yaml", ".do/app.yml", ".do/deploy.template.yaml",
	"fly.toml", "railway.json", "railway.toml", "vercel.json", "netlify.toml", "app.json", "heroku.yml", "Procfile",
	"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml", "render.yaml", "render.yml"}

// RegisterSpecFile adds a file name (relative to a repo root) that marks a source's input.
func RegisterSpecFile(name string) {
	if !slices.Contains(specFiles, name) {
		specFiles = append(specFiles, name)
	}
}

func resolve(ref string) (string, error) {
	if IsAPIRef(ref) {
		return ref, nil // an API reference such as do:<id>
	}
	st, err := os.Stat(ref)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", ref, err)
	}
	if !st.IsDir() {
		return ref, nil
	}
	// The first spec file a source accepts: one that exists but no source reads (an Expo
	// app.json) mustn't hide another (vercel.json).
	for _, f := range specFiles {
		p := filepath.Join(ref, f)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		for _, s := range registry {
			if s.Match(p) {
				return p, nil
			}
		}
	}
	return "", &UnknownError{Ref: ref}
}

// IsAPIRef reports whether ref looks like prefix:id (not a path).
func IsAPIRef(ref string) bool {
	prefix, _, ok := strings.Cut(ref, ":")
	if !ok || prefix == "" || strings.ContainsAny(prefix, "/\\.") || filepath.IsAbs(ref) {
		return false
	}
	_, err := os.Stat(ref)
	return err != nil
}
