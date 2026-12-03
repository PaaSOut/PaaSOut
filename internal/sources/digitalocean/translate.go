package digitalocean

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"gopkg.in/yaml.v3"
)

// Kind is this source's Origin.Kind.
const Kind = "digitalocean-app-platform"

// ParseSpec reads an App Platform spec (YAML or JSON) into the canonical model.
func ParseSpec(data []byte, ref string) (*model.App, error) {
	var spec Spec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("not a valid App Platform spec: %w", err)
	}
	if spec.Name == "" && len(spec.Services)+len(spec.Workers)+len(spec.Jobs)+len(spec.StaticSites) == 0 {
		return nil, fmt.Errorf("not an App Platform spec: no name and no components")
	}
	var raw map[string]any
	_ = yaml.Unmarshal(data, &raw)
	app := Translate(&spec, ref)
	app.Unmapped = append(app.Unmapped, unknownKeys(raw, reflect.TypeOf(Spec{}), "")...)
	sort.Strings(app.Unmapped)
	return app, nil
}

// Translate maps a parsed spec to the canonical model.
func Translate(s *Spec, ref string) *model.App {
	app := &model.App{
		Name:   s.Name,
		Source: model.Origin{Kind: Kind, Ref: ref},
		Region: s.Region,
		Env:    envs(s.Envs),
		Extra:  map[string]string{},
	}
	for _, c := range s.Services {
		app.Components = append(app.Components, component(c, model.KindService))
	}
	for _, c := range s.Workers {
		app.Components = append(app.Components, component(c, model.KindWorker))
	}
	for _, c := range s.Jobs {
		app.Components = append(app.Components, component(c, model.KindJob))
	}
	for _, c := range s.StaticSites {
		app.Components = append(app.Components, component(c, model.KindStaticSite))
	}
	for _, d := range s.Databases {
		app.Databases = append(app.Databases, model.Database{
			Name:        d.Name,
			Engine:      engine(d.Engine),
			Version:     d.Version,
			Managed:     d.Production || d.ClusterName != "",
			ClusterName: d.ClusterName,
			DBName:      d.DBName,
			DBUser:      d.DBUser,
		})
	}
	for _, d := range s.Domains {
		if d.Type == "DEFAULT" {
			// The ondigitalocean.app hostname: nothing to move, but where a component left on
			// App Platform (--keep) still answers.
			app.Extra["platform_url"] = "https://" + d.Domain
			continue
		}
		app.Domains = append(app.Domains, model.Domain{
			Name: d.Domain, Primary: d.Type == "PRIMARY", Wildcard: d.Wildcard, Zone: d.Zone,
		})
	}
	if s.Ingress != nil {
		applyIngress(app, s.Ingress)
	}
	if s.VPC != nil {
		app.Extra["vpc"] = s.VPC.ID
		if s.VPC.ID == "" {
			app.Extra["vpc"] = "set"
		}
	}
	if len(s.Functions) > 0 {
		app.Extra["functions"] = strconv.Itoa(len(s.Functions))
	}
	if len(s.Alerts) > 0 {
		app.Extra["alerts"] = strconv.Itoa(len(s.Alerts))
	}
	if len(s.Egress) > 0 {
		app.Extra["egress"] = fmt.Sprint(s.Egress["type"])
	}
	if s.Maintenance != nil {
		app.Extra["maintenance"] = "set"
	}
	for _, c := range append(append(append(append([]Component{}, s.Services...), s.Workers...), s.Jobs...), s.StaticSites...) {
		if len(c.LogDestinations) > 0 {
			app.Extra["log_destinations"] = "set"
		}
		if len(c.Alerts) > 0 {
			app.Extra["alerts"] = "set"
		}
		if len(c.CORS) > 0 {
			app.Extra["cors"] = "set"
		}
		if c.LivenessHealthCheck != nil {
			app.Extra["liveness_health_check"] = "set"
		}
	}
	return app
}

func component(c Component, kind model.Kind) model.Component {
	out := model.Component{
		Name:      c.Name,
		Kind:      kind,
		Command:   strings.TrimSpace(c.RunCommand),
		Env:       envs(c.Envs),
		HTTPPort:  c.HTTPPort,
		SizeSlug:  c.InstanceSizeSlug,
		Instances: c.InstanceCount,
		OutputDir: c.OutputDir, IndexDocument: c.IndexDocument,
		ErrorDocument: c.ErrorDocument, CatchAll: c.CatchallDocument,
	}
	out.Build = model.Build{
		SourceDir:  strings.TrimPrefix(c.SourceDir, "/"),
		Dockerfile: c.DockerfilePath,
		Buildpack:  c.EnvironmentSlug,
		Command:    strings.TrimSpace(c.BuildCommand),
	}
	switch {
	case c.GitHub != nil:
		out.Build.Git = &model.GitSource{Provider: "github", Repo: c.GitHub.Repo, URL: "https://github.com/" + c.GitHub.Repo + ".git", Branch: c.GitHub.Branch, DeployOnPush: c.GitHub.DeployOnPush}
	case c.GitLab != nil:
		out.Build.Git = &model.GitSource{Provider: "gitlab", Repo: c.GitLab.Repo, URL: "https://gitlab.com/" + c.GitLab.Repo + ".git", Branch: c.GitLab.Branch, DeployOnPush: c.GitLab.DeployOnPush}
	case c.Bitbucket != nil:
		out.Build.Git = &model.GitSource{Provider: "bitbucket", Repo: c.Bitbucket.Repo, URL: "https://bitbucket.org/" + c.Bitbucket.Repo + ".git", Branch: c.Bitbucket.Branch, DeployOnPush: c.Bitbucket.DeployOnPush}
	case c.Git != nil:
		out.Build.Git = &model.GitSource{Provider: "git", Repo: c.Git.RepoCloneURL, URL: c.Git.RepoCloneURL, Branch: c.Git.Branch}
	case c.Image != nil:
		out.Build.Image = image(c.Image)
	}
	if out.Build.Git != nil && out.Build.Git.Branch == "" {
		out.Build.Git.Branch = "main"
	}
	if mem, cpus, ok := Size(c.InstanceSizeSlug); ok {
		out.MemoryMB, out.CPUs = mem, cpus
	}
	if c.Autoscaling != nil {
		out.Autoscale = &model.Range{Min: c.Autoscaling.MinInstanceCount, Max: c.Autoscaling.MaxInstanceCount}
		if out.Instances == 0 {
			out.Instances = c.Autoscaling.MinInstanceCount
		}
	}
	if out.Instances == 0 && kind != model.KindJob {
		out.Instances = 1
	}
	if kind == model.KindService || kind == model.KindStaticSite {
		if out.HTTPPort == 0 && kind == model.KindService {
			out.HTTPPort = 8080 // App Platform's default
		}
		for _, r := range c.Routes {
			out.Routes = append(out.Routes, model.Route{Path: r.Path, PreservePathPrefix: r.PreservePathPrefix})
		}
	}
	if hc := c.HealthCheck; hc != nil {
		out.HealthCheck = &model.HealthCheck{
			Path: hc.HTTPPath, Port: hc.Port, InitialDelaySeconds: hc.InitialDelaySeconds,
			PeriodSeconds: hc.PeriodSeconds, TimeoutSeconds: hc.TimeoutSeconds, FailureThreshold: hc.FailureThreshold,
		}
	}
	if kind == model.KindJob {
		switch strings.ToUpper(c.Kind) {
		case "PRE_DEPLOY":
			out.Trigger = model.TriggerPreDeploy
		case "POST_DEPLOY":
			out.Trigger = model.TriggerPostDeploy
		case "FAILED_DEPLOY":
			out.Trigger = model.TriggerFailedDeploy
		case "SCHEDULED":
			out.Trigger = model.TriggerSchedule
		default: // UNSPECIFIED defaults to POST_DEPLOY on App Platform
			out.Trigger = model.TriggerPostDeploy
		}
		if c.Schedule != nil && c.Schedule.Cron != "" {
			out.Trigger = model.TriggerSchedule
			out.Schedule = c.Schedule.Cron
			out.TimeZone = c.Schedule.TimeZone
		}
	}
	return out
}

func image(i *Image) *model.ImageRef {
	ref := &model.ImageRef{Repository: i.Repository, Tag: i.Tag, Digest: i.Digest, RegistryKind: i.RegistryType}
	switch strings.ToUpper(i.RegistryType) {
	case "DOCR":
		ref.Registry = "registry.digitalocean.com"
		if i.Registry != "" {
			ref.Registry += "/" + i.Registry
		}
	case "GHCR":
		ref.Registry = "ghcr.io"
		if i.Registry != "" {
			ref.Registry += "/" + i.Registry
		}
	default: // DOCKER_HUB
		if i.Registry != "" {
			ref.Registry = "docker.io/" + i.Registry
		}
	}
	return ref
}

var bindingRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)

// Bindings returns the ${...} references in a value.
func Bindings(v string) []string {
	var out []string
	for _, m := range bindingRe.FindAllStringSubmatch(v, -1) {
		out = append(out, m[1])
	}
	return out
}

func envs(in []EnvVar) []model.EnvVar {
	var out []model.EnvVar
	for _, e := range in {
		v := model.EnvVar{Key: e.Key, Secret: strings.EqualFold(e.Type, "SECRET")}
		switch strings.ToUpper(e.Scope) {
		case "BUILD_TIME":
			v.Scope = model.ScopeBuild
		case "RUN_TIME":
			v.Scope = model.ScopeRuntime
		default: // RUN_AND_BUILD_TIME, App Platform's default when unset
			v.Scope = model.ScopeBoth
		}
		if !v.Secret {
			v.Value = e.Value
			v.Bindings = Bindings(e.Value)
		}
		// A secret's value is never kept: from the API it's an encrypted EV[...] blob anyway.
		out = append(out, v)
	}
	return out
}

func engine(e string) model.Engine {
	switch strings.ToUpper(e) {
	case "PG":
		return model.EnginePostgres
	case "MYSQL":
		return model.EngineMySQL
	case "REDIS":
		return model.EngineRedis
	case "VALKEY":
		return model.EngineValkey
	case "MONGODB":
		return model.EngineMongo
	}
	return model.EngineOther
}

// applyIngress turns ingress rules into component routes (domain-specific when the rule
// matches an authority).
func applyIngress(app *model.App, in *Ingress) {
	for _, r := range in.Rules {
		if r.Component == nil || r.Component.Name == "" {
			if r.Redirect != nil {
				app.Unmapped = append(app.Unmapped, "ingress.rules[].redirect")
			}
			continue
		}
		c := app.Component(r.Component.Name)
		if c == nil {
			continue
		}
		route := model.Route{Path: "/", PreservePathPrefix: r.Component.PreservePathPrefix}
		if r.Match != nil && r.Match.Path != nil && r.Match.Path.Prefix != "" {
			route.Path = r.Match.Path.Prefix
		}
		if r.Match != nil && r.Match.Authority != nil {
			route.Domain = r.Match.Authority.Exact
		}
		if r.Component.Rewrite != "" {
			app.Unmapped = append(app.Unmapped, "ingress.rules[].component.rewrite")
		}
		if r.CORS != nil {
			app.Extra["cors"] = "set"
		}
		c.Routes = append(c.Routes, route)
	}
}

var sizeRe = regexp.MustCompile(`^apps-[sd]-(\d+)vcpu-([\d.]+)gb`)

var legacySizes = map[string][2]float64{
	"basic-xxs": {512, 1}, "basic-xs": {1024, 1}, "basic-s": {2048, 1}, "basic-m": {4096, 2},
	"professional-xs": {1024, 1}, "professional-s": {2048, 1}, "professional-m": {4096, 2},
	"professional-1l": {4096, 1}, "professional-l": {8192, 4}, "professional-xl": {16384, 8},
}

// Size returns the memory (MB) and vCPUs of an App Platform instance size slug.
func Size(slug string) (memMB int, cpus float64, ok bool) {
	if m := sizeRe.FindStringSubmatch(slug); m != nil {
		c, _ := strconv.ParseFloat(m[1], 64)
		g, _ := strconv.ParseFloat(m[2], 64)
		return int(g * 1024), c, true
	}
	if s, ok := legacySizes[slug]; ok {
		return int(s[0]), s[1], true
	}
	if slug == "" {
		return 512, 1, true // App Platform's default size
	}
	return 0, 0, false
}

// unknownKeys lists keys present in raw that the typed struct t doesn't declare.
func unknownKeys(raw map[string]any, t reflect.Type, prefix string) []string {
	known := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if name != "" {
			known[name] = f.Type
		}
	}
	var out []string
	for k, v := range raw {
		ft, ok := known[k]
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if !ok {
			out = append(out, path)
			continue
		}
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		if ft.Kind() != reflect.Struct {
			continue
		}
		switch vv := v.(type) {
		case map[string]any:
			out = append(out, unknownKeys(vv, ft, path)...)
		case []any:
			for _, item := range vv {
				if m, ok := item.(map[string]any); ok {
					out = append(out, unknownKeys(m, ft, path+"[]")...)
				}
			}
		}
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
