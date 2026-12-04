// Package dokku deploys apps to Dokku (https://dokku.com), the single-server Heroku-style PaaS.
// The server keeps Dokku as its tool afterwards: `dokku ps:report`, `dokku logs`, `git push`.
//
// What PaaSOut generates, all in /opt/paasout/apps/<app>:
//
//	deploy.sh      installs Dokku if missing (pinned bootstrap), creates and configures the app
//	               (builder, domains, ports, env, process scale, databases via the official
//	               plugins), fetches the repo and runs `dokku git:sync --build`
//	app.json       predeploy/postdeploy jobs, cron, health checks (copied into the build as
//	               .paasout/app.json; `app-json:set appjson-path` points Dokku at it)
//	Procfile       one process type per component (web = the main service), the documented way
//	               to run workers next to a Dockerfile or buildpack app (`ps:set procfile-path`)
//	paasout.json   the manifest later plans read
//
// Docs followed (Dokku v0.38.x):
//
//	https://dokku.com/docs/getting-started/installation/          bootstrap, DOKKU_TAG
//	https://dokku.com/docs/deployment/methods/git/                git:sync, git:auth
//	https://dokku.com/docs/configuration/environment-variables/   config:set, config:import
//	https://dokku.com/docs/advanced-usage/docker-options/         --env-file fallback
//	https://dokku.com/docs/deployment/builders/builder-management/ builder:set selected/build-dir
//	https://dokku.com/docs/deployment/builders/dockerfiles/       dockerfile-path, build args
//	https://dokku.com/docs/processes/process-management/          Procfile, procfile-path, ps:scale
//	https://dokku.com/docs/appendices/file-formats/app-json/      scripts, cron, healthchecks
//	https://dokku.com/docs/advanced-usage/deployment-tasks/       predeploy / postdeploy
//	https://dokku.com/docs/processes/scheduled-cron-tasks/        app.json cron
//	https://dokku.com/docs/networking/port-management/            ports:set
//	https://dokku.com/docs/configuration/domains/                 domains:set
//	https://dokku.com/docs/advanced-usage/persistent-storage/     storage:ensure-directory, :mount, :list
//	https://github.com/dokku/dokku-postgres (and -mysql, -redis)  create, link --env-var, info --dsn
//	https://github.com/dokku/dokku-letsencrypt                    letsencrypt:set email, :enable
package dokku

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/paasout/paasout/internal/bindings"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/compose"
	"github.com/paasout/paasout/internal/version"
)

const (
	// Version is the Dokku release installed on servers that don't have Dokku yet.
	Version = "v0.38.34"
	// PluginVersion pins the official datastore plugins (postgres, mysql, redis).
	PluginVersion = "2.7.0"
	// DeployBranch is the local branch PaaSOut syncs to Dokku: the app's commit plus the
	// generated .paasout/app.json and .paasout/Procfile.
	DeployBranch = "paasout-deploy"
	// NotesFile lists what the dokku runtime doesn't carry over; PlanServer turns it into a warning.
	NotesFile = "NOT-MIGRATED.md"
)

func init() { runtimes.Register(Runtime{}) }

// Runtime is the dokku runtime.
type Runtime struct{}

func (Runtime) Info() runtimes.Info {
	return runtimes.Info{
		Name: "dokku", Title: "Dokku", DataMove: true,
		Notes: "Hands the app to Dokku (installed if missing, " + Version + "): one Dokku app with a process type per component, " +
			"dev databases through the official plugins, Let's Encrypt with DOKKU_LETSENCRYPT_EMAIL. Redeploy with deploy.sh or `dokku ps:rebuild`.",
		Needs: []string{"PAASOUT_GIT_TOKEN (private repos: a GitHub token with Contents: Read)", "DOKKU_LETSENCRYPT_EMAIL (HTTPS certificates)",
			"PAASOUT_REGISTRY_USER / PAASOUT_REGISTRY_PASSWORD (private images)"},
	}
}

// Placeholders that bindings resolve to; deploy.sh fills them as shell variables.
const (
	previewURL    = "${PAASOUT_PREVIEW_URL}"
	previewDomain = "${PAASOUT_PREVIEW_DOMAIN}"
)

type gen struct {
	app     *model.App
	name    string
	opts    runtimes.Options
	main    *model.Component
	build   model.Build
	procs   []proc
	pre     []*model.Component
	post    []*model.Component
	crons   []*model.Component
	dbs     []*dbService
	env     []envEntry
	notes   []string
	secrets map[string]bool // keys whose values come from secrets.env
	appURL  string
}

// proc is one Dokku process type.
type proc struct {
	Type  string
	Comp  *model.Component
	Count int
}

// dbService is a dev database run by an official Dokku plugin.
type dbService struct {
	DB      model.Database
	Plugin  string // postgres, mysql, redis
	Service string // the plugin's service name: <app>-<db>
	Image   string // --image, when not the plugin's default
	Version string // --image-version
	LinkVar string // the app variable `link --env-var` sets to the URL ("" = an alias)
	Var     string // shell variable prefix in deploy.sh (DB_<NAME>)
}

// envEntry is one non-secret variable Dokku sets on the app.
type envEntry struct {
	Key string
	// Segs is the value: literal text and shell variables deploy.sh fills.
	Segs []seg
	// Sensitive values embed database credentials: they take the same path as secrets.
	Sensitive bool
	Build     bool
}

type seg struct {
	Lit string
	Var string // a shell variable name, when set
}

// Generate builds the files for one app.
func (Runtime) Generate(app *model.App, opts runtimes.Options) (*runtimes.Bundle, error) {
	name := compose.Slug(opts.AppName)
	if name == "" {
		name = compose.Slug(app.Name)
	}
	if name == "" {
		return nil, fmt.Errorf("the app has no name; pass --name")
	}
	if name[0] < 'a' || name[0] > 'z' {
		name = "app-" + name // Dokku app names start with a letter
	}
	g := &gen{app: app, name: name, opts: opts, secrets: map[string]bool{}}
	for _, k := range app.SecretNames() {
		g.secrets[k] = true
	}
	g.appURL = previewURL
	for _, d := range app.Domains {
		if (d.Primary || g.appURL == previewURL) && !d.Wildcard && !strings.HasPrefix(d.Name, "*.") {
			g.appURL = "https://" + d.Name
		}
	}
	if err := g.plan(); err != nil {
		return nil, err
	}

	b := &runtimes.Bundle{Runtime: "dokku", App: name, Dir: runtimes.AppDir(name)}
	add := func(p string, content []byte, mode uint32) {
		b.Files = append(b.Files, runtimes.File{Path: p, Content: content, Mode: mode})
	}
	appJSON, err := g.appJSON()
	if err != nil {
		return nil, err
	}
	add("deploy.sh", []byte(g.deployScript()), 0o755)
	add("app.json", appJSON, 0o644)
	add("Procfile", []byte(g.procfile()), 0o644)
	b.SecretKeys = g.secretKeys()
	add("secrets.env.example", []byte(secretsExample(b.SecretKeys)), 0o644)
	if wf := g.githubAction(); wf != "" {
		add("extras/github-actions-deploy.yml", []byte(wf), 0o644)
	}
	if len(g.notes) > 0 {
		add(NotesFile, []byte(g.notesFile()), 0o644)
	}
	b.Manifest = runtimes.Manifest{App: name, Runtime: "dokku", Source: app.Source.Kind, Version: version.Version}
	for _, d := range app.Domains {
		b.Manifest.Domains = append(b.Manifest.Domains, d.Name)
	}
	for _, p := range g.procs {
		n := p.Count
		if n < 1 {
			n = 1
		}
		b.Manifest.MemoryMB += p.Comp.MemoryMB * n
		b.Manifest.Components = append(b.Manifest.Components, p.Comp.Name)
	}
	for _, c := range append(append(append([]*model.Component{}, g.pre...), g.post...), g.crons...) {
		b.Manifest.Components = append(b.Manifest.Components, c.Name)
	}
	if hc := g.main.HealthCheck; hc != nil && g.main.Kind == model.KindService {
		b.Manifest.Health = hc.Path
	}
	manifest, _ := json.MarshalIndent(b.Manifest, "", "  ")
	add("paasout.json", append(manifest, '\n'), 0o644)
	add("README.md", []byte(g.readme(b)), 0o644)
	b.Summary = g.summary()
	for _, s := range g.dbs {
		if s.Plugin == "postgres" || s.Plugin == "mysql" {
			if b.DBEndpoints == nil {
				b.DBEndpoints = map[string]runtimes.DBEndpoint{}
			}
			// Only the engine and the plugin's service name are known here: FindDatabases asks
			// the plugin for the container, credentials and version on the server.
			b.DBEndpoints[s.DB.Name] = runtimes.DBEndpoint{Engine: s.DB.Engine, Host: s.Service}
		}
	}
	return b, nil
}

// plan picks the main component and decides what becomes a process type, a job, a database.
func (g *gen) plan() error {
	for _, kinds := range [][]model.Kind{{model.KindService}, {model.KindWorker}, {model.KindJob}} {
		if cs := g.app.ComponentsOf(kinds...); len(cs) > 0 {
			g.main = cs[0]
			break
		}
	}
	if g.main == nil {
		return fmt.Errorf("the dokku runtime needs a service, worker or job to deploy; this app has only static sites (use --runtime compose)")
	}
	g.build = g.main.Build
	if g.build.Git == nil && g.build.Image == nil {
		return fmt.Errorf("component %s has no repository or image to build from", g.main.Name)
	}
	seenType := map[string]bool{}
	for i := range g.app.Components {
		c := &g.app.Components[i]
		if c.Kind == model.KindStaticSite {
			g.note("Static site %s isn't deployed: a Dokku app serves one image. Deploy it separately (e.g. its own Dokku app with the static buildpack) or use the compose runtime.", c.Name)
			continue
		}
		if !sameSource(c.Build, g.build) {
			g.note("Component %s builds from a different source (%s) than %s; Dokku runs one image per app, so it isn't deployed. Create a second Dokku app for it.", c.Name, describe(c.Build), g.main.Name)
			continue
		}
		if c.Build.Command != "" && c.Build.Command != g.build.Command {
			g.note("Component %s has its own build command (%s); Dokku builds the app once, with %s's settings.", c.Name, c.Build.Command, g.main.Name)
		}
		switch c.Kind {
		case model.KindService, model.KindWorker:
			if c != g.main && c.Command == "" {
				g.note("%s has no run command (it ran the image's default command, which on Dokku is web's), so it isn't started. Add a line for it to .paasout/Procfile.", c.Name)
				continue
			}
			t := compose.Slug(c.Name)
			if c == g.main && c.Kind == model.KindService {
				t = "web" // the only process type Dokku's proxy routes to
			} else if t == "web" || t == "release" {
				t += "-" + string(c.Kind)
			}
			if c.Kind == model.KindService && c != g.main {
				g.note("Service %s runs as process type %s without its own route: Dokku proxies only the web process.", c.Name, t)
			}
			if seenType[t] {
				t += "-" + strconv.Itoa(i)
			}
			seenType[t] = true
			n := c.Instances
			if n < 1 {
				n = 1
			}
			if c.Autoscale != nil {
				g.note("%s autoscaled between %d and %d instances; it runs %d here (`dokku ps:scale %s %s=N` to change).", c.Name, c.Autoscale.Min, c.Autoscale.Max, n, g.name, t)
			}
			g.procs = append(g.procs, proc{Type: t, Comp: c, Count: n})
		case model.KindJob:
			switch c.Trigger {
			case model.TriggerPreDeploy:
				g.pre = append(g.pre, c)
			case model.TriggerPostDeploy:
				g.post = append(g.post, c)
			case model.TriggerSchedule:
				if c.Schedule == "" {
					g.note("Scheduled job %s has no schedule; run it with `dokku run %s <command>`.", c.Name, g.name)
					continue
				}
				if c.TimeZone != "" && c.TimeZone != "UTC" {
					g.note("Scheduled job %s ran in time zone %s; Dokku cron uses the server's time zone (usually UTC).", c.Name, c.TimeZone)
				}
				g.crons = append(g.crons, c)
			default:
				g.note("Job %s (%s) has no Dokku equivalent; run it by hand with `dokku run %s %s`.", c.Name, c.Trigger, g.name, orDefault(c.Command, "<command>"))
			}
			if c.Command == "" && c.Trigger != model.TriggerManual {
				g.note("Job %s has no run command; Dokku needs one, so it's skipped.", c.Name)
			}
		}
	}
	if g.main.Kind == model.KindService && len(g.procs) > 0 && g.procs[0].Type == "web" {
		for _, r := range g.main.Routes {
			if p := strings.TrimSuffix(r.Path, "/"); p != "" {
				g.note("%s was mounted at %s; on Dokku the app answers at the root of its domains (requests keep their full path).", g.main.Name, r.Path)
				break
			}
		}
	}
	for _, d := range g.app.Domains {
		if d.Wildcard || strings.HasPrefix(d.Name, "*.") {
			g.note("Wildcard domain %s isn't set up: Dokku needs a wildcard certificate for it (`dokku certs:add`).", d.Name)
		}
	}
	g.planDatabases()
	g.planEnv()
	return nil
}

// StorageDir is Dokku's directory for persistent storage (storage:ensure-directory).
const StorageDir = "/var/lib/dokku/data/storage"

// mounts are the app's persistent volumes as host:container bind mounts, once per path: those
// of every process and job Dokku runs (a Dokku app's mounts reach all of them). Each volume
// is a directory StorageDir/<app>-<volume>.
func (g *gen) mounts() []string {
	var comps []*model.Component
	for _, p := range g.procs {
		comps = append(comps, p.Comp)
	}
	comps = append(append(append(comps, g.pre...), g.post...), g.crons...)
	var out []string
	seen := map[string]bool{}
	for _, c := range comps {
		for _, v := range c.Volumes {
			if !seen[v.Path] {
				seen[v.Path] = true
				out = append(out, StorageDir+"/"+model.VolumeName(g.name, v.Name)+":"+v.Path)
			}
		}
	}
	return out
}

// note records something that isn't carried over (once, however often it's found).
func (g *gen) note(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	for _, n := range g.notes {
		if n == msg {
			return
		}
	}
	g.notes = append(g.notes, msg)
}

func sameSource(a, b model.Build) bool {
	if a.Image != nil || b.Image != nil {
		return a.Image != nil && b.Image != nil && a.Image.String() == b.Image.String()
	}
	if a.Git == nil || b.Git == nil {
		return false
	}
	return a.Git.URL == b.Git.URL && a.Git.Branch == b.Git.Branch && cleanDir(a.SourceDir) == cleanDir(b.SourceDir) && a.Dockerfile == b.Dockerfile
}

func describe(b model.Build) string {
	switch {
	case b.Image != nil:
		return "image " + b.Image.String()
	case b.Git != nil:
		s := b.Git.Repo + "@" + b.Git.Branch
		if d := cleanDir(b.SourceDir); d != "" {
			s += " in " + d
		}
		return s
	}
	return "nothing"
}

// cleanDir normalises a source dir: "" for the repo root.
func cleanDir(d string) string {
	d = strings.Trim(path.Clean("/"+d), "/")
	return d
}

func (g *gen) planDatabases() {
	for _, d := range g.app.Databases {
		if d.Managed {
			continue
		}
		s := &dbService{DB: d, Service: g.name + "-" + compose.Slug(d.Name), Var: "DB_" + envName(d.Name)}
		switch d.Engine {
		case model.EnginePostgres:
			s.Plugin, s.Version = "postgres", majorVersion(d.Version)
		case model.EngineMySQL:
			s.Plugin, s.Version = "mysql", d.Version
		case model.EngineRedis:
			s.Plugin, s.Version = "redis", majorVersion(d.Version)
		case model.EngineValkey:
			s.Plugin, s.Image, s.Version = "redis", "valkey/valkey", orDefault(majorVersion(d.Version), "8")
		default:
			g.note("Database %s (%s) has no official Dokku plugin; set its connection variables in your env file.", d.Name, d.Engine)
			continue
		}
		g.dbs = append(g.dbs, s)
	}
	// The first variable that is exactly ${db.DATABASE_URL} (or REDIS_URL) is the one `link`
	// sets, so the URL never passes through PaaSOut at all.
	for _, s := range g.dbs {
		for _, e := range g.envSources() {
			if e.Secret {
				continue
			}
			v := strings.TrimSpace(e.Value)
			if v == "${"+s.DB.Name+".DATABASE_URL}" || v == "${"+s.DB.Name+".REDIS_URL}" {
				s.LinkVar = e.Key
				break
			}
		}
	}
}

func (g *gen) db(name string) *dbService {
	for _, s := range g.dbs {
		if s.DB.Name == name {
			return s
		}
	}
	return nil
}

// envSources is every variable Dokku sets: the app's, then each deployed component's (a Dokku
// app has one environment shared by its process types).
func (g *gen) envSources() []model.EnvVar {
	out := append([]model.EnvVar{}, g.app.Env...)
	idx := map[string]int{}
	for i, e := range out {
		idx[e.Key] = i
	}
	seen := map[string]string{}
	for _, c := range g.deployed() {
		for _, e := range c.Env {
			if prev, ok := seen[e.Key]; ok {
				if g.app.Component(prev) != nil && !sameEnv(g.app.Component(prev).Env, e) {
					g.note("%s is set differently on %s and %s; a Dokku app has one environment, so %s's value is used.", e.Key, prev, c.Name, prev)
				}
				continue
			}
			seen[e.Key] = c.Name
			if i, ok := idx[e.Key]; ok {
				out[i] = e
				continue
			}
			idx[e.Key] = len(out)
			out = append(out, e)
		}
	}
	return out
}

func sameEnv(list []model.EnvVar, e model.EnvVar) bool {
	for _, x := range list {
		if x.Key == e.Key {
			return x.Value == e.Value && x.Secret == e.Secret
		}
	}
	return false
}

// deployed is the main component first, then the other components in the app.
func (g *gen) deployed() []*model.Component {
	out := []*model.Component{g.main}
	add := func(c *model.Component) {
		for _, o := range out {
			if o == c {
				return
			}
		}
		out = append(out, c)
	}
	for _, p := range g.procs {
		add(p.Comp)
	}
	for _, c := range g.pre {
		add(c)
	}
	for _, c := range g.post {
		add(c)
	}
	for _, c := range g.crons {
		add(c)
	}
	return out
}

func (g *gen) bindCtx() bindings.Context {
	return bindings.Context{
		App: g.app, AppURL: g.appURL, AppDomain: g.appDomain(),
		// Process types of one Dokku app have no private hostnames of their own, so
		// ${component.PRIVATE_URL} must come from the env file.
		Database: func(name string) (bindings.DB, bool) {
			s := g.db(name)
			if s == nil {
				return bindings.DB{}, false
			}
			v := func(f string) string { return "${PAASOUT_" + s.Var + "_" + f + "}" }
			return bindings.DB{URL: v("URL"), Host: v("HOST"), Port: v("PORT"), User: v("USER"), Password: v("PASSWORD"), Database: v("NAME")}, true
		},
	}
}

func (g *gen) appDomain() string {
	if g.appURL == previewURL {
		return previewDomain
	}
	return strings.TrimPrefix(g.appURL, "https://")
}

var (
	bindingRe     = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)
	placeholderRe = regexp.MustCompile(`\$\{(PAASOUT_[A-Z0-9_]+)\}`)
)

// expand resolves a value's bindings into segments; ok=false when one can't be resolved.
func (g *gen) expand(v string) (segs []seg, ok bool) {
	ctx := g.bindCtx()
	ok = true
	last := 0
	addLit := func(s string) {
		if s != "" {
			segs = append(segs, seg{Lit: s})
		}
	}
	for _, m := range bindingRe.FindAllStringSubmatchIndex(v, -1) {
		addLit(v[last:m[0]])
		val, resolved := bindings.Resolve(ctx, v[m[2]:m[3]])
		if !resolved {
			ok = false
		}
		// A resolved value may hold placeholders deploy.sh fills (commit, preview URL, database).
		l := 0
		for _, p := range placeholderRe.FindAllStringSubmatchIndex(val, -1) {
			addLit(val[l:p[0]])
			segs = append(segs, seg{Var: val[p[2]:p[3]]})
			l = p[1]
		}
		addLit(val[l:])
		last = m[1]
	}
	addLit(v[last:])
	return segs, ok
}

func (g *gen) planEnv() {
	for _, e := range g.envSources() {
		if e.Secret {
			continue
		}
		linked := false
		for _, s := range g.dbs {
			linked = linked || s.LinkVar == e.Key
		}
		if linked {
			continue // `dokku <plugin>:link --env-var KEY` sets it
		}
		segs, ok := g.expand(e.Value)
		if !ok {
			g.secrets[e.Key] = true // an unresolvable binding: the value comes from the env file
			continue
		}
		ent := envEntry{Key: e.Key, Segs: segs, Build: e.InBuild()}
		if !e.InRuntime() && !e.InBuild() {
			continue
		}
		for _, s := range segs {
			if strings.HasPrefix(s.Var, "PAASOUT_DB_") {
				ent.Sensitive = true
			}
		}
		g.env = append(g.env, ent)
	}
	if g.web() != nil && !g.hasEnv("PORT") {
		g.env = append(g.env, envEntry{Key: "PORT", Segs: []seg{{Lit: strconv.Itoa(g.main.HTTPPort)}}})
	}
}

func (g *gen) hasEnv(key string) bool {
	for _, e := range g.env {
		if e.Key == key {
			return true
		}
	}
	return g.secrets[key]
}

// web is the main service when it's proxied (process type "web"), else nil.
func (g *gen) web() *model.Component {
	if len(g.procs) > 0 && g.procs[0].Type == "web" {
		return g.procs[0].Comp
	}
	return nil
}

func (g *gen) secretKeys() []string {
	out := make([]string, 0, len(g.secrets))
	for k := range g.secrets {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- app.json and Procfile ----

type appJSON struct {
	Scripts      *scripts                 `json:"scripts,omitempty"`
	Cron         []cronTask               `json:"cron,omitempty"`
	Healthchecks map[string][]healthcheck `json:"healthchecks,omitempty"`
}

type scripts struct {
	Dokku map[string]string `json:"dokku"`
}

type cronTask struct {
	Command  string `json:"command"`
	Schedule string `json:"schedule"`
}

type healthcheck struct {
	Type         string `json:"type"`
	Name         string `json:"name"`
	Path         string `json:"path,omitempty"`
	Port         int    `json:"port,omitempty"`
	Attempts     int    `json:"attempts,omitempty"`
	InitialDelay int    `json:"initialDelay,omitempty"`
	Timeout      int    `json:"timeout,omitempty"`
	Wait         int    `json:"wait,omitempty"`
	Listening    bool   `json:"listening,omitempty"`
}

func joinCommands(cs []*model.Component) string {
	var parts []string
	for _, c := range cs {
		if c.Command != "" {
			parts = append(parts, c.Command)
		}
	}
	return strings.Join(parts, " && ")
}

func (g *gen) appJSON() ([]byte, error) {
	var a appJSON
	dk := map[string]string{}
	if s := joinCommands(g.pre); s != "" {
		dk["predeploy"] = s
	}
	if s := joinCommands(g.post); s != "" {
		dk["postdeploy"] = s
	}
	if len(dk) > 0 {
		a.Scripts = &scripts{Dokku: dk}
	}
	for _, c := range g.crons {
		if c.Command != "" {
			a.Cron = append(a.Cron, cronTask{Command: c.Command, Schedule: c.Schedule})
		}
	}
	if hc := g.main.HealthCheck; hc != nil && g.main.Kind == model.KindService {
		h := healthcheck{Type: "startup", Name: "web check", Attempts: hc.FailureThreshold, InitialDelay: hc.InitialDelaySeconds, Timeout: hc.TimeoutSeconds, Wait: hc.PeriodSeconds}
		if hc.Port != 0 && hc.Port != g.main.HTTPPort {
			h.Port = hc.Port
		}
		if hc.Path != "" {
			h.Path = hc.Path
		} else {
			h.Listening = true
		}
		if h.Attempts == 0 {
			h.Attempts = 5
		}
		a.Healthchecks = map[string][]healthcheck{"web": {h}}
	}
	out, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// procfile has one line per process type. The web line is left out when the main service has
// no command: Dokku then runs the image's own CMD (or the buildpack's web process) for web.
func (g *gen) procfile() string {
	var b strings.Builder
	b.WriteString("# Generated by PaaSOut: one process type per component. Dokku reads it from\n")
	b.WriteString("# .paasout/Procfile in the build (ps:set " + g.name + " procfile-path .paasout/Procfile).\n")
	for _, p := range g.procs {
		cmd := strings.ReplaceAll(p.Comp.Command, "\n", " ")
		if cmd == "" {
			fmt.Fprintf(&b, "# %s: the image's default command\n", p.Type)
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", p.Type, cmd)
	}
	return b.String()
}

// ---- helpers ----

func envName(s string) string {
	return strings.ToUpper(strings.ReplaceAll(compose.Slug(s), "-", "_"))
}

func majorVersion(v string) string {
	v, _, _ = strings.Cut(v, ".")
	return v
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func secretsExample(keys []string) string {
	var b strings.Builder
	b.WriteString("# Values for these variables go in your --env-file. PaaSOut copies them to secrets.env\n")
	b.WriteString("# (0600) on the server; deploy.sh hands them to Dokku on stdin, never on a command line.\n")
	for _, k := range keys {
		b.WriteString(k + "=\n")
	}
	b.WriteString("# Optional:\n# PAASOUT_GIT_TOKEN=          (read access to a private repo)\n# DOKKU_LETSENCRYPT_EMAIL=    (HTTPS certificates from Let's Encrypt)\n")
	return b.String()
}

func (g *gen) notesFile() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# What the Dokku runtime doesn't carry over for %s\n\n", g.name)
	for _, n := range g.notes {
		b.WriteString("- " + n + "\n")
	}
	return b.String()
}

func (g *gen) summary() string {
	var types []string
	for _, p := range g.procs {
		types = append(types, p.Type)
	}
	s := "Creates the Dokku app " + g.name + ", builds it on the server with "
	if g.build.Image != nil {
		s += "the image " + g.build.Image.String()
	} else if g.build.Dockerfile != "" {
		s += "its Dockerfile"
	} else {
		s += "buildpacks (herokuish)"
	}
	if len(g.pre) > 0 {
		s += ", runs " + componentNames(g.pre) + " as the predeploy task"
	}
	if len(types) > 0 {
		s += ", then starts " + strings.Join(types, ", ")
	}
	if len(g.notes) > 0 {
		s += fmt.Sprintf(" (%d things not carried over: see %s)", len(g.notes), NotesFile)
	}
	return s + "; the old platform keeps running untouched."
}

func componentNames(cs []*model.Component) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return strings.Join(out, ", ")
}
