// Package render reads Render apps, from the Render API (render:<service>) or from a Blueprint
// (render.yaml). Both produce Origin.Kind "render".
//
// Documentation followed:
//   - Blueprint spec: https://render.com/docs/blueprint-spec
//   - API: https://api-docs.render.com/reference/list-services,
//     https://api-docs.render.com/reference/retrieve-service,
//     https://api-docs.render.com/reference/get-env-vars-for-service,
//     https://api-docs.render.com/reference/list-custom-domains,
//     https://api-docs.render.com/reference/list-env-groups
//     (Bearer auth; list responses are arrays of {cursor, <item>}; limit 1..100)
//   - Instance types: https://render.com/pricing and https://render.com/docs/free (free web
//     services spin down when idle); cron jobs run in UTC: https://render.com/docs/cronjobs
//   - Default port 10000: https://render.com/docs/web-services#port-binding
package render

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// Kind is the Origin.Kind of every Render app.
const Kind = "render"

// DefaultPort is the PORT Render gives web services unless one is set.
const DefaultPort = 10000

// legacyPlans are the older instance type names, with memory (MB) and CPUs.
var legacyPlans = map[string][2]float64{
	"free": {512, 0.1}, "starter": {512, 0.5}, "starter_plus": {1024, 1}, "standard": {2048, 1},
	"standard_plus": {3072, 1.5}, "pro": {4096, 2}, "pro_plus": {8192, 4}, "pro_max": {16384, 4}, "pro_ultra": {32768, 8},
}

var planRe = regexp.MustCompile(`^([\d.]+)c-(\d+)(mb|g|gb)$`)

// Plan returns the memory (MB) and CPUs of a Render instance type. An empty plan is the
// default for new services (0.5c-512mb).
func Plan(p string) (memMB int, cpus float64, ok bool) {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" {
		return 512, 0.5, true
	}
	p = strings.TrimSuffix(p, "_legacy")
	if s, ok := legacyPlans[p]; ok {
		return int(s[0]), s[1], true
	}
	if m := planRe.FindStringSubmatch(p); m != nil {
		c, _ := strconv.ParseFloat(m[1], 64)
		n, _ := strconv.Atoi(m[2])
		if m[3] != "mb" {
			n *= 1024
		}
		return n, c, true
	}
	return 0, 0, false
}

// service is a Render service in a shape shared by the API and Blueprint readers.
type service struct {
	ID, Name string
	// Type is web, pserv, worker, cron or static.
	Type    string
	Runtime string // docker, image, node, python, ..., static
	Git     *model.GitSource
	RootDir string

	DockerfilePath, DockerContext, DockerCommand string
	BuildCommand, StartCommand, PreDeployCommand string
	InitialDeployHook                            string
	HealthCheckPath                              string
	Image                                        string // runtime image
	PublishPath                                  string // static sites

	Plan      string
	Instances int
	Scale     *model.Range
	Port      int
	Schedule  string

	Disk     *model.Volume
	Domains  []string
	Previews bool
	Env      []model.EnvVar
}

// app builds the canonical app from services (kept in order) and fills routes.
func buildApp(name, ref string, svcs []service) *model.App {
	app := &model.App{Name: name, Source: model.Origin{Kind: Kind, Ref: ref}, Extra: map[string]string{}}
	domains := map[string][]string{}
	for _, s := range svcs {
		app.Components = append(app.Components, s.components(app)...)
		for _, d := range s.Domains {
			if !hasDomain(app, d) {
				app.Domains = append(app.Domains, model.Domain{Name: d, Wildcard: strings.HasPrefix(d, "*.")})
			}
		}
		if len(s.Domains) > 0 {
			domains[s.Name] = s.Domains
		}
	}
	if len(app.Domains) > 0 {
		app.Domains[0].Primary = true
	}
	routeServices(app, domains)
	return app
}

func hasDomain(app *model.App, d string) bool {
	for _, x := range app.Domains {
		if x.Name == d {
			return true
		}
	}
	return false
}

// components maps one service: the service itself, plus a pre-deploy job when it has a
// preDeployCommand and a manual job for its initial deploy hook.
func (s service) components(app *model.App) []model.Component {
	c := model.Component{Name: s.Name, SizeSlug: s.Plan, Env: s.Env}
	switch s.Type {
	case "static":
		c.Kind = model.KindStaticSite
		c.OutputDir = s.PublishPath
		c.Build = model.Build{Git: s.Git, SourceDir: clean(s.RootDir), Command: strings.TrimSpace(s.BuildCommand)}
		return []model.Component{c}
	case "web", "pserv":
		c.Kind = model.KindService
		c.HTTPPort = s.Port
		if c.HTTPPort == 0 {
			c.HTTPPort = DefaultPort
		}
		if s.HealthCheckPath != "" && s.Type == "web" {
			c.HealthCheck = &model.HealthCheck{Path: s.HealthCheckPath}
		}
		if s.Type == "pserv" {
			c.Private = true
			app.Extra["private_services"] = appendList(app.Extra["private_services"], s.Name)
		}
		if strings.EqualFold(s.Plan, "free") && s.Type == "web" {
			app.Extra["free_plan"] = appendList(app.Extra["free_plan"], s.Name)
		}
	case "worker":
		c.Kind = model.KindWorker
	case "cron":
		c.Kind, c.Trigger, c.Schedule = model.KindJob, model.TriggerSchedule, s.Schedule
	default:
		app.Unmapped = append(app.Unmapped, "services."+s.Name+".type ("+s.Type+")")
		return nil
	}
	c.Build = s.build()
	c.Command = strings.TrimSpace(s.StartCommand)
	if s.Runtime == "docker" || s.Runtime == "image" {
		c.Command = strings.TrimSpace(s.DockerCommand)
	}
	if c.Kind != model.KindJob {
		c.Instances = s.Instances
		if c.Instances == 0 {
			c.Instances = 1
		}
		if s.Scale != nil {
			c.Autoscale = s.Scale
			if s.Instances == 0 && s.Scale.Min > 0 {
				c.Instances = s.Scale.Min
			}
		}
	}
	if mb, cpus, ok := Plan(s.Plan); ok {
		c.MemoryMB, c.CPUs = mb, cpus
	}
	if s.Disk != nil {
		// A Render disk belongs to one service (its pre-deploy command can't reach it): a name
		// another service's disk already has gets the service's name in front.
		v := *s.Disk
		for _, o := range app.Components {
			for _, ov := range o.Volumes {
				if ov.Name == v.Name {
					v.Name = s.Name + "-" + v.Name
				}
			}
		}
		c.Volumes = []model.Volume{v}
	}
	if s.Previews {
		app.Extra["previews"] = "1"
	}
	out := []model.Component{c}
	if cmd := strings.TrimSpace(s.PreDeployCommand); cmd != "" {
		out = append(out, model.Component{Name: s.Name + "-pre-deploy", Kind: model.KindJob, Trigger: model.TriggerPreDeploy,
			Command: cmd, Build: c.Build, Env: s.Env, MemoryMB: c.MemoryMB, SizeSlug: s.Plan})
	}
	if cmd := strings.TrimSpace(s.InitialDeployHook); cmd != "" {
		out = append(out, model.Component{Name: s.Name + "-initial-deploy", Kind: model.KindJob, Trigger: model.TriggerManual,
			Command: cmd, Build: c.Build, Env: s.Env})
		app.Extra["initial_deploy_hook"] = appendList(app.Extra["initial_deploy_hook"], s.Name+"-initial-deploy")
	}
	return out
}

func (s service) build() model.Build {
	switch s.Runtime {
	case "image":
		return model.Build{Image: ParseImage(s.Image)}
	case "docker":
		df := s.DockerfilePath
		if df == "" {
			df = "Dockerfile"
		}
		return model.Build{Git: s.Git, Dockerfile: path.Join(clean(s.RootDir), df), SourceDir: clean(path.Join(clean(s.RootDir), s.DockerContext))}
	}
	return model.Build{Git: s.Git, SourceDir: clean(s.RootDir), Buildpack: s.Runtime, Command: strings.TrimSpace(s.BuildCommand)}
}

func clean(p string) string {
	p = path.Clean("/" + strings.TrimSpace(p))
	return strings.TrimPrefix(p, "/")
}

// ParseImage reads an image URL such as docker.io/library/nginx:1.27 or ghcr.io/acme/api@sha256:...
func ParseImage(u string) *model.ImageRef {
	u = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(u), "https://"), "http://")
	ref := &model.ImageRef{}
	if at := strings.Index(u, "@"); at >= 0 {
		u, ref.Digest = u[:at], u[at+1:]
	}
	if i := strings.LastIndex(u, ":"); i > strings.LastIndex(u, "/") {
		u, ref.Tag = u[:i], u[i+1:]
	}
	first, rest, ok := strings.Cut(u, "/")
	if ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		ref.Registry, u = first, rest
	}
	ref.Repository = u
	switch {
	case ref.Registry == "ghcr.io":
		ref.RegistryKind = "GHCR"
	case ref.Registry == "" || ref.Registry == "docker.io":
		ref.RegistryKind = "DOCKER_HUB"
	}
	return ref
}

// routeServices gives HTTP components explicit routes when there's more than one, or a private
// service the edge must not catch: each component answers on its own custom domains, and the
// first one without custom domains takes every other host (the preview URL included).
// Components with only domain routes are moved ahead of the catch-all so their handlers win.
// Private services get no routes and are marked Private, so a runtime never makes one the
// default site of an app whose only HTTP services are private.
func routeServices(app *model.App, domains map[string][]string) {
	var http []*model.Component
	for i := range app.Components {
		c := &app.Components[i]
		if (c.Kind == model.KindService && !c.Private) || c.Kind == model.KindStaticSite {
			http = append(http, c)
		}
	}
	if len(http) == 0 || (len(http) == 1 && app.Extra["private_services"] == "") {
		return
	}
	catchAll := ""
	var unrouted []string
	for _, c := range http {
		for _, d := range domains[c.Name] {
			c.Routes = append(c.Routes, model.Route{Path: "/", Domain: d})
		}
		if len(domains[c.Name]) == 0 {
			if catchAll == "" {
				catchAll = c.Name
				c.Routes = append(c.Routes, model.Route{Path: "/"})
			} else {
				unrouted = append(unrouted, c.Name)
			}
		}
	}
	if catchAll == "" { // every HTTP component has domains: the first also takes the preview URL
		catchAll = http[0].Name
		http[0].Routes = []model.Route{{Path: "/"}} // its own domains included
	}
	if len(unrouted) > 0 {
		app.Extra["unrouted"] = strings.Join(unrouted, ",")
	}
	// Components with domain routes go ahead of the catch-all (Caddy tries handlers in order,
	// and the catch-all matches every host).
	var ahead, rest []model.Component
	for _, c := range app.Components {
		if c.Name != catchAll && len(c.Routes) > 0 {
			ahead = append(ahead, c)
		} else {
			rest = append(rest, c)
		}
	}
	for i, c := range rest {
		if c.Name == catchAll {
			app.Components = append(append(rest[:i:i], ahead...), rest[i:]...)
			return
		}
	}
}

func appendList(list, v string) string {
	if list == "" {
		return v
	}
	return list + "," + v
}
