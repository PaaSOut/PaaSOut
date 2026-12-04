// Package runtimes is the registry of what migrated apps run on afterwards (Docker Compose +
// Caddy, Coolify, Dokploy, Kamal, Dokku). A runtime turns the canonical model into files
// (always inspectable with `paasout export`), says what it needs on a server (PlanServer), and
// deploys there (Deploy). Everything else — creating servers, probing them, capacity and
// clash checks, approvals — is shared and lives in package migrate.
package runtimes

import (
	"context"
	"io"
	"slices"
	"sort"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
)

// Runtime generates, plans and deploys an app for one target runtime.
type Runtime interface {
	Info() Info
	// Generate turns the app into files. It must be deterministic: plan ids hash its output.
	Generate(app *model.App, opts Options) (*Bundle, error)
	// PlanServer returns the runtime's own setup actions for this server (install the runtime,
	// set up a proxy, ...) and findings (blockers such as a port owned by something else). It
	// only reads. Facts is nil for a server that doesn't exist yet (a fresh Ubuntu with Docker).
	PlanServer(s ServerState) ServerPlan
	// Deploy puts the app on the server and starts it. It must be safe to run again, and must
	// leave a manifest at ManifestPath(app) so later plans can see the app.
	Deploy(ctx context.Context, d *Deployment) error
}

// Info describes a runtime.
type Info struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Notes string `json:"notes,omitempty"`
	// Needs lists env-file settings the runtime may use (e.g. COOLIFY_API_TOKEN), for docs.
	Needs []string `json:"needs,omitempty"`
	// DataMove is true when Deploy reports Deployment.DBEndpoints, so PaaSOut can copy a
	// database's data onto the server (--databases move).
	DataMove bool `json:"data_move,omitempty"`
}

// DBEndpoint is how a container on the server reaches one of the app's databases there, with
// credentials allowed to restore a full dump (create tables, triggers, routines).
type DBEndpoint struct {
	Engine   model.Engine `json:"engine"`
	Version  string       `json:"version,omitempty"` // major version, for the client image
	Network  string       `json:"network"`           // Docker network to join
	Host     string       `json:"host"`
	Port     string       `json:"port"`
	User     string       `json:"user"`
	Password string       `json:"-"`
	Database string       `json:"database"`
}

// Options shape the generated files.
type Options struct {
	// ServerIP, when known, makes the preview hostname concrete; otherwise it's filled on the server.
	ServerIP string
	// AppName overrides the app's name on the server (must be unique per server).
	AppName string
	// Skip names the features the plan opts out of (--skip), such as FeatureDeployOnPush.
	Skip []string
}

// Skipped reports whether the options opt out of a feature.
func (o Options) Skipped(feature string) bool { return slices.Contains(o.Skip, feature) }

// FeatureDeployOnPush is the --skip name for redeploying when the app's branch changes.
const FeatureDeployOnPush = "deploy-on-push"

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
	// Dir is the app's directory on the server (Root/apps/<app>).
	Dir   string `json:"dir"`
	Files []File `json:"files"`
	// SecretKeys are the env keys whose values must be supplied at deploy time.
	SecretKeys []string `json:"secret_keys"`
	// Manifest summarises the app for server-level checks (capacity, clashes).
	Manifest Manifest `json:"manifest"`
	// DBEndpoints are the app's databases on the server as the runtime will create them (no
	// passwords; DBPasswordVars names the server-side variable holding each one).
	DBEndpoints    map[string]DBEndpoint `json:"db_endpoints,omitempty"`
	DBPasswordVars map[string]string     `json:"-"`
	// DBServices are the runtime's names for every database it runs for the app, whatever the
	// engine: what stopping or restarting the app leaves alone.
	DBServices []string `json:"db_services,omitempty"`
	// Summary says in one line what deploying does, for the plan (e.g. "Builds images on the
	// server, runs migrate first, then starts web, worker").
	Summary string `json:"summary,omitempty"`
	// AutoDeploy says what redeploys the app on a push, for the plan (e.g. "Redeploy on push
	// to main, checked every minute"); empty when nothing on the server does.
	AutoDeploy string `json:"auto_deploy,omitempty"`
}

// Root is PaaSOut's directory on every server; every runtime keeps each app's files (at least
// its paasout.json manifest) in Root/apps/<app>.
const Root = "/opt/paasout"

// GitHubHeaderKey is the git setting that carries PAASOUT_GIT_TOKEN (a GitHub token, sent as
// x-access-token) in an HTTP header: scoped to github.com, so no other git host ever gets it.
const GitHubHeaderKey = "http.https://github.com/.extraHeader"

// AppDir is an app's directory on the server.
func AppDir(app string) string { return Root + "/apps/" + app }

// ManifestPath is where an app's manifest lives on the server.
func ManifestPath(app string) string { return AppDir(app) + "/paasout.json" }

// Manifest is stored on the server next to each app (paasout.json), so a later migration to
// the same server can see what's already there, whatever runtime deployed it.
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

// Facts is what a read-only probe learns about a server.
type Facts struct {
	OS           string          `json:"os"`
	Arch         string          `json:"arch"`
	MemoryMB     int             `json:"memory_mb"`
	MemoryFreeMB int             `json:"memory_available_mb"`
	DiskFreeGB   int             `json:"disk_free_gb"`
	Docker       string          `json:"docker,omitempty"` // version, "" if missing
	Compose      string          `json:"compose,omitempty"`
	Tools        map[string]bool `json:"tools"`             // git, curl, openssl, ...
	Port80       string          `json:"port_80,omitempty"` // the process listening, if any
	Port443      string          `json:"port_443,omitempty"`
	// Containers are the names of running containers (at most 100).
	Containers []string `json:"containers,omitempty"`
	// Markers are files and commands that identify installed runtimes ("edge", "coolify",
	// "dokploy", "dokku", "kamal-proxy").
	Markers  map[string]bool `json:"markers,omitempty"`
	Apps     []Manifest      `json:"apps,omitempty"` // apps PaaSOut already deployed here
	PublicIP string          `json:"public_ip,omitempty"`
	// AutoSecurityUpdates is whether unattended-upgrades installs security updates; PasswordSSH
	// is whether sshd accepts passwords. nil when the probe couldn't tell.
	AutoSecurityUpdates *bool `json:"auto_security_updates,omitempty"`
	PasswordSSH         *bool `json:"password_ssh,omitempty"`
}

// Has reports whether a marker was found.
func (f *Facts) Has(marker string) bool { return f != nil && f.Markers[marker] }

// Action is one step apply will take.
type Action struct {
	ID     string          `json:"id"`
	Effect commands.Effect `json:"effect"`
	Title  string          `json:"title"`
	Detail string          `json:"detail,omitempty"`
}

// ServerState is what PlanServer looks at.
type ServerState struct {
	// New is true for a server PaaSOut will create (Facts is nil then).
	New    bool
	Facts  *Facts
	Bundle *Bundle
	// Settings are the keys (never values) of PAASOUT_* and runtime settings in the env file.
	Settings map[string]bool
}

// ServerPlan is a runtime's contribution to a plan.
type ServerPlan struct {
	Actions  []Action          `json:"actions"`
	Findings []gotchas.Finding `json:"findings"`
}

// Server is a machine PaaSOut can run commands on and copy files to.
type Server interface {
	// Run runs a bash script on the server as root; output lines go to out.
	Run(ctx context.Context, script string, out io.Writer) error
	// Upload writes a file on the server (absolute path), creating directories.
	Upload(ctx context.Context, path string, content []byte, mode uint32) error
	// Host is user@address.
	Host() string
}

// Deployment is everything Deploy gets.
type Deployment struct {
	Server Server
	Bundle *Bundle
	// AppEnv are the app's secret values (exactly Bundle.SecretKeys).
	AppEnv map[string]string
	// Settings are PaaSOut and runtime settings from the env file (PAASOUT_*, COOLIFY_*, ...),
	// never given to the app.
	Settings map[string]string
	// Address is the server's public IP.
	Address string
	// Progress reports a step; Output reports a line of remote output (redacted by the caller).
	Progress func(step, message string)
	Output   io.Writer
	// DBEndpoints is filled by runtimes with DataMove: binding name → how to reach that
	// database on the server after Deploy.
	DBEndpoints map[string]DBEndpoint
	// AddSecret registers values the runtime creates or learns on the server (database
	// passwords, API tokens, keys) so the caller scrubs them from all output too. May be nil.
	AddSecret func(values ...string)
}

// Preflighter is implemented by runtimes that can check, before apply creates or changes
// anything (a new server, the runtime's install), that the deploy can do what it will need to
// (e.g. that PAASOUT_GIT_TOKEN may add a deploy key to the repo). d has the bundle, settings
// and progress, but no Server or Address: the server may not exist yet. It only reads, and
// returns an error that says what to fix.
type Preflighter interface {
	Preflight(ctx context.Context, d *Deployment) error
}

// DataRuntime is implemented by runtimes with DataMove, so a later step (cutover) can find the
// app's databases on the server and restart the app without redeploying.
type DataRuntime interface {
	// FindDatabases fills d.DBEndpoints for the deployed app.
	FindDatabases(ctx context.Context, d *Deployment) error
	// Restart restarts the app's long-running components (after a final data copy).
	Restart(ctx context.Context, d *Deployment) error
}

// AppStopper is implemented by runtimes that can stop the app's own components (never its
// databases), so nothing writes to the server's database during the final copy.
type AppStopper interface {
	Stop(ctx context.Context, d *Deployment) error
}

// Remover is implemented by runtimes that can take a deployed app off a server (paasout remove).
// d.Bundle names the app and its directory only (no files). Remove stops and removes what the
// runtime set up for the app (containers, routes, its applications in the platform), keeps the
// app's data (databases, volumes) unless deleteData, and returns where the kept data is, one
// line each. It never touches another app, the shared edge or the runtime itself. The caller
// removes the rest: cron files, backups, the app's directory, the inventory entry.
type Remover interface {
	Remove(ctx context.Context, d *Deployment, deleteData bool) (kept []string, err error)
}

var registry = map[string]Runtime{}

// Register adds a runtime.
func Register(r Runtime) { registry[r.Info().Name] = r }

// Get returns a runtime by name.
func Get(name string) (Runtime, bool) {
	r, ok := registry[name]
	return r, ok
}

// All lists every runtime, by name.
func All() []Info {
	var out []Info
	for _, r := range registry {
		out = append(out, r.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names lists the runtime names.
func Names() []string {
	var out []string
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
