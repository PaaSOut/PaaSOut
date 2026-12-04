// Package compose is the plain Docker Compose + Caddy runtime: no control panel, nothing to
// depend on, every file readable. Many apps share one server:
//
//	/opt/paasout/edge/            one Caddy for the whole server (ports 80/443, automatic HTTPS),
//	                              importing every app's routes
//	/opt/paasout/apps/<app>/      one Compose project per app: compose.yml, Caddyfile.tmpl,
//	                              deploy.sh, secrets.env (0600), paasout.json, src/ (git checkouts)
//
// All app web containers join the external Docker network "paasout", which the edge is on.
package compose

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/paasout/paasout/internal/bindings"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/version"
	"gopkg.in/yaml.v3"
)

const (
	// Root is PaaSOut's directory on every server.
	Root = runtimes.Root
	// Network is the Docker network shared by the edge and every app's web containers.
	Network = "paasout"
	// IPPlaceholder is replaced with the server's public IP by deploy.sh.
	IPPlaceholder = "__PAASOUT_SERVER_IP__"
)

func init() { runtimes.Register(Runtime{}) }

// Runtime is the compose runtime.
type Runtime struct{}

func (Runtime) Info() runtimes.Info {
	return runtimes.Info{
		Name: "compose", Title: "Docker Compose + Caddy", DataMove: true,
		Notes: "Plain files on the server, one Compose project per app, one shared Caddy with automatic HTTPS. Redeploy with deploy.sh. Nothing to install or log in to.",
		Needs: []string{"PAASOUT_GIT_TOKEN (private repos: a GitHub token with Contents: Read)", "PAASOUT_REGISTRY_USER / PAASOUT_REGISTRY_PASSWORD (private images)"},
	}
}

// AppDir is an app's directory on the server.
func AppDir(app string) string { return runtimes.AppDir(app) }

var nameRe = regexp.MustCompile(`[^a-z0-9-]+`)

// Slug makes a safe app or component name for directories, images and hostnames.
func Slug(s string) string {
	s = nameRe.ReplaceAllString(strings.ToLower(s), "-")
	return strings.Trim(s, "-")
}

// group is a set of components built from the same source into one image.
type group struct {
	Name       string // image suffix: the first component's name
	Image      string // local image name, without tag
	Build      model.Build
	BuildArgs  []model.EnvVar
	Buildpack  bool
	Components []string
}

type gen struct {
	app     *model.App
	name    string
	opts    runtimes.Options
	groups  []*group
	byComp  map[string]*group
	dbSvc   map[string]string // binding name -> compose service
	secrets map[string]bool
	appURL  string
}

// Generate builds the files for one app.
func (Runtime) Generate(app *model.App, opts runtimes.Options) (*runtimes.Bundle, error) {
	name := Slug(opts.AppName)
	if name == "" {
		name = Slug(app.Name)
	}
	if name == "" {
		return nil, fmt.Errorf("the app has no name; pass --name")
	}
	g := &gen{app: app, name: name, opts: opts, byComp: map[string]*group{}, dbSvc: map[string]string{}, secrets: map[string]bool{}}
	for _, k := range app.SecretNames() {
		g.secrets[k] = true
	}
	g.appURL = "${PAASOUT_PREVIEW_URL}"
	for _, d := range app.Domains {
		if d.Primary || g.appURL == "${PAASOUT_PREVIEW_URL}" {
			if !strings.HasPrefix(d.Name, "*.") {
				g.appURL = "https://" + d.Name
			}
		}
	}
	g.planGroups()
	g.planDatabases()

	composeYML, err := g.composeFile()
	if err != nil {
		return nil, err
	}
	b := &runtimes.Bundle{Runtime: "compose", App: name, Dir: AppDir(name)}
	add := func(path string, content []byte, mode uint32) {
		b.Files = append(b.Files, runtimes.File{Path: path, Content: content, Mode: mode})
	}
	add("compose.yml", composeYML, 0o644)
	add("Caddyfile.tmpl", []byte(g.caddyfile()), 0o644)
	add("deploy.sh", []byte(g.deployScript()), 0o755)
	if cron := g.crontab(); cron != "" {
		add("crontab", []byte(cron), 0o644)
	}
	b.SecretKeys = g.secretKeys()
	add("secrets.env.example", []byte(secretsExample(b.SecretKeys)), 0o644)
	if srcs := g.pushSources(); len(srcs) > 0 {
		add("autodeploy.sh", []byte(g.autodeployScript(srcs)), 0o755)
		add("autodeploy.cron", []byte(g.autodeployCron()), 0o644)
		b.AutoDeploy = autoDeployTitle(srcs)
	}
	if wf := g.githubAction(); wf != "" {
		add("extras/github-actions-deploy.yml", []byte(wf), 0o644)
	}
	b.Manifest = runtimes.Manifest{
		App: name, Runtime: "compose", MemoryMB: app.TotalMemoryMB(), Source: app.Source.Kind,
		Version: version.Version,
	}
	seenDomain := map[string]bool{}
	for _, d := range app.Domains {
		seenDomain[d.Name] = true
		b.Manifest.Domains = append(b.Manifest.Domains, d.Name)
	}
	for _, c := range app.Components {
		for _, r := range c.Routes {
			if r.Domain != "" && !seenDomain[r.Domain] {
				seenDomain[r.Domain] = true
				b.Manifest.Domains = append(b.Manifest.Domains, r.Domain)
			}
		}
	}
	for _, c := range app.Components {
		b.Manifest.Components = append(b.Manifest.Components, c.Name)
		if c.Kind == model.KindService && c.HealthCheck != nil && c.HealthCheck.Path != "" && b.Manifest.Health == "" {
			b.Manifest.Health = c.HealthCheck.Path
		}
	}
	manifest, _ := json.MarshalIndent(b.Manifest, "", "  ")
	add("paasout.json", append(manifest, '\n'), 0o644)
	add("README.md", []byte(g.readme(b)), 0o644)
	b.Summary = g.summary()
	g.endpoints(b)
	for _, d := range app.Databases {
		if svc, ok := g.dbSvc[d.Name]; ok {
			b.DBServices = append(b.DBServices, svc)
		}
	}
	return b, nil
}

// EdgeFiles are the server-wide Caddy files (in Root/edge).
func EdgeFiles() []runtimes.File {
	composeYML := `# The server's edge: one Caddy for every app PaaSOut deployed here.
# Each app's routes live in ` + Root + `/apps/<app>/Caddyfile and are imported below.
name: paasout-edge
services:
  caddy:
    image: caddy:2
    restart: unless-stopped
    ports:
      - "80:80"
      - "443:443"
      - "443:443/udp"
    volumes:
      - ./Caddyfile:/etc/caddy/Caddyfile:ro
      - ` + Root + `/apps:` + Root + `/apps:ro
      - caddy_data:/data
      - caddy_config:/config
    networks: [` + Network + `]
    logging:
      driver: json-file
      options: { max-size: 10m, max-file: "3" }
networks:
  ` + Network + `:
    external: true
volumes:
  caddy_data: {}
  caddy_config: {}
`
	caddyfile := `# Managed by PaaSOut. Every app's site blocks are imported from its own directory.
import ` + Root + `/apps/*/Caddyfile
`
	return []runtimes.File{
		{Path: "compose.yml", Content: []byte(composeYML), Mode: 0o644},
		{Path: "Caddyfile", Content: []byte(caddyfile), Mode: 0o644},
	}
}

func (g *gen) planGroups() {
	byKey := map[string]*group{}
	for _, c := range g.app.Components {
		if c.Kind == model.KindStaticSite {
			continue
		}
		key := c.Build.Key()
		grp, ok := byKey[key]
		if !ok {
			grp = &group{Name: Slug(c.Name), Image: "paasout/" + scoped(g.name, c.Name), Build: c.Build,
				Buildpack: c.Build.Git != nil && c.Build.Dockerfile == ""}
			byKey[key] = grp
			g.groups = append(g.groups, grp)
		}
		grp.Components = append(grp.Components, c.Name)
		g.byComp[c.Name] = grp
		// Build-time variables of every component in the group (app-level ones included).
		for _, e := range g.app.EffectiveEnv(&g.app.Components[indexOf(g.app, c.Name)]) {
			if e.InBuild() && !hasKey(grp.BuildArgs, e.Key) {
				grp.BuildArgs = append(grp.BuildArgs, e)
			}
		}
	}
}

func (g *gen) planDatabases() {
	for _, d := range g.app.Databases {
		if d.Managed || !runsOnServer(d.Engine) {
			continue // stays where it is: its values come from the env file
		}
		svc := Slug(d.Name)
		if g.app.Component(d.Name) != nil {
			svc += "-db"
		}
		g.dbSvc[d.Name] = svc
	}
}

func (g *gen) appDomain() string {
	if g.appURL == "${PAASOUT_PREVIEW_URL}" {
		return "${PAASOUT_PREVIEW_DOMAIN}"
	}
	return strings.TrimPrefix(g.appURL, "https://")
}

// hostname is what the app's components call a component (${x.PRIVATE_URL}): <app>-<component>,
// on the app's own network only.
func (g *gen) hostname(component string) string { return g.name + "-" + Slug(component) }

// edgeName is a web service's name on the server-wide network, where the edge reaches it.
func (g *gen) edgeName(component string) string { return scoped(g.name, component) }

var hyphensRe = regexp.MustCompile(`-{2,}`)

// scoped names a component of an app uniquely on the server (network alias, image). With a
// single hyphen, apps "blog" (component "main-web") and "blog-main" (component "web") would
// share blog-main-web; the component part never contains "--", so the last "--" always
// separates the two.
func scoped(app, component string) string {
	return app + "--" + hyphensRe.ReplaceAllString(Slug(component), "-")
}

func (g *gen) bindCtx() bindings.Context {
	return bindings.Context{
		App: g.app, AppURL: g.appURL, AppDomain: g.appDomain(), Hostname: g.hostname,
		Database: func(name string) (bindings.DB, bool) {
			svc, ok := g.dbSvc[name]
			if !ok {
				return bindings.DB{}, false
			}
			d := dbByName(g.app, name)
			pw := "${" + dbPasswordVar(name) + "}"
			user, db := dbUser(d), dbName(d)
			switch d.Engine {
			case model.EnginePostgres:
				return bindings.DB{URL: fmt.Sprintf("postgresql://%s:%s@%s:5432/%s", user, pw, svc, db), Host: svc, Port: "5432", User: user, Password: pw, Database: db}, true
			case model.EngineMySQL:
				return bindings.DB{URL: fmt.Sprintf("mysql://%s:%s@%s:3306/%s", user, pw, svc, db), Host: svc, Port: "3306", User: user, Password: pw, Database: db}, true
			case model.EngineRedis, model.EngineValkey:
				return bindings.DB{URL: "redis://" + svc + ":6379", Host: svc, Port: "6379"}, true
			case model.EngineMongo:
				return bindings.DB{URL: fmt.Sprintf("mongodb://%s:%s@%s:27017/%s?authSource=admin", user, pw, svc, db), Host: svc, Port: "27017", User: user, Password: pw, Database: db}, true
			}
			return bindings.DB{}, false
		},
	}
}

var bindingRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)

// envValue escapes a literal value for compose and expands its bindings. ok=false when a
// binding can't be resolved (the variable must then come from secrets.env).
func (g *gen) envValue(v string) (string, bool) {
	ctx := g.bindCtx()
	var b strings.Builder
	last, ok := 0, true
	for _, m := range bindingRe.FindAllStringSubmatchIndex(v, -1) {
		b.WriteString(strings.ReplaceAll(v[last:m[0]], "$", "$$"))
		val, resolved := bindings.Resolve(ctx, v[m[2]:m[3]])
		if !resolved {
			ok = false
		}
		b.WriteString(val)
		last = m[1]
	}
	b.WriteString(strings.ReplaceAll(v[last:], "$", "$$"))
	return b.String(), ok
}

// secretKeys are the env keys that must be in secrets.env.
func (g *gen) secretKeys() []string {
	keys := map[string]bool{}
	for k := range g.secrets {
		keys[k] = true
	}
	for _, e := range g.app.AllEnv() {
		if e.Secret {
			continue
		}
		if _, ok := g.envValue(e.Value); !ok {
			keys[e.Key] = true
		}
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- compose.yml ----

type composeFile struct {
	Name     string                    `yaml:"name"`
	Services *yaml.Node                `yaml:"services"`
	Networks map[string]map[string]any `yaml:"networks"`
	Volumes  map[string]map[string]any `yaml:"volumes,omitempty"`
}

type service struct {
	Image       string         `yaml:"image"`
	PullPolicy  string         `yaml:"pull_policy,omitempty"`
	Profiles    []string       `yaml:"profiles,omitempty"`
	Entrypoint  []string       `yaml:"entrypoint,omitempty"`
	Command     []string       `yaml:"command,omitempty"`
	Restart     string         `yaml:"restart"`
	EnvFile     []string       `yaml:"env_file,omitempty"`
	Environment *yaml.Node     `yaml:"environment,omitempty"`
	DependsOn   []string       `yaml:"depends_on,omitempty"`
	Volumes     []string       `yaml:"volumes,omitempty"`
	MemLimit    string         `yaml:"mem_limit,omitempty"`
	Deploy      map[string]any `yaml:"deploy,omitempty"`
	Healthcheck map[string]any `yaml:"healthcheck,omitempty"`
	Networks    map[string]any `yaml:"networks,omitempty"`
	Logging     map[string]any `yaml:"logging"`
}

var logging = map[string]any{"driver": "json-file", "options": map[string]string{"max-size": "10m", "max-file": "3"}}

func (g *gen) composeFile() ([]byte, error) {
	services := &yaml.Node{Kind: yaml.MappingNode}
	addSvc := func(name string, s service) error {
		var n yaml.Node
		if err := n.Encode(s); err != nil {
			return err
		}
		services.Content = append(services.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name}, &n)
		return nil
	}
	volumes := map[string]map[string]any{}
	var dbServices []string
	for _, d := range g.app.Databases {
		svc, ok := g.dbSvc[d.Name]
		if !ok {
			continue
		}
		s, vol := g.dbService(d, svc)
		volumes[vol] = map[string]any{}
		dbServices = append(dbServices, svc)
		if err := addSvc(svc, s); err != nil {
			return nil, err
		}
	}
	for i := range g.app.Components {
		c := &g.app.Components[i]
		if c.Kind == model.KindStaticSite {
			continue
		}
		grp := g.byComp[c.Name]
		s := service{
			Image:      grp.Image + ":${PAASOUT_TAG:-current}",
			PullPolicy: "never",
			Restart:    "unless-stopped",
			EnvFile:    []string{"secrets.env"},
			DependsOn:  dbServices,
			Logging:    logging,
		}
		if c.Command != "" {
			cmd := strings.ReplaceAll(c.Command, "$", "$$") // Compose would interpolate $VAR and reject $(...)
			if grp.Buildpack {
				s.Entrypoint = []string{"launcher"}
				s.Command = []string{cmd}
			} else {
				s.Command = []string{"sh", "-c", cmd}
			}
		}
		if c.MemoryMB > 0 {
			s.MemLimit = strconv.Itoa(c.MemoryMB) + "m"
		}
		env := &yaml.Node{Kind: yaml.MappingNode}
		setEnv := func(k, v string) {
			env.Content = append(env.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: k},
				&yaml.Node{Kind: yaml.ScalarNode, Value: v, Style: yaml.DoubleQuotedStyle})
		}
		for _, e := range g.app.EffectiveEnv(c) {
			if e.Secret || !e.InRuntime() {
				continue
			}
			if v, ok := g.envValue(e.Value); ok {
				setEnv(e.Key, v)
			} // unresolved: comes from secrets.env (env_file)
		}
		// Every component answers to <app>-<component> on the app's own network, so
		// ${x.PRIVATE_URL} works from workers and jobs too; web services also join the edge's
		// network, as <app>--<component> (a name no other app's component can have there).
		alias := map[string]any{"aliases": []string{g.hostname(c.Name)}}
		s.Networks = map[string]any{"default": alias}
		switch c.Kind {
		case model.KindService:
			if !hasEnvKey(env, "PORT") {
				setEnv("PORT", strconv.Itoa(c.HTTPPort))
			}
			s.Networks[Network] = map[string]any{"aliases": []string{g.edgeName(c.Name)}}
			if c.Instances > 1 {
				s.Deploy = map[string]any{"replicas": c.Instances}
			}
		case model.KindWorker:
			if c.Instances > 1 {
				s.Deploy = map[string]any{"replicas": c.Instances}
			}
		case model.KindJob:
			s.Profiles = []string{"jobs"}
			s.Restart = "no"
		}
		if len(env.Content) > 0 {
			s.Environment = env
		}
		// Persistent volumes: named Docker volumes (<app>-<volume>), shared by the components
		// that name the same one, and kept by deploys and rollbacks (only `docker compose down
		// -v` removes them).
		for _, v := range c.Volumes {
			key := Slug(v.Name)
			volumes[key] = map[string]any{"name": model.VolumeName(g.name, v.Name)}
			s.Volumes = append(s.Volumes, key+":"+v.Path)
		}
		if err := addSvc(Slug(c.Name), s); err != nil {
			return nil, err
		}
	}
	f := composeFile{
		Name:     "paasout-" + g.name,
		Services: services,
		Networks: map[string]map[string]any{Network: {"external": true}},
		Volumes:  volumes,
	}
	var buf bytes.Buffer
	buf.WriteString("# Generated by PaaSOut from " + g.app.Source.Ref + " (" + g.app.Source.Kind + ").\n")
	buf.WriteString("# Images are built by deploy.sh; secrets come from secrets.env; PAASOUT_* values from .env.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (g *gen) dbService(d model.Database, svc string) (service, string) {
	vol := svc + "_data"
	pw := "${" + dbPasswordVar(d.Name) + "}"
	env := &yaml.Node{Kind: yaml.MappingNode}
	set := func(k, v string) {
		env.Content = append(env.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &yaml.Node{Kind: yaml.ScalarNode, Value: v, Style: yaml.DoubleQuotedStyle})
	}
	s := service{Restart: "unless-stopped", Logging: logging}
	switch d.Engine {
	case model.EnginePostgres:
		s.Image = "postgres:" + orDefault(majorVersion(d.Version), "17")
		set("POSTGRES_USER", dbUser(d))
		set("POSTGRES_PASSWORD", pw)
		set("POSTGRES_DB", dbName(d))
		s.Volumes = []string{vol + ":/var/lib/postgresql/data"}
		s.Healthcheck = map[string]any{"test": []string{"CMD-SHELL", "pg_isready -U " + dbUser(d)}, "interval": "5s", "retries": 20}
	case model.EngineMySQL:
		s.Image = "mysql:" + orDefault(d.Version, "8.4")
		set("MYSQL_DATABASE", dbName(d))
		set("MYSQL_USER", dbUser(d))
		set("MYSQL_PASSWORD", pw)
		set("MYSQL_ROOT_PASSWORD", "${"+dbRootPasswordVar(d.Name)+"}") // for full restores (triggers, routines)
		s.Volumes = []string{vol + ":/var/lib/mysql"}
		s.Healthcheck = map[string]any{"test": []string{"CMD-SHELL", "mysqladmin ping -h 127.0.0.1 --silent"}, "interval": "5s", "retries": 30}
	case model.EngineValkey:
		s.Image = "valkey/valkey:" + orDefault(majorVersion(d.Version), "8")
		s.Volumes = []string{vol + ":/data"}
	case model.EngineMongo:
		s.Image = "mongo:" + orDefault(majorVersion(d.Version), "7")
		set("MONGO_INITDB_ROOT_USERNAME", dbUser(d))
		set("MONGO_INITDB_ROOT_PASSWORD", pw)
		set("MONGO_INITDB_DATABASE", dbName(d))
		s.Volumes = []string{vol + ":/data/db"}
		s.Healthcheck = map[string]any{"test": []string{"CMD-SHELL", "(mongosh --quiet --eval 'db.adminCommand(\"ping\")' || mongo --quiet --eval 'db.adminCommand(\"ping\")') >/dev/null 2>&1 || exit 1"}, "interval": "5s", "retries": 30}
	default: // redis
		s.Image = "redis:" + orDefault(majorVersion(d.Version), "7")
		s.Volumes = []string{vol + ":/data"}
	}
	if len(env.Content) > 0 {
		s.Environment = env
	}
	return s, vol
}

// ---- Caddyfile ----

type route struct {
	domain   string // "" for every host; else only this host (ingress authority rules)
	path     string
	strip    bool
	upstream string // host:port, or "" for a static site
	root     string // static site directory
	comp     *model.Component
}

func (g *gen) routes() []route {
	var out []route
	any := false
	for i := range g.app.Components {
		c := &g.app.Components[i]
		if len(c.Routes) > 0 {
			any = true
		}
	}
	for i := range g.app.Components {
		c := &g.app.Components[i]
		if c.Kind != model.KindService && c.Kind != model.KindStaticSite {
			continue
		}
		rs := c.Routes
		if !any && len(out) == 0 && !c.Private {
			rs = []model.Route{{Path: "/"}} // no routes anywhere: the first public HTTP component is the site
		}
		for _, r := range rs {
			rt := route{domain: r.Domain, path: strings.TrimSuffix(r.Path, "/"), strip: !r.PreservePathPrefix, comp: c}
			if c.Kind == model.KindStaticSite {
				rt.root = AppDir(g.name) + "/sites/" + Slug(c.Name)
			} else {
				rt.upstream = g.edgeName(c.Name) + ":" + strconv.Itoa(c.HTTPPort)
			}
			out = append(out, rt)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].path) > len(out[j].path) })
	return out
}

func (g *gen) caddyfile() string {
	preview := g.name + "." + IPPlaceholder + ".sslip.io"
	if g.opts.ServerIP != "" {
		preview = g.name + "." + g.opts.ServerIP + ".sslip.io"
	}
	routes := g.routes()
	hosts := []string{}
	seen := map[string]bool{}
	for _, d := range g.app.Domains {
		if !seen[d.Name] {
			seen[d.Name] = true
			hosts = append(hosts, d.Name)
		}
	}
	for _, r := range routes { // a host named only in an ingress rule is served too
		if r.domain != "" && !seen[r.domain] {
			seen[r.domain] = true
			hosts = append(hosts, r.domain)
		}
	}
	hosts = append(hosts, preview)

	// Each host gets the routes for every host plus its own (ingress authority rules); hosts
	// with the same routes share a site block.
	type block struct {
		hosts  []string
		routes []route
	}
	var blocks []*block
	byKey := map[string]*block{}
	for _, h := range hosts {
		var rs []route
		var key strings.Builder
		own := map[string]bool{} // paths this host routes specifically
		for _, r := range routes {
			if r.domain == h {
				own[r.path] = true
			}
		}
		for i, r := range routes {
			// A host-specific route replaces the general one at the same path, so the result
			// never depends on Caddy's order between two identical matchers.
			if r.domain == h || (r.domain == "" && !own[r.path]) {
				rs = append(rs, r)
				fmt.Fprintf(&key, "%d,", i)
			}
		}
		if len(rs) == 0 {
			continue
		}
		if b, ok := byKey[key.String()]; ok {
			b.hosts = append(b.hosts, h)
			continue
		}
		b := &block{hosts: []string{h}, routes: rs}
		byKey[key.String()] = b
		blocks = append(blocks, b)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# PaaSOut: routes for %s. Imported by the server's edge Caddy (%s/edge).\n", g.name, Root)
	fmt.Fprintf(&b, "# %s is the preview hostname, usable before DNS points here.\n", preview)
	for bi, blk := range blocks {
		b.WriteString(strings.Join(blk.hosts, ", ") + " {\n")
		b.WriteString("\tencode zstd gzip\n")
		var errorPages []route
		for i, r := range blk.routes {
			m := fmt.Sprintf("@r%d_%d", bi, i)
			if r.path == "" {
				b.WriteString("\thandle {\n")
			} else {
				fmt.Fprintf(&b, "\t%s path %s %s/*\n", m, r.path, r.path)
				fmt.Fprintf(&b, "\thandle %s {\n", m)
				if r.strip {
					fmt.Fprintf(&b, "\t\turi strip_prefix %s\n", r.path)
				}
			}
			if r.root != "" {
				fmt.Fprintf(&b, "\t\troot * %s\n", r.root)
				if r.comp.CatchAll != "" {
					fmt.Fprintf(&b, "\t\ttry_files {path} {path}/ /%s\n", r.comp.CatchAll)
				}
				b.WriteString("\t\tfile_server\n")
				if r.comp.ErrorDocument != "" {
					errorPages = append(errorPages, r)
				}
			} else {
				fmt.Fprintf(&b, "\t\treverse_proxy %s {\n", r.upstream)
				b.WriteString("\t\t\theader_up Do-Connecting-Ip {remote_host}\n")
				if hc := r.comp.HealthCheck; hc != nil && hc.Path != "" {
					fmt.Fprintf(&b, "\t\t\thealth_uri %s\n", hc.Path)
					if hc.Port != 0 && hc.Port != r.comp.HTTPPort {
						fmt.Fprintf(&b, "\t\t\thealth_port %d\n", hc.Port)
					}
					b.WriteString("\t\t\thealth_interval 10s\n")
				}
				b.WriteString("\t\t\tlb_try_duration 10s\n")
				b.WriteString("\t\t}\n")
			}
			b.WriteString("\t}\n")
		}
		// Static sites' error pages: handle_errors is site-level in Caddy, never inside handle.
		if len(errorPages) > 0 {
			b.WriteString("\thandle_errors {\n")
			for i, r := range errorPages {
				if r.path == "" {
					b.WriteString("\t\thandle {\n")
				} else {
					m := fmt.Sprintf("@e%d_%d", bi, i)
					fmt.Fprintf(&b, "\t\t%s path %s %s/*\n", m, r.path, r.path)
					fmt.Fprintf(&b, "\t\thandle %s {\n", m)
				}
				fmt.Fprintf(&b, "\t\t\troot * %s\n\t\t\trewrite * /%s\n\t\t\tfile_server\n\t\t}\n", r.root, r.comp.ErrorDocument)
			}
			b.WriteString("\t}\n")
		}
		b.WriteString("}\n")
	}
	return b.String()
}

// ---- cron ----

func (g *gen) crontab() string {
	var b strings.Builder
	for _, c := range g.app.ComponentsOf(model.KindJob) {
		if c.Trigger != model.TriggerSchedule || c.Schedule == "" {
			continue
		}
		fmt.Fprintf(&b, "%s root cd %s && docker compose run --rm %s >> /var/log/paasout-%s-%s.log 2>&1\n",
			c.Schedule, AppDir(g.name), Slug(c.Name), g.name, Slug(c.Name))
	}
	if b.Len() == 0 {
		return ""
	}
	return "# PaaSOut: scheduled jobs for " + g.name + " (installed as /etc/cron.d/paasout-" + g.name + ", server time zone).\n" +
		"SHELL=/bin/sh\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n" + b.String()
}

// ---- helpers ----

func secretsExample(keys []string) string {
	var b strings.Builder
	b.WriteString("# Values for these variables go in secrets.env (kept 0600 on the server).\n")
	b.WriteString("# Pass your own file with --env-file; PaaSOut copies only these keys (and PAASOUT_*).\n")
	for _, k := range keys {
		b.WriteString(k + "=\n")
	}
	b.WriteString("# Optional:\n# PAASOUT_GIT_TOKEN=    (read access to a private repo)\n")
	return b.String()
}

// endpoints records how a container reaches each dev database on the server: the app's own
// Compose network, the service name, and (for a full restore) the superuser.
func (g *gen) endpoints(b *runtimes.Bundle) {
	for _, d := range g.app.Databases {
		svc, ok := g.dbSvc[d.Name]
		if !ok || (d.Engine != model.EnginePostgres && d.Engine != model.EngineMySQL) {
			continue
		}
		if b.DBEndpoints == nil {
			b.DBEndpoints, b.DBPasswordVars = map[string]runtimes.DBEndpoint{}, map[string]string{}
		}
		ep := runtimes.DBEndpoint{Engine: d.Engine, Network: "paasout-" + g.name + "_default", Host: svc, Database: dbName(d)}
		switch d.Engine {
		case model.EnginePostgres:
			ep.Version, ep.Port, ep.User = orDefault(majorVersion(d.Version), "17"), "5432", dbUser(d)
			b.DBPasswordVars[d.Name] = dbPasswordVar(d.Name)
		case model.EngineMySQL:
			ep.Version, ep.Port, ep.User = orDefault(d.Version, "8.4"), "3306", "root"
			b.DBPasswordVars[d.Name] = dbRootPasswordVar(d.Name)
		}
		b.DBEndpoints[d.Name] = ep
	}
}

// runsOnServer reports whether the compose runtime can run a dev database of this engine.
func runsOnServer(e model.Engine) bool {
	switch e {
	case model.EnginePostgres, model.EngineMySQL, model.EngineRedis, model.EngineValkey, model.EngineMongo:
		return true
	}
	return false
}

func dbByName(app *model.App, name string) model.Database {
	for _, d := range app.Databases {
		if d.Name == name {
			return d
		}
	}
	return model.Database{Name: name}
}

func dbPasswordVar(name string) string {
	return "PAASOUT_DB_" + strings.ToUpper(strings.ReplaceAll(Slug(name), "-", "_")) + "_PASSWORD"
}

func dbRootPasswordVar(name string) string {
	return strings.TrimSuffix(dbPasswordVar(name), "_PASSWORD") + "_ROOT_PASSWORD"
}

func dbUser(d model.Database) string { return orDefault(d.DBUser, "app") }
func dbName(d model.Database) string { return orDefault(d.DBName, "app") }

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

func indexOf(app *model.App, name string) int {
	for i, c := range app.Components {
		if c.Name == name {
			return i
		}
	}
	return -1
}

func hasKey(list []model.EnvVar, key string) bool {
	for _, e := range list {
		if e.Key == key {
			return true
		}
	}
	return false
}

func hasEnvKey(n *yaml.Node, key string) bool {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return true
		}
	}
	return false
}
