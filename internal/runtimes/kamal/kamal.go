// Package kamal deploys apps with Kamal 2 (https://kamal-deploy.org), Basecamp's deploy tool:
// kamal-proxy on ports 80/443 with automatic HTTPS, zero-downtime container swaps, accessories
// for databases. The app keeps a normal Kamal setup (config/deploy.yml, .kamal/secrets, hooks)
// that works from a laptop or CI too.
//
// Where Kamal runs: Kamal is a Ruby gem that deploys over ssh, usually from a laptop. PaaSOut
// doesn't make anyone install Ruby: deploy.sh runs Kamal on the server itself, from Kamal's
// official image (ghcr.io/basecamp/kamal, pinned), with the server's Docker socket mounted, and
// Kamal reaches "its" server over ssh to itself (a key made for that, in /opt/paasout/kamal/ssh;
// an ssh config there maps the server's public IP to 127.0.0.1). bin/kamal wraps that
// `docker run`, so `bin/kamal app logs` works on the server.
//
// Registry: Kamal pushes images to a registry and pulls them on the hosts. Kamal 2's built-in
// local registry (`registry: server: localhost:5555`) runs it on the deploying machine and
// forwards its port to each host over ssh; with Kamal running on the host itself the forward's
// port is the registry's own, so it can't bind. Instead PaaSOut runs a registry:3 container on
// the server bound to 127.0.0.1:5555 and gives Kamal `server: 127.0.0.1:5555` (a remote registry
// as far as Kamal knows; Docker allows plain HTTP to loopback registries). Builds use Docker's
// own driver (`builder: driver: docker`) so the push comes from the daemon, which can reach it.
// Nothing leaves the server and no registry account is needed.
//
// Docs followed (Kamal 2.12):
//
//	https://kamal-deploy.org/docs/configuration/overview/
//	https://kamal-deploy.org/docs/configuration/docker-registry/   (local registry, server:)
//	https://kamal-deploy.org/docs/configuration/builders/          (driver: docker, context, pack)
//	https://kamal-deploy.org/docs/configuration/roles/             (servers, cmd, options)
//	https://kamal-deploy.org/docs/configuration/proxy/             (hosts, app_port, ssl, healthcheck)
//	https://kamal-deploy.org/docs/configuration/environment-variables/ (clear/secret, aliases)
//	https://kamal-deploy.org/docs/configuration/accessories/
//	https://kamal-deploy.org/docs/hooks/overview/ and /docs/hooks/pre-deploy/
//	https://kamal-deploy.org/docs/commands/app/                    (app exec --version/--roles)
//	https://kamal-deploy.org/docs/installation/dockerized/         (running Kamal from its image)
package kamal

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
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/compose"
	"github.com/paasout/paasout/internal/version"
	"gopkg.in/yaml.v3"
)

const (
	// Image is the Kamal release deploy.sh runs.
	Image = "ghcr.io/basecamp/kamal:v2.12.0"
	// Registry is the server's own registry, bound to loopback.
	Registry = "127.0.0.1:5555"
	// Network is the Docker network Kamal runs the app and its accessories on (Kamal's default).
	Network = "kamal"
	// KeyDir holds the key Kamal uses to ssh from the server to itself.
	KeyDir = runtimes.Root + "/kamal/ssh"
	// PackVersion is the Cloud Native Buildpacks CLI added to the Kamal image for buildpack apps.
	PackVersion = "v0.38.2"
	// NotesFile lists what the kamal runtime doesn't carry over; PlanServer turns it into a warning.
	NotesFile = "NOT-MIGRATED.md"
	// LabelApp is the label on a database accessory's container naming the app that made it.
	LabelApp = "paasout.app"

	ipERB   = "<%= ENV.fetch('PAASOUT_SERVER_IP') %>"
	archERB = "<%= ENV.fetch('PAASOUT_ARCH', 'amd64') %>"
	// commitERB is the deployed version: deploy.sh sets VERSION to the commit it builds.
	commitERB = "<%= ENV.fetch('VERSION', '') %>"
)

func init() { runtimes.Register(Runtime{}) }

// Runtime is the kamal runtime.
type Runtime struct{}

func (Runtime) Info() runtimes.Info {
	return runtimes.Info{
		Name: "kamal", Title: "Kamal 2", DataMove: true,
		Notes: "A standard Kamal 2 setup (config/deploy.yml, .kamal/secrets, hooks). Kamal runs on the server from its official image " +
			"against the server itself, with a registry on 127.0.0.1: nothing to install locally. kamal-proxy gives automatic HTTPS. Redeploy with deploy.sh.",
		Needs: []string{"PAASOUT_GIT_TOKEN (private repos: a GitHub token with Contents: Read)", "PAASOUT_REGISTRY_USER / PAASOUT_REGISTRY_PASSWORD (private base images)"},
	}
}

type gen struct {
	app      *model.App
	name     string
	opts     runtimes.Options
	main     *model.Component
	build    model.Build
	roles    []role
	pre      []*model.Component
	post     []*model.Component
	crons    []*model.Component
	dbs      []*accessory
	notes    []string
	secrets  map[string]bool // app secrets and unresolved values: from secrets.env
	derived  map[string]string
	appURL   string
	buildpck bool
}

// role is one Kamal role: a long-running component.
type role struct {
	Name string
	Comp *model.Component
}

// accessory is a dev database run as a Kamal accessory.
type accessory struct {
	DB      model.Database
	Name    string // accessory name
	Host    string // its container name on the kamal network: <service>-<name>
	PassVar string // the generated password's name in .kamal/secrets
	RootVar string // MySQL: the generated root password's name (restoring a full dump needs root)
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
	g := &gen{app: app, name: name, opts: opts, secrets: map[string]bool{}, derived: map[string]string{}}
	for _, k := range app.SecretNames() {
		g.secrets[k] = true
	}
	g.appURL = "${PAASOUT_PREVIEW_URL}"
	for _, d := range app.Domains {
		if (d.Primary || g.appURL == "${PAASOUT_PREVIEW_URL}") && !d.Wildcard && !strings.HasPrefix(d.Name, "*.") {
			g.appURL = "https://" + d.Name
		}
	}
	if err := g.plan(); err != nil {
		return nil, err
	}
	deployYML, err := g.deployYML()
	if err != nil {
		return nil, err
	}
	b := &runtimes.Bundle{Runtime: "kamal", App: name, Dir: runtimes.AppDir(name)}
	add := func(p string, content []byte, mode uint32) {
		b.Files = append(b.Files, runtimes.File{Path: p, Content: content, Mode: mode})
	}
	add("config/deploy.yml", deployYML, 0o644)
	b.SecretKeys = g.secretKeys()
	add(".kamal/secrets", []byte(g.secretsTemplate()), 0o644)
	add("secrets.derived", []byte(g.derivedSecrets()), 0o644)
	if h := g.preDeployHook(); h != "" {
		add(".kamal/hooks/pre-deploy", []byte(h), 0o755)
	}
	if h := g.postDeployHook(); h != "" {
		add(".kamal/hooks/post-deploy", []byte(h), 0o755)
	}
	add("bin/kamal", []byte(g.wrapper()), 0o755)
	if g.buildpck {
		add("kamal.Dockerfile", []byte(kamalDockerfile()), 0o644)
	}
	if g.build.Image != nil {
		add("build/Dockerfile", []byte("# The app's prebuilt image; Kamal builds this to add its service label.\nFROM "+g.build.Image.String()+"\n"), 0o644)
	}
	add("deploy.sh", []byte(g.deployScript()), 0o755)
	if cron := g.crontab(); cron != "" {
		add("crontab", []byte(cron), 0o644)
	}
	add("secrets.env.example", []byte(secretsExample(b.SecretKeys)), 0o644)
	if wf := g.githubAction(); wf != "" {
		add("extras/github-actions-deploy.yml", []byte(wf), 0o644)
	}
	if len(g.notes) > 0 {
		var n strings.Builder
		fmt.Fprintf(&n, "# What the Kamal runtime doesn't carry over for %s\n\n", name)
		for _, s := range g.notes {
			n.WriteString("- " + s + "\n")
		}
		add(NotesFile, []byte(n.String()), 0o644)
	}
	b.Manifest = runtimes.Manifest{App: name, Runtime: "kamal", Source: app.Source.Kind, Version: version.Version}
	for _, d := range app.Domains {
		b.Manifest.Domains = append(b.Manifest.Domains, d.Name)
	}
	for _, r := range g.roles {
		n := r.Comp.Instances
		if n < 1 {
			n = 1
		}
		b.Manifest.MemoryMB += r.Comp.MemoryMB * n
		b.Manifest.Components = append(b.Manifest.Components, r.Comp.Name)
	}
	for _, c := range append(append(append([]*model.Component{}, g.pre...), g.post...), g.crons...) {
		b.Manifest.Components = append(b.Manifest.Components, c.Name)
	}
	if g.main.Kind == model.KindService && g.main.HealthCheck != nil {
		b.Manifest.Health = g.main.HealthCheck.Path
	}
	manifest, _ := json.MarshalIndent(b.Manifest, "", "  ")
	add("paasout.json", append(manifest, '\n'), 0o644)
	add("README.md", []byte(g.readme(b)), 0o644)
	b.Summary = g.summary()
	g.endpoints(b)
	return b, nil
}

func (g *gen) note(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	for _, n := range g.notes {
		if n == msg {
			return
		}
	}
	g.notes = append(g.notes, msg)
}

func (g *gen) plan() error {
	for _, kinds := range [][]model.Kind{{model.KindService}, {model.KindWorker}} {
		if cs := g.app.ComponentsOf(kinds...); len(cs) > 0 {
			g.main = cs[0]
			break
		}
	}
	if g.main == nil {
		return fmt.Errorf("the kamal runtime needs a service or worker to deploy (use --runtime compose for jobs or static sites only)")
	}
	g.build = g.main.Build
	if g.build.Git == nil && g.build.Image == nil {
		return fmt.Errorf("component %s has no repository or image to build from", g.main.Name)
	}
	g.buildpck = g.build.Git != nil && g.build.Dockerfile == ""
	if g.buildpck && buildpackFor(g.build.Buildpack) == "" {
		g.note("%s is built with buildpacks but PaaSOut doesn't know which one for %q; config/deploy.yml lists heroku/nodejs, change it to your language's.", g.main.Name, g.build.Buildpack)
	}
	used := map[string]bool{}
	for i := range g.app.Components {
		c := &g.app.Components[i]
		if c.Kind == model.KindStaticSite {
			g.note("Static site %s isn't deployed: a Kamal service is one image. Serve it from the app, deploy it as its own Kamal service, or use the compose runtime.", c.Name)
			continue
		}
		if !sameSource(c.Build, g.build) {
			g.note("Component %s builds from a different source than %s; a Kamal service has one image, so it isn't deployed. Give it its own config/deploy.yml.", c.Name, g.main.Name)
			continue
		}
		switch c.Kind {
		case model.KindService, model.KindWorker:
			if c != g.main && c.Command == "" {
				g.note("%s has no run command (it ran the image's default command, %s's), so it isn't deployed as a role.", c.Name, g.main.Name)
				continue
			}
			n := compose.Slug(c.Name)
			if used[n] {
				n += "-" + strconv.Itoa(i)
			}
			used[n] = true
			g.roles = append(g.roles, role{Name: n, Comp: c})
			if c.Kind == model.KindService && c != g.main {
				g.note("Service %s runs as role %s without a route of its own (kamal-proxy serves the primary role).", c.Name, n)
			}
			if c.Instances > 1 {
				g.note("%s ran %d instances; Kamal runs one container per role on each host, so it runs one here.", c.Name, c.Instances)
			}
			if c.Autoscale != nil {
				g.note("%s autoscaled; Kamal doesn't, so it runs one container.", c.Name)
			}
		case model.KindJob:
			if c.Command == "" {
				g.note("Job %s has no run command, so it can't run with `kamal app exec`.", c.Name)
				continue
			}
			switch c.Trigger {
			case model.TriggerPreDeploy:
				g.pre = append(g.pre, c)
			case model.TriggerPostDeploy:
				g.post = append(g.post, c)
			case model.TriggerSchedule:
				if c.Schedule == "" {
					continue
				}
				if c.TimeZone != "" && c.TimeZone != "UTC" {
					g.note("Scheduled job %s ran in time zone %s; the server's cron uses its own (usually UTC).", c.Name, c.TimeZone)
				}
				g.crons = append(g.crons, c)
			default:
				g.note("Job %s (%s) has no Kamal equivalent; run it with `bin/kamal app exec --roles %s '%s'`.", c.Name, c.Trigger, compose.Slug(g.main.Name), c.Command)
			}
		}
	}
	if len(g.roles) == 0 || g.roles[0].Comp != g.main {
		return fmt.Errorf("internal: no primary role")
	}
	for _, d := range g.app.Domains {
		if d.Wildcard || strings.HasPrefix(d.Name, "*.") {
			g.note("Wildcard domain %s isn't served: kamal-proxy's Let's Encrypt certificates are per host.", d.Name)
		}
	}
	for _, d := range g.app.Databases {
		if d.Managed {
			continue
		}
		switch d.Engine {
		case model.EnginePostgres, model.EngineMySQL, model.EngineRedis, model.EngineValkey:
		default:
			g.note("Database %s (%s) isn't set up as an accessory; set its connection variables in your env file.", d.Name, d.Engine)
			continue
		}
		n := compose.Slug(d.Name)
		if used[n] {
			n += "-db"
		}
		a := &accessory{DB: d, Name: n, Host: g.name + "-" + n, PassVar: "PAASOUT_DB_" + envName(d.Name) + "_PASSWORD"}
		if d.Engine == model.EngineMySQL {
			a.RootVar = "PAASOUT_DB_" + envName(d.Name) + "_ROOT_PASSWORD"
		}
		g.dbs = append(g.dbs, a)
	}
	return nil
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

func cleanDir(d string) string { return strings.Trim(path.Clean("/"+d), "/") }

func envName(s string) string { return strings.ToUpper(strings.ReplaceAll(compose.Slug(s), "-", "_")) }

// buildpackFor maps a PaaS's language hint to a Heroku buildpack on heroku/builder:24.
func buildpackFor(hint string) string {
	h := strings.ToLower(hint)
	for _, m := range []struct{ key, bp string }{
		{"node", "heroku/nodejs"}, {"php", "heroku/php"}, {"python", "heroku/python"}, {"ruby", "heroku/ruby"},
		{"go", "heroku/go"}, {"java", "heroku/java"}, {"scala", "heroku/scala"}, {"dotnet", "heroku/dotnet"},
	} {
		if strings.Contains(h, m.key) {
			return m.bp
		}
	}
	return ""
}

func (g *gen) db(name string) *accessory {
	for _, a := range g.dbs {
		if a.DB.Name == name {
			return a
		}
	}
	return nil
}

func (g *gen) appDomain() string {
	if g.appURL == "${PAASOUT_PREVIEW_URL}" {
		return "${PAASOUT_PREVIEW_DOMAIN}"
	}
	return strings.TrimPrefix(g.appURL, "https://")
}

func (g *gen) ip() string {
	if g.opts.ServerIP != "" {
		return g.opts.ServerIP
	}
	return ipERB
}

func (g *gen) previewHost() string { return g.name + "." + g.ip() + ".sslip.io" }

func (g *gen) bindCtx() bindings.Context {
	return bindings.Context{
		App: g.app, AppURL: g.appURL, AppDomain: g.appDomain(),
		// Kamal names containers per version, so components have no stable private hostname:
		// ${component.PRIVATE_URL} must come from the env file.
		Database: func(name string) (bindings.DB, bool) {
			a := g.db(name)
			if a == nil {
				return bindings.DB{}, false
			}
			pw := "${" + a.PassVar + "}"
			switch a.DB.Engine {
			case model.EnginePostgres:
				return bindings.DB{URL: fmt.Sprintf("postgres://app:%s@%s:5432/app", pw, a.Host), Host: a.Host, Port: "5432", User: "app", Password: pw, Database: "app"}, true
			case model.EngineMySQL:
				return bindings.DB{URL: fmt.Sprintf("mysql://app:%s@%s:3306/app", pw, a.Host), Host: a.Host, Port: "3306", User: "app", Password: pw, Database: "app"}, true
			default:
				return bindings.DB{URL: "redis://" + a.Host + ":6379", Host: a.Host, Port: "6379"}, true
			}
		},
	}
}

var (
	bindingRe     = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)
	placeholderRe = regexp.MustCompile(`\$\{(PAASOUT_[A-Z0-9_]+)\}`)
)

// value resolves a variable for deploy.yml. kind is "clear" (ERB for the commit and preview
// URL), "derived" (needs a generated password: it goes in .kamal/secrets, in dotenv syntax)
// or "unresolved" (must come from the env file).
func (g *gen) value(v string) (out, kind string) {
	ctx := g.bindCtx()
	var resolved strings.Builder
	last := 0
	for _, m := range bindingRe.FindAllStringSubmatchIndex(v, -1) {
		resolved.WriteString(escapeLiteral(v[last:m[0]]))
		val, ok := bindings.Resolve(ctx, v[m[2]:m[3]])
		if !ok {
			return "", "unresolved"
		}
		resolved.WriteString(val)
		last = m[1]
	}
	resolved.WriteString(escapeLiteral(v[last:]))
	r := resolved.String()
	if strings.Contains(r, "${PAASOUT_DB_") {
		// A generated password: the value goes in .kamal/secrets (see derivedSecrets).
		return r, "derived"
	}
	return placeholderRe.ReplaceAllStringFunc(r, func(m string) string {
		switch m[2 : len(m)-1] {
		case "PAASOUT_COMMIT":
			return commitERB
		case "PAASOUT_PREVIEW_URL":
			return "https://" + g.previewHost()
		case "PAASOUT_PREVIEW_DOMAIN":
			return g.previewHost()
		}
		return m
	}), "clear"
}

// escapeLiteral keeps literal text literal: "<%" would start ERB in deploy.yml. (Derived values
// are re-escaped for dotenv in derivedSecrets.)
func escapeLiteral(s string) string { return strings.ReplaceAll(s, "<%", "<%%") }

// env sorts a set of variables into clear values and secret names.
func (g *gen) env(vars []model.EnvVar) (clear *yaml.Node, secret []string) {
	clear = &yaml.Node{Kind: yaml.MappingNode}
	for _, e := range vars {
		if !e.InRuntime() {
			continue
		}
		if e.Secret {
			secret = append(secret, e.Key)
			continue
		}
		v, kind := g.value(e.Value)
		switch kind {
		case "unresolved":
			g.secrets[e.Key] = true
			secret = append(secret, e.Key)
		case "derived":
			g.derived[e.Key] = v
			secret = append(secret, e.Key)
		default:
			clear.Content = append(clear.Content, str(e.Key), quoted(v))
		}
	}
	return clear, secret
}

func str(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: s} }

// quoted is a double-quoted YAML string: ERB uses single quotes inside, which stay literal.
func quoted(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Value: s, Style: yaml.DoubleQuotedStyle}
}

func mapping(kv ...any) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i < len(kv); i += 2 {
		var v *yaml.Node
		switch x := kv[i+1].(type) {
		case *yaml.Node:
			v = x
		case string:
			v = str(x)
		case int:
			v = &yaml.Node{Kind: yaml.ScalarNode, Value: strconv.Itoa(x), Tag: "!!int"}
		case bool:
			v = &yaml.Node{Kind: yaml.ScalarNode, Value: strconv.FormatBool(x), Tag: "!!bool"}
		case []string:
			v = &yaml.Node{Kind: yaml.SequenceNode}
			for _, s := range x {
				v.Content = append(v.Content, quoted(s))
			}
		}
		n.Content = append(n.Content, str(kv[i].(string)), v)
	}
	return n
}

func envNode(clear *yaml.Node, secret []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode}
	if len(clear.Content) > 0 {
		n.Content = append(n.Content, str("clear"), clear)
	}
	if len(secret) > 0 {
		n.Content = append(n.Content, str("secret"), mapping("x", secret).Content[1])
	}
	return n
}

func (g *gen) srcDir() string { return "src/" + g.name }

// VolumeDir is the host directory that holds an app's persistent volume. Containers come and
// go; the directory stays, so deploys and rollbacks keep its files.
func VolumeDir(app, volume string) string {
	return runtimes.Root + "/volumes/" + model.Slug(app) + "/" + model.Slug(volume)
}

// volumes are a role's persistent volumes as host-directory:path binds: its component's and,
// for the primary role, those of the jobs Kamal runs in it (`kamal app exec` uses its options).
func (g *gen) volumes(r role) []string {
	comps := []*model.Component{r.Comp}
	if r.Comp == g.main {
		comps = append(append(append(comps, g.pre...), g.post...), g.crons...)
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range comps {
		for _, v := range c.Volumes {
			if !seen[v.Path] {
				seen[v.Path] = true
				out = append(out, VolumeDir(g.name, v.Name)+":"+v.Path)
			}
		}
	}
	return out
}

// volumeDirs are every host directory the roles mount.
func (g *gen) volumeDirs() []string {
	var out []string
	for _, r := range g.roles {
		for _, v := range g.volumes(r) {
			dir, _, _ := strings.Cut(v, ":")
			if !slices.Contains(out, dir) {
				out = append(out, dir)
			}
		}
	}
	return out
}

func (g *gen) deployYML() ([]byte, error) {
	root := &yaml.Node{Kind: yaml.MappingNode}
	set := func(k string, v *yaml.Node) { root.Content = append(root.Content, str(k), v) }
	set("service", str(g.name))
	set("image", str(g.name))

	servers := &yaml.Node{Kind: yaml.MappingNode}
	for _, r := range g.roles {
		c := r.Comp
		rn := mapping("hosts", []string{g.ip()})
		if c.Command != "" {
			rn.Content = append(rn.Content, str("cmd"), quoted(c.Command))
		}
		opts := &yaml.Node{Kind: yaml.MappingNode}
		if g.buildpck && c.Command != "" {
			opts.Content = append(opts.Content, str("entrypoint"), str("launcher")) // run commands through the CNB launcher
		}
		if c.MemoryMB > 0 {
			opts.Content = append(opts.Content, str("memory"), str(strconv.Itoa(c.MemoryMB)+"m"))
		}
		if vols := g.volumes(r); len(vols) > 0 {
			opts.Content = append(opts.Content, mapping("volume", vols).Content...) // --volume, once each
		}
		if len(opts.Content) > 0 {
			rn.Content = append(rn.Content, str("options"), opts)
		}
		if clear, secret := g.env(c.Env); len(clear.Content) > 0 || len(secret) > 0 {
			rn.Content = append(rn.Content, str("env"), envNode(clear, secret))
		}
		if c.Kind == model.KindService && c == g.main {
			// The primary role gets the root proxy settings.
		} else if c == g.main {
			rn.Content = append(rn.Content, str("proxy"), &yaml.Node{Kind: yaml.ScalarNode, Value: "false", Tag: "!!bool"})
		}
		servers.Content = append(servers.Content, str(r.Name), rn)
	}
	set("servers", servers)
	if g.roles[0].Name != "web" {
		set("primary_role", str(g.roles[0].Name))
	}

	if g.main.Kind == model.KindService {
		hosts := []string{}
		for _, d := range g.app.Domains {
			if !d.Wildcard && !strings.HasPrefix(d.Name, "*.") {
				hosts = append(hosts, d.Name)
			}
		}
		hosts = append(hosts, g.previewHost())
		hc := mapping("path", "/", "interval", 3, "timeout", 5)
		if h := g.main.HealthCheck; h != nil && h.Path != "" {
			hc = mapping("path", h.Path, "interval", 3, "timeout", max(5, h.TimeoutSeconds))
		}
		proxy := mapping("hosts", hosts, "app_port", g.main.HTTPPort, "ssl", true, "healthcheck", hc)
		if g.main.HealthCheck != nil && g.main.HealthCheck.InitialDelaySeconds > 0 {
			// Give a slow-booting app the time it had on the old platform (Kamal's default is 30s).
			set("deploy_timeout", &yaml.Node{Kind: yaml.ScalarNode, Value: strconv.Itoa(max(30, g.main.HealthCheck.InitialDelaySeconds+30)), Tag: "!!int"})
		}
		set("proxy", proxy)
	}

	set("registry", mapping("server", Registry, "username", "paasout", "password", []string{"KAMAL_REGISTRY_PASSWORD"}))

	builder := mapping("arch", quoted(archERB))
	switch {
	case g.build.Image != nil:
		builder.Content = append(builder.Content, str("driver"), str("docker"), str("context"), str("build"), str("dockerfile"), str("build/Dockerfile"))
	case g.buildpck:
		ctx := path.Join(g.srcDir(), cleanDir(g.build.SourceDir))
		bp := orDefault(buildpackFor(g.build.Buildpack), "heroku/nodejs")
		builder.Content = append(builder.Content, str("context"), str(ctx),
			str("pack"), mapping("builder", "heroku/builder:24", "buildpacks", []string{bp}))
	default:
		ctx := path.Join(g.srcDir(), cleanDir(g.build.SourceDir))
		builder.Content = append(builder.Content, str("driver"), str("docker"), str("context"), str(ctx),
			str("dockerfile"), str(path.Join(g.srcDir(), cleanDir(g.build.Dockerfile))))
	}
	args := &yaml.Node{Kind: yaml.MappingNode}
	var buildSecrets []string
	for _, e := range g.buildEnv() {
		if e.Secret {
			buildSecrets = append(buildSecrets, e.Key)
			continue
		}
		v, kind := g.value(e.Value)
		if kind != "clear" {
			buildSecrets = append(buildSecrets, e.Key)
			if kind == "derived" {
				g.derived[e.Key] = v
			} else {
				g.secrets[e.Key] = true
			}
			continue
		}
		args.Content = append(args.Content, str(e.Key), quoted(v))
	}
	if len(args.Content) > 0 {
		builder.Content = append(builder.Content, str("args"), args)
	}
	if len(buildSecrets) > 0 {
		builder.Content = append(builder.Content, str("secrets"), mapping("x", buildSecrets).Content[1])
		g.note("Build-time secrets (%s) are BuildKit secrets with Kamal, not build args: read them in the Dockerfile with `RUN --mount=type=secret,id=NAME`.", strings.Join(buildSecrets, ", "))
	}
	set("builder", builder)

	clear, secret := g.env(g.app.Env)
	if len(clear.Content) > 0 || len(secret) > 0 {
		set("env", envNode(clear, secret))
	}

	if len(g.dbs) > 0 {
		accs := &yaml.Node{Kind: yaml.MappingNode}
		for _, a := range g.dbs {
			accs.Content = append(accs.Content, str(a.Name), g.accessory(a))
		}
		set("accessories", accs)
	}
	set("ssh", mapping("user", "root"))
	if len(g.pre) > 0 || len(g.post) > 0 {
		set("hooks_output", str(":verbose")) // show the jobs' output in deploy logs
	}

	var buf bytes.Buffer
	buf.WriteString("# Generated by PaaSOut from " + g.app.Source.Ref + " (" + g.app.Source.Kind + "). Kamal 2: https://kamal-deploy.org/docs/configuration/overview/\n")
	buf.WriteString("# ERB: PAASOUT_SERVER_IP and PAASOUT_ARCH come from kamal.env, VERSION (the commit) from deploy.sh.\n")
	buf.WriteString("# Images go to a registry on the server itself (" + Registry + ", see README.md).\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildEnv is the build-time variables of the deployed components (app-level ones included).
func (g *gen) buildEnv() []model.EnvVar {
	var out []model.EnvVar
	seen := map[string]bool{}
	for _, r := range g.roles {
		for _, e := range g.app.EffectiveEnv(r.Comp) {
			if e.InBuild() && !seen[e.Key] {
				seen[e.Key] = true
				out = append(out, e)
			}
		}
	}
	return out
}

func (g *gen) accessory(a *accessory) *yaml.Node {
	d := a.DB
	var image, dir string
	clear := &yaml.Node{Kind: yaml.MappingNode}
	var secret []string
	switch d.Engine {
	case model.EnginePostgres:
		image, dir = "postgres:"+orDefault(majorVersion(d.Version), "17"), "data:/var/lib/postgresql/data"
		clear.Content = append(clear.Content, str("POSTGRES_USER"), quoted("app"), str("POSTGRES_DB"), quoted("app"))
		secret = []string{"POSTGRES_PASSWORD:" + a.PassVar}
	case model.EngineMySQL:
		image, dir = "mysql:"+orDefault(d.Version, "8.4"), "data:/var/lib/mysql"
		// A known root password (not MYSQL_RANDOM_ROOT_PASSWORD): copying data in needs root,
		// since an ordinary user can't create triggers or routines with binary logging on.
		clear.Content = append(clear.Content, str("MYSQL_USER"), quoted("app"), str("MYSQL_DATABASE"), quoted("app"))
		secret = []string{"MYSQL_PASSWORD:" + a.PassVar, "MYSQL_ROOT_PASSWORD:" + a.RootVar}
	case model.EngineValkey:
		image, dir = "valkey/valkey:"+orDefault(majorVersion(d.Version), "8"), "data:/data"
	default:
		image, dir = "redis:"+orDefault(majorVersion(d.Version), "7"), "data:/data"
	}
	// The label says which app made the container: deploy.sh never uses one another app made.
	n := mapping("image", image, "host", quoted(g.ip()), "directories", []string{dir}, "labels", mapping(LabelApp, g.name))
	if len(clear.Content) > 0 || len(secret) > 0 {
		n.Content = append(n.Content, str("env"), envNode(clear, secret))
	}
	return n
}

func (g *gen) secretKeys() []string {
	out := make([]string, 0, len(g.secrets))
	for k := range g.secrets {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (g *gen) passwordVars() []string {
	var out []string
	for _, a := range g.dbs {
		if a.DB.Engine == model.EnginePostgres || a.DB.Engine == model.EngineMySQL {
			out = append(out, a.PassVar)
		}
		if a.RootVar != "" {
			out = append(out, a.RootVar)
		}
	}
	return out
}

// endpoints records how a container reaches each Postgres and MySQL accessory: Kamal runs
// accessories on its "kamal" network under the name <service>-<accessory>. The Postgres user is
// the image's superuser (POSTGRES_USER); MySQL uses root. Passwords stay in generated.env on
// the server: DBPasswordVars names them.
func (g *gen) endpoints(b *runtimes.Bundle) {
	for _, a := range g.dbs {
		ep := runtimes.DBEndpoint{Engine: a.DB.Engine, Network: Network, Host: a.Host, Database: "app"}
		var pwVar string
		switch a.DB.Engine {
		case model.EnginePostgres:
			ep.Version, ep.Port, ep.User, pwVar = orDefault(majorVersion(a.DB.Version), "17"), "5432", "app", a.PassVar
		case model.EngineMySQL:
			ep.Version, ep.Port, ep.User, pwVar = orDefault(a.DB.Version, "8.4"), "3306", "root", a.RootVar
		default:
			continue
		}
		if b.DBEndpoints == nil {
			b.DBEndpoints, b.DBPasswordVars = map[string]runtimes.DBEndpoint{}, map[string]string{}
		}
		b.DBEndpoints[a.DB.Name], b.DBPasswordVars[a.DB.Name] = ep, pwVar
	}
}

// secretsTemplate is .kamal/secrets as it belongs in a repo: names read from the environment.
// deploy.sh replaces it on the server with the values (0600).
func (g *gen) secretsTemplate() string {
	var b strings.Builder
	b.WriteString("# Kamal secrets: https://kamal-deploy.org/docs/configuration/environment-variables/#secrets\n")
	b.WriteString("# Read from the environment, so this file can be committed. On the server, deploy.sh writes\n")
	b.WriteString("# the real values here (0600) from secrets.env and generated.env.\n")
	b.WriteString("KAMAL_REGISTRY_PASSWORD=$KAMAL_REGISTRY_PASSWORD\n")
	for _, k := range g.passwordVars() {
		b.WriteString(k + "=$" + k + "\n")
	}
	for _, k := range g.secretKeys() {
		b.WriteString(k + "=$" + k + "\n")
	}
	b.WriteString(g.derivedSecrets())
	return b.String()
}

// derivedSecrets are values built from generated database passwords, in dotenv syntax.
func (g *gen) derivedSecrets() string {
	keys := make([]string, 0, len(g.derived))
	for k := range g.derived {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + dotenvQuote(g.derived[k]) + "\n")
	}
	return b.String()
}

// dotenvQuote re-quotes a derived value for dotenv: literal $, " and \ are escaped, the
// ${PAASOUT_DB_*} references stay live (dotenv resolves them from earlier lines).
func dotenvQuote(inner string) string {
	var b strings.Builder
	last := 0
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "<%%", "<%")
	for _, m := range placeholderRe.FindAllStringIndex(inner, -1) {
		b.WriteString(esc.Replace(inner[last:m[0]]))
		b.WriteString(inner[m[0]:m[1]])
		last = m[1]
	}
	b.WriteString(esc.Replace(inner[last:]))
	return `"` + b.String() + `"`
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
	b.WriteString("# (0600) on the server; deploy.sh writes them into .kamal/secrets (0600) for Kamal.\n")
	for _, k := range keys {
		b.WriteString(k + "=\n")
	}
	b.WriteString("# Optional:\n# PAASOUT_GIT_TOKEN=    (read access to a private repo)\n")
	return b.String()
}

func (g *gen) summary() string {
	var names []string
	for _, r := range g.roles {
		names = append(names, r.Name)
	}
	s := "Builds the image on the server with Kamal (from its official image)"
	if len(g.dbs) > 0 {
		s += ", boots the database accessories once"
	}
	if len(g.pre) > 0 {
		var pre []string
		for _, c := range g.pre {
			pre = append(pre, c.Name)
		}
		s += ", runs " + strings.Join(pre, ", ") + " in the pre-deploy hook"
	}
	s += ", then starts roles " + strings.Join(names, ", ") + " behind kamal-proxy"
	if len(g.notes) > 0 {
		s += fmt.Sprintf(" (%d things not carried over: see %s)", len(g.notes), NotesFile)
	}
	return s + "; the old platform keeps running untouched."
}
