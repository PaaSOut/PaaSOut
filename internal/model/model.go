// Package model is PaaSOut's canonical app model: every source (a DO App Platform spec, a
// render.yaml, a Heroku app, ...) is translated into an App, and every runtime (Compose,
// Coolify, Kamal, ...) is generated from one. Nothing in here knows about a specific PaaS.
package model

import (
	"regexp"
	"sort"
	"strings"
)

// App is one application as it ran on its PaaS: its components, settings and dependencies.
type App struct {
	Name   string `json:"name"`
	Source Origin `json:"source"`
	// Region is the source's region, kept to suggest a nearby target region.
	Region     string      `json:"region,omitempty"`
	Env        []EnvVar    `json:"env,omitempty"` // shared by every component
	Components []Component `json:"components"`
	Databases  []Database  `json:"databases,omitempty"`
	Domains    []Domain    `json:"domains,omitempty"`
	// Unmapped lists source settings PaaSOut read but has no equivalent for (dotted paths).
	Unmapped []string `json:"unmapped,omitempty"`
	// SourceReadable lists env keys whose values the source can read at apply (kept here too,
	// because --databases move rewrites some of those variables into bindings).
	SourceReadable []string `json:"source_readable,omitempty"`
	// Extra holds source facts that gotcha rules read (e.g. "vpc", "log_destinations").
	Extra map[string]string `json:"extra,omitempty"`
}

// Origin says where an App was read from.
type Origin struct {
	Kind string `json:"kind"`         // e.g. "digitalocean-app-platform"
	Ref  string `json:"ref"`          // a file path or an app id
	ID   string `json:"id,omitempty"` // the PaaS's own id, when read from its API
}

// Kind of component.
type Kind string

const (
	KindService    Kind = "service"     // long-running, receives HTTP
	KindWorker     Kind = "worker"      // long-running, no HTTP
	KindJob        Kind = "job"         // runs to completion (pre/post deploy, or on a schedule)
	KindStaticSite Kind = "static_site" // built files served over HTTP
)

// JobTrigger says when a job runs.
type JobTrigger string

const (
	TriggerPreDeploy    JobTrigger = "pre_deploy"
	TriggerPostDeploy   JobTrigger = "post_deploy"
	TriggerFailedDeploy JobTrigger = "failed_deploy"
	TriggerSchedule     JobTrigger = "schedule"
	TriggerManual       JobTrigger = "manual"
)

// Component is one process type of an App.
type Component struct {
	Name string `json:"name"`
	Kind Kind   `json:"kind"`
	// Build says how to get the component's image.
	Build Build `json:"build"`
	// Command overrides the image's start command (a shell string), if set.
	Command string   `json:"command,omitempty"`
	Env     []EnvVar `json:"env,omitempty"`

	// HTTP (services and static sites).
	HTTPPort int     `json:"http_port,omitempty"`
	Routes   []Route `json:"routes,omitempty"`
	// Private is true for a service only other components reach (e.g. a Render private
	// service): it must never be published, not even as the default site of an app without
	// routes.
	Private     bool         `json:"private,omitempty"`
	HealthCheck *HealthCheck `json:"health_check,omitempty"`

	// Scale.
	Instances int     `json:"instances,omitempty"`
	Autoscale *Range  `json:"autoscale,omitempty"`
	MemoryMB  int     `json:"memory_mb,omitempty"`
	CPUs      float64 `json:"cpus,omitempty"`
	SizeSlug  string  `json:"size_slug,omitempty"` // the source's own size name

	// Jobs.
	Trigger  JobTrigger `json:"trigger,omitempty"`
	Schedule string     `json:"schedule,omitempty"`  // cron, for TriggerSchedule
	TimeZone string     `json:"time_zone,omitempty"` // the schedule's time zone ("" = UTC)

	// Volumes are the directories the component keeps files in across deploys.
	Volumes []Volume `json:"volumes,omitempty"`

	// Static sites.
	OutputDir     string `json:"output_dir,omitempty"`
	IndexDocument string `json:"index_document,omitempty"`
	ErrorDocument string `json:"error_document,omitempty"`
	CatchAll      string `json:"catchall_document,omitempty"`
}

// Volume is a persistent disk or volume a component writes to (uploads, SQLite files): files
// that outlive a deploy. Components that name the same volume share it.
type Volume struct {
	Name   string `json:"name"`              // the platform's name for it
	Path   string `json:"path"`              // where the component sees it
	SizeGB int    `json:"size_gb,omitempty"` // its size on the platform, when declared
}

// VolumeName is a volume's name on the server: <app>--<volume>, in lowercase letters, digits
// and hyphens. A slug never contains "--", so two apps' volumes never meet (blog + main-data
// and blog-main + data stay apart).
func VolumeName(app, volume string) string { return Slug(app) + "--" + Slug(volume) }

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

var appNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidAppName reports whether s can be an app's name on a server: lowercase letters, digits
// and single hyphens, not starting or ending with one. It is then its own Slug, so no two apps
// share a volume (VolumeName), and never contains "--", the separator of PaaSOut's per-app
// names (volumes, cron files).
func ValidAppName(s string) bool { return appNameRe.MatchString(s) }

// Slug is s in lowercase letters, digits and single hyphens.
func Slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Build says where a component's code comes from and how it becomes an image.
type Build struct {
	// Exactly one of Git or Image is set.
	Git   *GitSource `json:"git,omitempty"`
	Image *ImageRef  `json:"image,omitempty"`

	SourceDir  string `json:"source_dir,omitempty"` // within the repo
	Dockerfile string `json:"dockerfile,omitempty"` // relative to the repo root; empty = buildpack
	Buildpack  string `json:"buildpack,omitempty"`  // a hint, e.g. "php", "node-js"
	Command    string `json:"command,omitempty"`    // a build command (buildpacks, static sites)
}

// Key identifies builds that produce the same image, so components can share one.
func (b Build) Key() string {
	if b.Image != nil {
		return "image:" + b.Image.String()
	}
	if b.Git == nil {
		return ""
	}
	return "git:" + b.Git.URL + "#" + b.Git.Branch + ":" + b.SourceDir + ":" + b.Dockerfile + ":" + b.Command
}

// GitSource is a repository and branch.
type GitSource struct {
	Provider     string `json:"provider,omitempty"` // github, gitlab, bitbucket, git
	Repo         string `json:"repo"`               // owner/name, or a URL for plain git
	URL          string `json:"url"`                // clone URL
	Branch       string `json:"branch,omitempty"`
	DeployOnPush bool   `json:"deploy_on_push,omitempty"`
	// DeployOnPushUnknown: the source can't tell whether pushes deployed the app (DeployOnPush
	// is then false).
	DeployOnPushUnknown bool `json:"deploy_on_push_unknown,omitempty"`
}

// ImageRef is a prebuilt container image.
type ImageRef struct {
	Registry   string `json:"registry,omitempty"` // e.g. registry.digitalocean.com/myreg, docker.io
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	// RegistryKind is the PaaS's name for the registry, e.g. "DOCR", "DOCKER_HUB", "GHCR".
	RegistryKind string `json:"registry_kind,omitempty"`
}

func (i ImageRef) String() string {
	s := i.Repository
	if i.Registry != "" {
		s = i.Registry + "/" + s
	}
	if i.Digest != "" {
		return s + "@" + i.Digest
	}
	if i.Tag != "" {
		return s + ":" + i.Tag
	}
	return s + ":latest"
}

// EnvScope says when a variable is available.
type EnvScope string

const (
	ScopeRuntime EnvScope = "runtime"
	ScopeBuild   EnvScope = "build"
	ScopeBoth    EnvScope = "both"
)

// EnvVar is one environment variable. A secret's value is never kept in the model: Secret is
// true and Value is empty, and the value is supplied at apply time (an env file, the source
// API or the keychain) and goes straight to the target.
type EnvVar struct {
	Key    string   `json:"key"`
	Value  string   `json:"value,omitempty"`
	Secret bool     `json:"secret,omitempty"`
	Scope  EnvScope `json:"scope,omitempty"`
	// Bindings are the ${...} references inside Value, e.g. "_self.COMMIT_HASH", "db.DATABASE_URL".
	Bindings []string `json:"bindings,omitempty"`
	// FromSource is true when the source can read this secret's value itself at apply time
	// (e.g. Heroku config vars), so the user needn't put it in an env file.
	FromSource bool `json:"from_source,omitempty"`
}

// InBuild reports whether the variable is needed at build time.
func (e EnvVar) InBuild() bool { return e.Scope == ScopeBuild || e.Scope == ScopeBoth }

// InRuntime reports whether the variable is needed at run time.
func (e EnvVar) InRuntime() bool {
	return e.Scope == "" || e.Scope == ScopeRuntime || e.Scope == ScopeBoth
}

// Route maps a path prefix to a component.
type Route struct {
	Path               string `json:"path"`
	PreservePathPrefix bool   `json:"preserve_path_prefix,omitempty"`
	Domain             string `json:"domain,omitempty"` // empty = every domain
}

// HealthCheck is an HTTP (or TCP, when Path is empty) readiness check.
type HealthCheck struct {
	Path                string `json:"path,omitempty"`
	Port                int    `json:"port,omitempty"`
	InitialDelaySeconds int    `json:"initial_delay_seconds,omitempty"`
	PeriodSeconds       int    `json:"period_seconds,omitempty"`
	TimeoutSeconds      int    `json:"timeout_seconds,omitempty"`
	FailureThreshold    int    `json:"failure_threshold,omitempty"`
}

// Range is a min/max pair.
type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Engine of a database.
type Engine string

const (
	EnginePostgres Engine = "postgres"
	EngineMySQL    Engine = "mysql"
	EngineRedis    Engine = "redis"
	EngineValkey   Engine = "valkey"
	EngineMongo    Engine = "mongodb"
	EngineOther    Engine = "other"
)

// Database is a data store the app depends on.
type Database struct {
	Name    string `json:"name"` // the binding name, e.g. "db" for ${db.DATABASE_URL}
	Engine  Engine `json:"engine"`
	Version string `json:"version,omitempty"`
	// Managed is true when the PaaS attached an external managed cluster (it survives the
	// migration and can stay attached); false for a dev database that lives and dies with the app.
	Managed     bool   `json:"managed,omitempty"`
	ClusterName string `json:"cluster_name,omitempty"`
	DBName      string `json:"db_name,omitempty"`
	DBUser      string `json:"db_user,omitempty"`
	// Inferred is true when the database wasn't declared but read from env vars (DB_HOST, ...).
	Inferred bool `json:"inferred,omitempty"`
	// EnvKeys maps connection fields (url, host, port, database, user, password) to the app's
	// env keys that carry them, for databases the app reaches through its own variables.
	EnvKeys map[string]string `json:"env_keys,omitempty"`
	// Moved is true when the database is to be recreated on the server and its data copied
	// there (--databases move); the source connection then comes from the old values of EnvKeys.
	Moved bool `json:"moved,omitempty"`
	// Kept is true when the user chose to leave the database where it is (--keep): it stays
	// attached even with --databases move.
	Kept bool `json:"kept,omitempty"`
}

// Domain is a hostname the app answers on.
type Domain struct {
	Name     string `json:"name"`
	Primary  bool   `json:"primary,omitempty"`
	Wildcard bool   `json:"wildcard,omitempty"`
	Zone     string `json:"zone,omitempty"` // the DNS zone, when the PaaS manages DNS
}

// Component returns the named component, or nil.
func (a *App) Component(name string) *Component {
	for i := range a.Components {
		if a.Components[i].Name == name {
			return &a.Components[i]
		}
	}
	return nil
}

// ComponentsOf returns the components of the given kinds, in spec order.
func (a *App) ComponentsOf(kinds ...Kind) []*Component {
	var out []*Component
	for i := range a.Components {
		for _, k := range kinds {
			if a.Components[i].Kind == k {
				out = append(out, &a.Components[i])
				break
			}
		}
	}
	return out
}

// AllEnv returns every variable of the app and its components, with the component name
// ("" for app-level ones).
func (a *App) AllEnv() []ScopedEnv {
	var out []ScopedEnv
	for _, e := range a.Env {
		out = append(out, ScopedEnv{EnvVar: e})
	}
	for _, c := range a.Components {
		for _, e := range c.Env {
			out = append(out, ScopedEnv{Component: c.Name, EnvVar: e})
		}
	}
	return out
}

// ScopedEnv is an EnvVar with the component it belongs to.
type ScopedEnv struct {
	Component string `json:"component,omitempty"`
	EnvVar
}

// SecretNames returns the sorted, de-duplicated names of every secret variable.
func (a *App) SecretNames() []string {
	seen := map[string]bool{}
	for _, e := range a.AllEnv() {
		if e.Secret {
			seen[e.Key] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// HasEnv reports whether any variable (app or component level) has the key.
func (a *App) HasEnv(key string) bool {
	for _, e := range a.AllEnv() {
		if e.Key == key {
			return true
		}
	}
	return false
}

// EffectiveEnv is the env of a component: app-level variables overridden by its own.
func (a *App) EffectiveEnv(c *Component) []EnvVar {
	idx := map[string]int{}
	var out []EnvVar
	for _, e := range a.Env {
		idx[e.Key] = len(out)
		out = append(out, e)
	}
	for _, e := range c.Env {
		if i, ok := idx[e.Key]; ok {
			out[i] = e
			continue
		}
		idx[e.Key] = len(out)
		out = append(out, e)
	}
	return out
}

// DatabaseMemoryMB is the RAM PaaSOut allows for a database of this engine running on the
// server, when sizing it (no runtime caps a database's memory: this is a typical small
// working set, not a limit). Unknown engines get none.
func DatabaseMemoryMB(e Engine) int {
	switch e {
	case EnginePostgres, EngineMongo:
		return 512
	case EngineMySQL:
		return 768
	case EngineRedis, EngineValkey:
		return 128
	}
	return 0
}

// OnServer reports whether the database runs on the server after the move: moved there
// (--databases move) or a dev database recreated there. Attached and kept ones stay put.
func (d Database) OnServer() bool { return !d.Kept && (d.Moved || !d.Managed) }

// DatabasesMemoryMB is the RAM allowed for the databases that run on the server.
func (a *App) DatabasesMemoryMB() int {
	total := 0
	for _, d := range a.Databases {
		if d.OnServer() {
			total += DatabaseMemoryMB(d.Engine)
		}
	}
	return total
}

// TotalMemoryMB sums memory over every long-running instance (services, workers, static
// sites count 0 since a static file server is tiny), plus DatabasesMemoryMB for the databases
// that run on the server.
func (a *App) TotalMemoryMB() int {
	total := a.DatabasesMemoryMB()
	for _, c := range a.Components {
		if c.Kind != KindService && c.Kind != KindWorker {
			continue
		}
		n := c.Instances
		if n < 1 {
			n = 1
		}
		total += c.MemoryMB * n
	}
	return total
}
