// Package runtimes is the registry of what migrated apps run on afterwards: plain Docker
// Compose + Caddy now; Coolify, Dokploy, Kamal and Dokku next. A runtime turns the canonical
// model into files (always inspectable with `paasout export`) and knows how to deploy them
// to a server.
package runtimes

import (
	"context"
	"io"
	"sort"

	"github.com/hillelcoren/paasout/internal/model"
)

// Runtime generates and deploys an app for one target runtime.
type Runtime interface {
	Info() Info
	Generate(app *model.App, opts Options) (*Bundle, error)
}

// Deployer is implemented by runtimes that can deploy a bundle to a server.
type Deployer interface {
	Deploy(ctx context.Context, srv Server, b *Bundle, secrets map[string]string, progress func(string)) error
}

// Info describes a runtime.
type Info struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Status string `json:"status"` // available, planned
	Notes  string `json:"notes,omitempty"`
}

// Options shape the generated files.
type Options struct {
	// ServerIP, when known, makes the preview hostname concrete; otherwise it's filled on the server.
	ServerIP string
	// AppName overrides the app's name on the server (must be unique per server).
	AppName string
}

// File is one generated file. Paths are relative to the app's directory on the server.
type File struct {
	Path    string `json:"path"`
	Content []byte `json:"-"`
	Mode    uint32 `json:"mode"`
}

// Bundle is everything a runtime generated for one app.
type Bundle struct {
	Runtime string `json:"runtime"`
	App     string `json:"app"`
	// Dir is the app's directory on the server.
	Dir   string `json:"dir"`
	Files []File `json:"files"`
	// SecretKeys are the env keys whose values must be supplied at deploy time.
	SecretKeys []string `json:"secret_keys"`
	// Manifest summarises the app for server-level checks (capacity, clashes).
	Manifest Manifest `json:"manifest"`
}

// Manifest is stored on the server next to each app (paasout.json), so a later migration to
// the same server can see what's already there.
type Manifest struct {
	App        string   `json:"app"`
	Runtime    string   `json:"runtime"`
	MemoryMB   int      `json:"memory_mb"`
	Domains    []string `json:"domains,omitempty"`
	Components []string `json:"components"`
	Health     string   `json:"health,omitempty"` // the main service's health check path
	Source     string   `json:"source"`
	Version    string   `json:"paasout_version"`
}

// Server is a machine PaaSOut can run commands on and copy files to.
type Server interface {
	// Run runs a shell script on the server; output lines go to out.
	Run(ctx context.Context, script string, out io.Writer) error
	// Upload writes a file on the server (absolute path), creating directories.
	Upload(ctx context.Context, path string, content []byte, mode uint32) error
	Host() string
}

var registry = map[string]Runtime{}

// Register adds a runtime.
func Register(r Runtime) { registry[r.Info().Name] = r }

// Get returns a runtime by name.
func Get(name string) (Runtime, bool) {
	r, ok := registry[name]
	return r, ok
}

var planned = []Info{
	{Name: "coolify", Title: "Coolify", Status: "planned", Notes: "Installs Coolify on the server and creates the app through its API; keeps deploy-on-push and a web UI."},
	{Name: "dokploy", Title: "Dokploy", Status: "planned"},
	{Name: "kamal", Title: "Kamal", Status: "planned"},
	{Name: "dokku", Title: "Dokku", Status: "planned"},
}

// All lists every runtime, available ones first.
func All() []Info {
	var out []Info
	for _, r := range registry {
		out = append(out, r.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return append(out, planned...)
}

// Names lists the available runtime names.
func Names() []string {
	var out []string
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
