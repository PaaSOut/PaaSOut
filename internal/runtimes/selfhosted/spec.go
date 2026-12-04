// Package selfhosted is shared by the runtimes that hand an app to a self-hosted platform
// already on (or installed on) the server, through that platform's own API: Coolify and
// Dokploy. It turns the canonical model into a Spec (one platform application per service,
// worker and static site; databases; scheduled tasks; deploy hooks; and the problems that
// can't be mapped), resolves the Spec's placeholders at deploy time, and calls the platform's
// HTTP API from the server itself with curl over ssh, so no port has to be opened.
package selfhosted

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/paasout/paasout/internal/bindings"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/version"
)

// Spec is what an app becomes on a platform. Values may hold placeholders (${paasout:...})
// that Deploy fills in: the preview hostname, a component's private hostname, a database's
// connection details and the commit being deployed. Secret values are never in a Spec.
type Spec struct {
	App          string         `json:"app"`
	Platform     string         `json:"platform"`
	Project      string         `json:"project"`
	Environment  string         `json:"environment"`
	PreviewHost  string         `json:"preview_host"`
	Applications []*Application `json:"applications"`
	Databases    []Database     `json:"databases,omitempty"`
	Tasks        []Task         `json:"scheduled_tasks,omitempty"`
	Hooks        []Hook         `json:"deploy_hooks,omitempty"`
	Problems     []Problem      `json:"problems,omitempty"`
}

// Application is one long-running thing on the platform: a service, a worker or a static site.
type Application struct {
	Name      string     `json:"name"` // <app>-<component>, unique on the platform
	Component string     `json:"component"`
	Kind      model.Kind `json:"kind"`
	Git       *Git       `json:"git,omitempty"`
	Image     string     `json:"image,omitempty"`
	// SourceDir is the build context within the repo ("" = the root).
	SourceDir string `json:"source_dir,omitempty"`
	// Dockerfile is relative to the repo root; "" means a buildpack build.
	Dockerfile string `json:"dockerfile,omitempty"`
	// BuildpackHint is the language the PaaS's buildpack used, when the source says
	// (model.Build.Buildpack), e.g. "go" or "node-js".
	BuildpackHint string   `json:"buildpack_hint,omitempty"`
	BuildCommand  string   `json:"build_command,omitempty"`
	Command       string   `json:"command,omitempty"` // overrides the image's start command
	Port          int      `json:"port,omitempty"`
	Hostname      string   `json:"hostname"` // what other components call it
	Domains       []Domain `json:"domains,omitempty"`
	Health        *Health  `json:"health_check,omitempty"`
	MemoryMB      int      `json:"memory_mb,omitempty"`
	Replicas      int      `json:"replicas,omitempty"`
	Static        *Static  `json:"static,omitempty"`
	DeployOnPush  bool     `json:"deploy_on_push,omitempty"`
	Env           []Env    `json:"env,omitempty"`
	Volumes       []Volume `json:"volumes,omitempty"`
}

// Volume is a persistent Docker volume mounted into an application. Applications that mount
// the same Name share it.
type Volume struct {
	Name string `json:"name"` // model.VolumeName: <app>-<volume>
	Path string `json:"path"`
}

// mount adds a component's volumes to an application, once per path.
func (a *Application) mount(app string, vols []model.Volume) {
	for _, v := range vols {
		if !slices.ContainsFunc(a.Volumes, func(x Volume) bool { return x.Path == v.Path }) {
			a.Volumes = append(a.Volumes, Volume{Name: model.VolumeName(app, v.Name), Path: v.Path})
		}
	}
}

// Buildpack reports whether the platform must detect how to build the code.
func (a *Application) Buildpack() bool { return a.Git != nil && a.Dockerfile == "" }

// Git is a repository and branch.
type Git struct {
	URL    string `json:"url"`
	Repo   string `json:"repo"` // owner/name when known
	Branch string `json:"branch"`
	Host   string `json:"host"` // github.com, gitlab.com, ...
}

// SSHURL is the repo's ssh clone address (for deploy keys).
func (g *Git) SSHURL() string {
	return "git@" + g.Host + ":" + strings.TrimSuffix(g.Repo, ".git") + ".git"
}

// Domain is a hostname (and optional path prefix) routed to an application.
type Domain struct {
	Host        string `json:"host"`           // may be PreviewPlaceholder
	Path        string `json:"path,omitempty"` // "" = every path
	StripPrefix bool   `json:"strip_prefix,omitempty"`
}

// Health is an HTTP health check.
type Health struct {
	Path         string `json:"path"`
	Port         int    `json:"port,omitempty"`
	InitialDelay int    `json:"initial_delay_seconds,omitempty"`
	Period       int    `json:"period_seconds,omitempty"`
	Timeout      int    `json:"timeout_seconds,omitempty"`
	Retries      int    `json:"retries,omitempty"`
}

// Static describes a static site's output.
type Static struct {
	OutputDir string `json:"output_dir"`
	SPA       bool   `json:"spa,omitempty"`
}

// Env is one variable. Secret ones take their value from the deploy's AppEnv (the env file or
// the source); the others carry a value that may hold placeholders.
type Env struct {
	Key     string `json:"key"`
	Value   string `json:"value,omitempty"`
	Secret  bool   `json:"secret,omitempty"`
	Build   bool   `json:"build,omitempty"`
	Runtime bool   `json:"runtime,omitempty"`
}

// Database is a dev database the platform runs for the app.
type Database struct {
	Binding  string       `json:"binding"` // the name the app's ${binding.X} references use
	Name     string       `json:"name"`    // <app>-<binding> on the platform
	Engine   model.Engine `json:"engine"`
	Version  string       `json:"version,omitempty"`
	DBName   string       `json:"db_name,omitempty"`
	User     string       `json:"user,omitempty"`
	Password string       `json:"-"` // filled at deploy time, never recorded
}

// Task is a scheduled job, run in the container of an application built from the same code.
type Task struct {
	Name      string `json:"name"`
	Component string `json:"component"`
	Schedule  string `json:"schedule"`
	TimeZone  string `json:"time_zone,omitempty"`
	Command   string `json:"command"`
	RunsIn    string `json:"runs_in"` // an Application's Name
}

// Hook is a job that runs around a deploy, in the container of an application.
type Hook struct {
	Name      string           `json:"name"`
	Component string           `json:"component"`
	Trigger   model.JobTrigger `json:"trigger"`
	Command   string           `json:"command"`
	RunsIn    string           `json:"runs_in"`
}

// Problem is something the platform can't do as the PaaS did. Blockers stop the plan.
type Problem struct {
	Severity   gotchas.Severity `json:"severity"`
	Title      string           `json:"title"`
	Detail     string           `json:"detail"`
	Fix        string           `json:"fix,omitempty"`
	Components []string         `json:"components,omitempty"`
}

// Placeholders that Deploy resolves.
const (
	PreviewPlaceholder    = "${paasout:preview_domain}"
	PreviewURLPlaceholder = "${paasout:preview_url}"
	CommitPlaceholder     = "${paasout:commit}"
)

// HostPlaceholder is a component's private hostname on the platform.
func HostPlaceholder(component string) string { return "${paasout:host:" + component + "}" }

// DBPlaceholder is one connection detail (url, host, port, user, password, database) of a database.
func DBPlaceholder(binding, field string) string {
	return "${paasout:db:" + binding + ":" + field + "}"
}

// Options shape Build for one platform.
type Options struct {
	Platform string // "coolify"
	Title    string // "Coolify"
	// Engines are the database engines the platform can run.
	Engines map[model.Engine]bool
}

var nameRe = regexp.MustCompile(`[^a-z0-9-]+`)

// Slug makes a safe name for the platform.
func Slug(s string) string {
	s = nameRe.ReplaceAllString(strings.ToLower(s), "-")
	return strings.Trim(s, "-")
}

// Build turns an app into a Spec.
func Build(app *model.App, ropts runtimes.Options, o Options) (*Spec, error) {
	name := Slug(ropts.AppName)
	if name == "" {
		name = Slug(app.Name)
	}
	if name == "" {
		return nil, fmt.Errorf("the app has no name; pass --name")
	}
	s := &Spec{App: name, Platform: o.Platform, Project: name, Environment: "production",
		PreviewHost: name + "." + PreviewIP(ropts.ServerIP) + ".sslip.io"}
	b := &builder{app: app, spec: s, opts: o, dbs: map[string]bool{}}
	b.databases()
	b.applications()
	b.routes()
	b.jobs()
	return s, nil
}

// PreviewIP is the IP in the preview hostname: the server's when known, else a placeholder.
func PreviewIP(ip string) string {
	if ip == "" {
		return "${paasout:ip}"
	}
	return ip
}

type builder struct {
	app  *model.App
	spec *Spec
	opts Options
	dbs  map[string]bool // bindings of databases the platform runs
}

func (b *builder) problem(sev gotchas.Severity, title, detail, fix string, comps ...string) {
	b.spec.Problems = append(b.spec.Problems, Problem{Severity: sev, Title: title, Detail: detail, Fix: fix, Components: comps})
}

func (b *builder) databases() {
	for _, d := range b.app.Databases {
		if d.Managed {
			continue // stays attached; its values come from the env file
		}
		engine := d.Engine
		if engine == model.EngineValkey && !b.opts.Engines[engine] && b.opts.Engines[model.EngineRedis] {
			engine = model.EngineRedis
			b.problem(gotchas.Info, "Valkey runs as Redis", fmt.Sprintf("%s has no Valkey database; %s gets a Redis database, which speaks the same protocol.", b.opts.Title, d.Name), "")
		}
		if !b.opts.Engines[engine] {
			b.problem(gotchas.Blocker, fmt.Sprintf("%s can't run the %s database %s", b.opts.Title, d.Engine, d.Name),
				fmt.Sprintf("%s has no %s databases.", b.opts.Title, d.Engine),
				"Use an external database and put its connection values in the env file, or choose another runtime.")
			continue
		}
		b.dbs[d.Name] = true
		b.spec.Databases = append(b.spec.Databases, Database{Binding: d.Name, Name: b.spec.App + "-" + Slug(d.Name),
			Engine: engine, Version: d.Version, DBName: orDefault(d.DBName, "app"), User: orDefault(d.DBUser, "app")})
	}
}

func (b *builder) bindCtx() bindings.Context {
	appURL, appDomain := PreviewURLPlaceholder, PreviewPlaceholder
	for _, d := range b.app.Domains {
		if strings.HasPrefix(d.Name, "*.") {
			continue
		}
		if d.Primary || appURL == PreviewURLPlaceholder {
			appURL, appDomain = "https://"+d.Name, d.Name
		}
	}
	return bindings.Context{App: b.app, AppURL: appURL, AppDomain: appDomain,
		Hostname: HostPlaceholder,
		Database: func(name string) (bindings.DB, bool) {
			if !b.dbs[name] {
				return bindings.DB{}, false
			}
			return bindings.DB{URL: DBPlaceholder(name, "url"), Host: DBPlaceholder(name, "host"), Port: DBPlaceholder(name, "port"),
				User: DBPlaceholder(name, "user"), Password: DBPlaceholder(name, "password"), Database: DBPlaceholder(name, "database")}, true
		}}
}

var bindingRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)

// expand resolves a value's bindings; ok=false when one can't be (the value then comes from
// the env file, as a secret).
func (b *builder) expand(v string) (string, bool) {
	ctx := b.bindCtx()
	ok := true
	out := bindingRe.ReplaceAllStringFunc(v, func(m string) string {
		val, resolved := bindings.Resolve(ctx, m[2:len(m)-1])
		if !resolved {
			ok = false
			return m
		}
		return strings.ReplaceAll(val, bindings.CommitHash, CommitPlaceholder)
	})
	return out, ok
}

func (b *builder) applications() {
	for i := range b.app.Components {
		c := &b.app.Components[i]
		if c.Kind == model.KindJob {
			continue
		}
		a := &Application{Name: b.spec.App + "-" + Slug(c.Name), Component: c.Name, Kind: c.Kind,
			SourceDir: strings.Trim(c.Build.SourceDir, "/"), Dockerfile: strings.TrimPrefix(c.Build.Dockerfile, "/"),
			BuildpackHint: c.Build.Buildpack, BuildCommand: c.Build.Command, Command: c.Command, MemoryMB: c.MemoryMB, Replicas: c.Instances,
			Hostname: HostPlaceholder(c.Name)}
		switch {
		case c.Build.Git != nil:
			a.Git = gitOf(c.Build.Git)
			a.DeployOnPush = c.Build.Git.DeployOnPush
		case c.Build.Image != nil:
			a.Image = c.Build.Image.String()
			a.Dockerfile = ""
		default:
			b.problem(gotchas.Blocker, "No code for "+c.Name, "The component has neither a git repository nor an image.", "Add one to the app's spec.", c.Name)
			continue
		}
		if c.Build.Buildpack != "" && a.Dockerfile == "" && a.Git != nil && c.Kind != model.KindStaticSite {
			b.problem(gotchas.Info, c.Name+" is built from source by the platform's builder",
				fmt.Sprintf("On the PaaS it used the %s buildpack; %s detects the language itself.", c.Build.Buildpack, b.opts.Title), "", c.Name)
		}
		switch c.Kind {
		case model.KindService:
			a.Port = c.HTTPPort
			if hc := c.HealthCheck; hc != nil && hc.Path != "" {
				a.Health = &Health{Path: hc.Path, Port: hc.Port, InitialDelay: hc.InitialDelaySeconds, Period: hc.PeriodSeconds,
					Timeout: hc.TimeoutSeconds, Retries: hc.FailureThreshold}
			}
		case model.KindStaticSite:
			a.Port = 80
			a.Static = &Static{OutputDir: strings.Trim(c.OutputDir, "/"), SPA: c.CatchAll != ""}
			if a.Static.OutputDir == "" {
				a.Static.OutputDir = "dist"
				b.problem(gotchas.Warning, "Static site "+c.Name+" has no output directory",
					"The PaaS guessed it (_static, dist, public or build); the platform needs it named. PaaSOut uses dist.",
					"Set output_dir in the app's spec if the build writes elsewhere.", c.Name)
			}
			if c.ErrorDocument != "" && c.ErrorDocument != c.CatchAll {
				b.problem(gotchas.Warning, "Custom error page of "+c.Name+" isn't served",
					fmt.Sprintf("%s serves its own error page instead of %s.", b.opts.Title, c.ErrorDocument), "Configure it in the platform after the move if it matters.", c.Name)
			}
		}
		if c.Autoscale != nil {
			b.problem(gotchas.Warning, c.Name+" doesn't autoscale", fmt.Sprintf("On the PaaS it scaled between %d and %d instances; on one server it runs a fixed number.", c.Autoscale.Min, c.Autoscale.Max), "", c.Name)
		}
		a.Env = b.env(c)
		a.mount(b.spec.App, c.Volumes)
		b.spec.Applications = append(b.spec.Applications, a)
	}
}

func gitOf(g *model.GitSource) *Git {
	out := &Git{URL: g.URL, Repo: g.Repo, Branch: orDefault(g.Branch, "main"), Host: "github.com"}
	if u := g.URL; u != "" {
		rest := u
		if i := strings.Index(rest, "://"); i >= 0 {
			rest = rest[i+3:]
		} else if at := strings.Index(rest, "@"); at >= 0 { // git@host:owner/repo
			rest = strings.Replace(rest[at+1:], ":", "/", 1)
		}
		if at := strings.LastIndex(rest, "@"); at >= 0 && at < strings.Index(rest+"/", "/") {
			rest = rest[at+1:]
		}
		host, p, _ := strings.Cut(rest, "/")
		out.Host = host
		if out.Repo == "" || strings.Contains(out.Repo, "://") {
			out.Repo = strings.TrimSuffix(p, ".git")
		}
	}
	if out.URL == "" && out.Repo != "" {
		out.URL = "https://github.com/" + out.Repo + ".git"
	}
	out.Repo = strings.TrimSuffix(out.Repo, ".git")
	return out
}

func (b *builder) env(c *model.Component) []Env {
	secrets := map[string]bool{}
	for _, k := range b.app.SecretNames() {
		secrets[k] = true
	}
	var out []Env
	seen := map[string]bool{}
	for _, e := range b.app.EffectiveEnv(c) {
		v := Env{Key: e.Key, Build: e.InBuild(), Runtime: e.InRuntime()}
		if e.Secret {
			v.Secret = true
		} else if val, ok := b.expand(e.Value); ok {
			v.Value = val
		} else {
			v.Secret = true // an unresolvable binding: the value comes from the env file
		}
		seen[e.Key] = true
		out = append(out, v)
	}
	if c.Kind == model.KindService && c.HTTPPort > 0 && !seen["PORT"] {
		out = append(out, Env{Key: "PORT", Value: strconv.Itoa(c.HTTPPort), Runtime: true})
	}
	return out
}

// routes gives each HTTP application its hostnames and paths. A route with a domain answers only
// on that host; the others answer on every domain of the app and on the preview hostname.
func (b *builder) routes() {
	var hosts []string
	seen := map[string]bool{}
	for _, d := range b.app.Domains {
		if strings.HasPrefix(d.Name, "*.") || d.Wildcard {
			b.problem(gotchas.Warning, "Wildcard domain "+d.Name+" isn't set up",
				"Wildcard domains need a DNS-challenge certificate, which PaaSOut doesn't configure on the platform.",
				"Add it in the platform's UI after the move.")
			continue
		}
		if !seen[d.Name] {
			seen[d.Name] = true
			hosts = append(hosts, d.Name)
		}
	}
	hosts = append(hosts, PreviewPlaceholder)
	anyRoutes := false
	for _, c := range b.app.Components {
		anyRoutes = anyRoutes || len(c.Routes) > 0
	}
	// Hosts a component claims at a path specifically (ingress authority rules): a catch-all route
	// must not also claim them, or the platform's proxy picks between two equal routers.
	own := map[string]bool{}
	for _, c := range b.app.Components {
		for _, r := range c.Routes {
			if r.Domain != "" {
				own[r.Domain+"|"+strings.TrimSuffix(r.Path, "/")] = true
			}
		}
	}
	first := true
	for _, a := range b.spec.Applications {
		c := b.app.Component(a.Component)
		if a.Kind != model.KindService && a.Kind != model.KindStaticSite {
			continue
		}
		rs := c.Routes
		if !anyRoutes && first && !c.Private { // no routes anywhere: the first public HTTP component is the site
			rs = []model.Route{{Path: "/"}}
			first = false
		}
		strip := map[bool]bool{}
		for _, r := range rs {
			p := strings.TrimSuffix(r.Path, "/")
			hs := hosts
			if r.Domain != "" {
				hs = []string{r.Domain}
			}
			for _, h := range hs {
				if r.Domain == "" && own[h+"|"+p] {
					continue
				}
				a.Domains = append(a.Domains, Domain{Host: h, Path: p, StripPrefix: p != "" && !r.PreservePathPrefix})
			}
			if p != "" {
				strip[!r.PreservePathPrefix] = true
			}
		}
		if len(strip) > 1 {
			b.problem(gotchas.Warning, a.Component+" mixes routes that keep and strip their path prefix",
				"The platform strips prefixes per application, not per route.", "Check the routes after the move.", a.Component)
		}
	}
}

// jobs maps jobs onto applications built from the same code: scheduled ones become the
// platform's scheduled tasks, pre/post-deploy ones become deploy hooks.
func (b *builder) jobs() {
	for _, c := range b.app.ComponentsOf(model.KindJob) {
		host := b.hostFor(c)
		if c.Command == "" {
			b.problem(gotchas.Blocker, "Job "+c.Name+" has no command",
				"The platform runs jobs as a command inside a running container, so the job needs an explicit command.",
				"Set run_command for the job in the app's spec.", c.Name)
			continue
		}
		if host == nil {
			b.problem(gotchas.Blocker, "Job "+c.Name+" has nothing to run in",
				fmt.Sprintf("%s runs jobs inside a running application's container, and no service or worker is built from the same code as %s.", b.opts.Title, c.Name),
				"Add a worker built from the job's code, or run the job elsewhere.", c.Name)
			continue
		}
		host.mount(b.spec.App, c.Volumes) // the job runs in host's container: its volumes go there
		if extra := b.ownEnvDiff(c, b.app.Component(host.Component)); len(extra) > 0 {
			b.problem(gotchas.Warning, "Job "+c.Name+" runs with "+host.Component+"'s variables",
				fmt.Sprintf("It runs inside %s's container, so its own values for %s aren't used.", host.Component, strings.Join(extra, ", ")),
				"Prefix the job's command with the variables it needs, or make the values the same.", c.Name)
		}
		switch c.Trigger {
		case model.TriggerSchedule:
			if c.Schedule == "" {
				b.problem(gotchas.Blocker, "Job "+c.Name+" has no schedule", "A scheduled job needs a cron expression.", "Set it in the app's spec.", c.Name)
				continue
			}
			b.spec.Tasks = append(b.spec.Tasks, Task{Name: b.spec.App + "-" + Slug(c.Name), Component: c.Name, Schedule: c.Schedule,
				TimeZone: c.TimeZone, Command: c.Command, RunsIn: host.Name})
		case model.TriggerPreDeploy, model.TriggerPostDeploy:
			b.spec.Hooks = append(b.spec.Hooks, Hook{Name: c.Name, Component: c.Name, Trigger: c.Trigger, Command: c.Command, RunsIn: host.Name})
		case model.TriggerFailedDeploy:
			b.problem(gotchas.Warning, "Job "+c.Name+" (on failed deploys) isn't set up",
				b.opts.Title+" has no hook for failed deploys.", "Use the platform's deploy notifications instead.", c.Name)
		default:
			b.problem(gotchas.Info, "Job "+c.Name+" runs by hand",
				fmt.Sprintf("Run it inside %s's container when needed (the platform's terminal, or docker exec on the server).", host.Component), "", c.Name)
		}
	}
}

// hostFor finds the long-running application built from the same code as a job: the same
// build first, else the same repo, branch and directory (or the same image).
func (b *builder) hostFor(job *model.Component) *Application {
	var near *Application
	for _, kind := range []model.Kind{model.KindService, model.KindWorker} {
		for _, a := range b.spec.Applications {
			c := b.app.Component(a.Component)
			if a.Kind != kind {
				continue
			}
			if c.Build.Key() == job.Build.Key() {
				return a
			}
			jg, cg := job.Build.Git, c.Build.Git
			if near == nil && jg != nil && cg != nil && jg.URL == cg.URL && jg.Branch == cg.Branch &&
				strings.Trim(job.Build.SourceDir, "/") == strings.Trim(c.Build.SourceDir, "/") {
				near = a
			}
		}
	}
	return near
}

func (b *builder) ownEnvDiff(job, host *model.Component) []string {
	hostEnv := map[string]model.EnvVar{}
	for _, e := range b.app.EffectiveEnv(host) {
		hostEnv[e.Key] = e
	}
	var out []string
	for _, e := range job.Env {
		h, ok := hostEnv[e.Key]
		if !ok || h.Value != e.Value || h.Secret != e.Secret {
			out = append(out, e.Key)
		}
	}
	sort.Strings(out)
	return out
}

// SecretKeys are the env keys whose values the deploy needs (secrets and unresolvable bindings).
func (s *Spec) SecretKeys() []string {
	keys := map[string]bool{}
	for _, a := range s.Applications {
		for _, e := range a.Env {
			if e.Secret {
				keys[e.Key] = true
			}
		}
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Application returns the named application.
func (s *Spec) Application(name string) *Application {
	for _, a := range s.Applications {
		if a.Name == name {
			return a
		}
	}
	return nil
}

// Findings turns the Spec's problems into plan findings.
func (s *Spec) Findings() []gotchas.Finding {
	var out []gotchas.Finding
	for _, p := range s.Problems {
		out = append(out, gotchas.Finding{Rule: s.Platform + "-mapping", Severity: p.Severity, Title: p.Title, Detail: p.Detail, Fix: p.Fix,
			Handled: p.Severity == gotchas.Info, Components: p.Components})
	}
	return out
}

// Manifest is the app's paasout.json.
func Manifest(app *model.App, s *Spec, runtime string) runtimes.Manifest {
	m := runtimes.Manifest{App: s.App, Runtime: runtime, MemoryMB: app.TotalMemoryMB(), Source: app.Source.Kind, Version: version.Version}
	seen := map[string]bool{}
	for _, d := range app.Domains {
		if !seen[d.Name] {
			seen[d.Name] = true
			m.Domains = append(m.Domains, d.Name)
		}
	}
	for _, c := range app.Components {
		for _, r := range c.Routes {
			if r.Domain != "" && !seen[r.Domain] {
				seen[r.Domain] = true
				m.Domains = append(m.Domains, r.Domain)
			}
		}
	}
	for _, c := range app.Components {
		m.Components = append(m.Components, c.Name)
		if c.Kind == model.KindService && c.HealthCheck != nil && c.HealthCheck.Path != "" && m.Health == "" {
			m.Health = c.HealthCheck.Path
		}
	}
	return m
}

// Record is the readable description of a deploy kept in the bundle (and on the server): the
// Spec, and the API calls Deploy makes with it.
type Record struct {
	Note  string `json:"note"`
	Spec  *Spec  `json:"spec"`
	Calls []Call `json:"api_calls"`
}

// Call is one planned API call. Bodies hold placeholders, never secret values.
type Call struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Purpose string `json:"purpose"`
	Body    any    `json:"body,omitempty"`
}

// JSON renders v indented, with a trailing newline.
func JSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return b.Bytes()
}

// ReadRecord finds and parses the record file in a bundle.
func ReadRecord(b *runtimes.Bundle, file string) *Record {
	for _, f := range b.Files {
		if f.Path == file {
			var r Record
			if json.Unmarshal(f.Content, &r) == nil && r.Spec != nil {
				return &r
			}
		}
	}
	return nil
}

// Summary says in one line what deploying does.
func (s *Spec) Summary(title string) string {
	var names []string
	for _, a := range s.Applications {
		names = append(names, a.Component)
	}
	out := fmt.Sprintf("Creates or updates project %s in %s with %s", s.Project, title, strings.Join(names, ", "))
	if len(s.Databases) > 0 {
		var dbs []string
		for _, d := range s.Databases {
			dbs = append(dbs, d.Binding+" ("+string(d.Engine)+")")
		}
		out += ", databases " + strings.Join(dbs, ", ")
	}
	if len(s.Tasks) > 0 {
		out += fmt.Sprintf(", %d scheduled task(s)", len(s.Tasks))
	}
	return out + "; " + title + " builds and starts them; the old platform keeps running untouched."
}

// Readme explains the bundle.
func Readme(s *Spec, title, recordFile, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s on %s (generated by PaaSOut)\n\n", s.App, title)
	fmt.Fprintf(&b, "PaaSOut hands this app to %s through its API. Nothing here is run by hand: the files\n", title)
	b.WriteString("are a record of what was asked of the platform, kept on the server in " + runtimes.AppDir(s.App) + ".\n\n")
	b.WriteString("| File | What it is |\n|---|---|\n")
	fmt.Fprintf(&b, "| `%s` | The applications, databases, tasks and hooks, and every API call PaaSOut makes (no secret values) |\n", recordFile)
	b.WriteString("| `paasout.json` | What this app is, so later migrations to the same server can plan around it |\n\n")
	fmt.Fprintf(&b, "In %s: project **%s**, environment **%s**. Applications:\n\n", title, s.Project, s.Environment)
	for _, a := range s.Applications {
		src := a.Image
		if a.Git != nil {
			src = a.Git.Repo + "@" + a.Git.Branch
			if a.SourceDir != "" {
				src += " (" + a.SourceDir + ")"
			}
		}
		fmt.Fprintf(&b, "- `%s`: %s from %s\n", a.Name, a.Kind, src)
	}
	b.WriteString("\nRedeploy: run `paasout apply` with a fresh plan (it updates, never duplicates), or use the\nplatform's own Redeploy button.\n")
	if extra != "" {
		b.WriteString("\n" + extra + "\n")
	}
	return b.String()
}

// ShellCommand wraps a command for sh -c.
func ShellCommand(cmd string) []string { return []string{"sh", "-c", cmd} }

// Join is path.Join for repo paths, "" for the root.
func Join(elem ...string) string {
	p := strings.Trim(path.Join(elem...), "/")
	if p == "." {
		return ""
	}
	return p
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// RegistryHost returns the private registry host of an image reference ("ghcr.io" for
// ghcr.io/acme/app:1), or "" for Docker Hub images ("nginx:1.25", "library/redis").
func RegistryHost(image string) string {
	host, _, ok := strings.Cut(image, "/")
	if !ok || !strings.ContainsAny(host, ".:") || host == "docker.io" || host == "index.docker.io" {
		return ""
	}
	return host
}
