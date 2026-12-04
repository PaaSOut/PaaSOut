package render

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/heroku"
	"gopkg.in/yaml.v3"
)

func init() {
	sources.Register(Blueprint{})
	sources.RegisterSpecFile("render.yaml")
	sources.RegisterSpecFile("render.yml")
}

// Blueprint reads a Render Blueprint (render.yaml): services, Postgres databases, Key Value
// instances and environment groups, with fromDatabase/fromService references turned into
// ${name.FIELD} bindings.
type Blueprint struct{}

func (Blueprint) Info() sources.Info {
	return sources.Info{
		Kind:  Kind,
		Name:  "render-blueprint",
		Title: "Render Blueprint (render.yaml)",
		Refs:  []string{"render.yaml", "path/to/repo (finds render.yaml)"},
		Secrets: "A Blueprint holds no secret values (sync: false and generateValue variables are set on Render): " +
			"supply them with --env-file, or analyze render:<service-id> to read env vars from Render at apply.",
	}
}

var blueprintTypeRe = regexp.MustCompile(`(?m)^\s*-?\s*type:\s*["']?(web|pserv|worker|cron|keyvalue|redis)["']?\s*$`)

// Match accepts render.yaml/render.yml, another YAML file shaped like a Blueprint, or a
// Procfile/app.json/heroku.yml (what a repo directory may resolve to) with a render.yaml next
// to it.
func (Blueprint) Match(ref string) bool {
	st, err := os.Stat(ref)
	if err != nil || st.IsDir() {
		return false
	}
	base := strings.ToLower(filepath.Base(ref))
	switch base {
	case "render.yaml", "render.yml":
		return true
	case "procfile", "app.json", "heroku.yml":
		return siblingBlueprint(ref) != ""
	}
	if ext := filepath.Ext(base); ext != ".yaml" && ext != ".yml" {
		return false
	}
	data, err := os.ReadFile(ref)
	return err == nil && strings.Contains(string(data), "services:") && blueprintTypeRe.Match(data)
}

func siblingBlueprint(ref string) string {
	for _, n := range []string{"render.yaml", "render.yml"} {
		p := filepath.Join(filepath.Dir(ref), n)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

type bpFile struct {
	bpGroup         `yaml:",inline"`
	Previews        *struct{ Generation string } `yaml:"previews"`
	PreviewsEnabled bool                         `yaml:"previewsEnabled"`
	Projects        []struct {
		Name         string    `yaml:"name"`
		Environments []bpGroup `yaml:"environments"`
	} `yaml:"projects"`
	Ungrouped *bpGroup `yaml:"ungrouped"`
}

// bpGroup is anything that holds resources: the file root, a project environment, ungrouped.
type bpGroup struct {
	Services     []yaml.Node  `yaml:"services"`
	Databases    []bpDatabase `yaml:"databases"`
	EnvVarGroups []struct {
		Name    string  `yaml:"name"`
		EnvVars []bpEnv `yaml:"envVars"`
	} `yaml:"envVarGroups"`
}

type bpService struct {
	Type              string `yaml:"type"`
	Name              string `yaml:"name"`
	Runtime           string `yaml:"runtime"`
	Env               string `yaml:"env"` // deprecated runtime
	Repo              string `yaml:"repo"`
	Branch            string `yaml:"branch"`
	RootDir           string `yaml:"rootDir"`
	DockerfilePath    string `yaml:"dockerfilePath"`
	DockerContext     string `yaml:"dockerContext"`
	DockerCommand     string `yaml:"dockerCommand"`
	BuildCommand      string `yaml:"buildCommand"`
	StartCommand      string `yaml:"startCommand"`
	PreDeployCommand  string `yaml:"preDeployCommand"`
	InitialDeployHook string `yaml:"initialDeployHook"`
	AfterFirstDeploy  string `yaml:"afterFirstDeployCommand"`
	HealthCheckPath   string `yaml:"healthCheckPath"`
	Plan              string `yaml:"plan"`
	NumInstances      int    `yaml:"numInstances"`
	Scaling           *struct {
		MinInstances int `yaml:"minInstances"`
		MaxInstances int `yaml:"maxInstances"`
	} `yaml:"scaling"`
	Region   string `yaml:"region"`
	Schedule string `yaml:"schedule"`
	Disk     *struct {
		Name      string `yaml:"name"`
		MountPath string `yaml:"mountPath"`
		SizeGB    int    `yaml:"sizeGB"`
	} `yaml:"disk"`
	Domains []string `yaml:"domains"`
	Image   *struct {
		URL string `yaml:"url"`
	} `yaml:"image"`
	StaticPublishPath string `yaml:"staticPublishPath"`
	AutoDeploy        *bool  `yaml:"autoDeploy"`
	AutoDeployTrigger string `yaml:"autoDeployTrigger"`
	Previews          *struct {
		Generation string `yaml:"generation"`
	} `yaml:"previews"`
	PullRequestPreviewsEnabled bool    `yaml:"pullRequestPreviewsEnabled"`
	EnvVars                    []bpEnv `yaml:"envVars"`
}

// bpKnown are service keys PaaSOut reads or deliberately ignores (build filters, shutdown
// delays and the like change nothing on a server).
var bpKnown = map[string]bool{
	"type": true, "name": true, "runtime": true, "env": true, "repo": true, "branch": true, "rootDir": true,
	"dockerfilePath": true, "dockerContext": true, "dockerCommand": true, "buildCommand": true, "startCommand": true,
	"preDeployCommand": true, "initialDeployHook": true, "afterFirstDeployCommand": true, "healthCheckPath": true,
	"plan": true, "numInstances": true, "scaling": true, "region": true, "schedule": true, "disk": true, "domains": true,
	"image": true, "staticPublishPath": true, "autoDeploy": true, "autoDeployTrigger": true, "previews": true,
	"pullRequestPreviewsEnabled": true, "envVars": true, "buildFilter": true, "maxShutdownDelaySeconds": true,
	"previewPlan": true, "renderSubdomainPolicy": true, "ipAllowList": true, "maxmemoryPolicy": true,
	"persistenceMode": true, "registryCredential": true,
}

type bpEnv struct {
	Key           string `yaml:"key"`
	Value         string `yaml:"value"`
	GenerateValue bool   `yaml:"generateValue"`
	Sync          *bool  `yaml:"sync"`
	FromDatabase  *struct {
		Name     string `yaml:"name"`
		Property string `yaml:"property"`
	} `yaml:"fromDatabase"`
	FromService *struct {
		Name      string `yaml:"name"`
		Type      string `yaml:"type"`
		Property  string `yaml:"property"`
		EnvVarKey string `yaml:"envVarKey"`
	} `yaml:"fromService"`
	FromGroup string `yaml:"fromGroup"`
}

type bpDatabase struct {
	Name                 string    `yaml:"name"`
	DatabaseName         string    `yaml:"databaseName"`
	User                 string    `yaml:"user"`
	Plan                 string    `yaml:"plan"`
	PostgresMajorVersion string    `yaml:"postgresMajorVersion"`
	Region               string    `yaml:"region"`
	IPAllowList          yaml.Node `yaml:"ipAllowList"`
	ReadReplicas         []any     `yaml:"readReplicas"`
	HighAvailability     any       `yaml:"highAvailability"`
}

func (Blueprint) Load(_ context.Context, ref string) (*model.App, error) {
	if b := strings.ToLower(filepath.Base(ref)); b == "procfile" || b == "app.json" || b == "heroku.yml" {
		ref = siblingBlueprint(ref)
	}
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	return ParseBlueprint(data, ref)
}

// ParseBlueprint reads a render.yaml. ref is its path: the repo's git remote is read from
// its directory and is every service's default repo.
func ParseBlueprint(data []byte, ref string) (*model.App, error) {
	var f bpFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("not a valid Render Blueprint: %w", err)
	}
	groups := []bpGroup{f.bpGroup}
	for _, p := range f.Projects {
		groups = append(groups, p.Environments...)
	}
	if f.Ungrouped != nil {
		groups = append(groups, *f.Ungrouped)
	}
	var unmapped []string
	var svcs []bpService
	envGroups := map[string][]bpEnv{}
	var dbs []bpDatabase
	for _, g := range groups {
		for _, n := range g.Services {
			var s bpService
			if err := n.Decode(&s); err != nil {
				return nil, fmt.Errorf("render.yaml: %w", err)
			}
			var raw map[string]any
			_ = n.Decode(&raw)
			for k := range raw {
				if !bpKnown[k] {
					unmapped = append(unmapped, "services."+s.Name+"."+k)
				}
			}
			svcs = append(svcs, s)
		}
		dbs = append(dbs, g.Databases...)
		for _, eg := range g.EnvVarGroups {
			envGroups[eg.Name] = eg.EnvVars
		}
	}
	if len(svcs) == 0 && len(dbs) == 0 {
		return nil, fmt.Errorf("not a Render Blueprint: no services or databases")
	}

	dir := filepath.Dir(ref)
	abs, _ := filepath.Abs(dir)
	_, remote, branch := heroku.ReadGit(dir)
	defaultGit := heroku.GitSource(remote, branch)

	byName := map[string]bpService{}
	for _, s := range svcs {
		byName[s.Name] = s
	}
	dbNames := map[string]bool{}
	for _, d := range dbs {
		dbNames[d.Name] = true
	}
	var keyvalue []model.Database
	for _, s := range svcs {
		if s.Type == "keyvalue" || s.Type == "redis" {
			eng := model.EngineValkey // Render Key Value runs Valkey
			if s.Type == "redis" {
				eng = model.EngineRedis
			}
			keyvalue = append(keyvalue, model.Database{Name: s.Name, Engine: eng})
			dbNames[s.Name] = true
		}
	}

	needsRepo := false
	var services []service
	for _, s := range svcs {
		if s.Type == "keyvalue" || s.Type == "redis" {
			continue
		}
		rt := s.Runtime
		if rt == "" {
			rt = s.Env
		}
		typ := s.Type
		if rt == "static" {
			typ = "static"
		}
		sv := service{Name: s.Name, Type: typ, Runtime: rt, RootDir: s.RootDir,
			DockerfilePath: s.DockerfilePath, DockerContext: s.DockerContext, DockerCommand: s.DockerCommand,
			BuildCommand: s.BuildCommand, StartCommand: s.StartCommand, PreDeployCommand: s.PreDeployCommand,
			InitialDeployHook: firstNonEmpty(s.InitialDeployHook, s.AfterFirstDeploy), HealthCheckPath: s.HealthCheckPath,
			PublishPath: s.StaticPublishPath, Plan: s.Plan, Instances: s.NumInstances, Schedule: s.Schedule, Domains: s.Domains,
			Previews: s.PullRequestPreviewsEnabled || (s.Previews != nil && s.Previews.Generation != "" && s.Previews.Generation != "off")}
		if s.Image != nil {
			sv.Image = s.Image.URL
		}
		if s.Scaling != nil {
			sv.Scale = &model.Range{Min: s.Scaling.MinInstances, Max: s.Scaling.MaxInstances}
		}
		if s.Disk != nil {
			size := s.Disk.SizeGB
			if size == 0 {
				size = 10
			}
			sv.Disk = &model.Volume{Name: s.Disk.Name, Path: s.Disk.MountPath, SizeGB: size}
		}
		if rt != "image" {
			switch {
			case s.Repo != "":
				sv.Git = heroku.GitSource(s.Repo, s.Branch)
			case defaultGit != nil:
				g := *defaultGit
				if s.Branch != "" {
					g.Branch = s.Branch
				}
				sv.Git = &g
			}
			if sv.Git == nil {
				sv.Git = &model.GitSource{Provider: "git", Repo: "(unknown)", Branch: firstNonEmpty(s.Branch, "main")}
				needsRepo = true
			}
			sv.Git.DeployOnPush = s.AutoDeployTrigger != "off" && (s.AutoDeploy == nil || *s.AutoDeploy)
		}
		sv.Env = blueprintEnv(s.EnvVars, envGroups, byName, dbNames)
		for _, e := range sv.Env {
			if e.Key == "PORT" && !e.Secret {
				sv.Port, _ = strconv.Atoi(e.Value)
			}
		}
		services = append(services, sv)
	}
	if len(services) == 0 {
		return nil, fmt.Errorf("render.yaml has no web services, workers, cron jobs or static sites to move")
	}

	app := buildApp(filepath.Base(abs), ref, services)
	if needsRepo {
		app.Extra["needs_repo"] = "1"
	}
	for _, s := range svcs {
		if s.Region != "" {
			app.Region = s.Region
			break
		}
	}
	for _, d := range dbs {
		app.Databases = append(app.Databases, model.Database{Name: d.Name, Engine: model.EnginePostgres, Version: d.PostgresMajorVersion,
			Managed: true, ClusterName: d.Name, DBName: d.DatabaseName, DBUser: d.User})
		app.Extra["render_postgres"] = appendList(app.Extra["render_postgres"], d.Name)
		if d.IPAllowList.Kind == yaml.SequenceNode && len(d.IPAllowList.Content) == 0 {
			app.Extra["render_postgres_private"] = appendList(app.Extra["render_postgres_private"], d.Name)
		}
		if len(d.ReadReplicas) > 0 {
			unmapped = append(unmapped, "databases."+d.Name+".readReplicas")
		}
		if d.HighAvailability != nil {
			unmapped = append(unmapped, "databases."+d.Name+".highAvailability")
		}
	}
	app.Databases = append(app.Databases, keyvalue...)
	for _, kv := range keyvalue {
		app.Extra["keyvalue"] = appendList(app.Extra["keyvalue"], kv.Name)
		// A Key Value instance persists (paid plans) and may hold real data, which isn't copied.
		app.Extra["databases_with_data"] = appendList(app.Extra["databases_with_data"], kv.Name)
	}
	if f.PreviewsEnabled || (f.Previews != nil && f.Previews.Generation != "" && f.Previews.Generation != "off") {
		app.Extra["previews"] = "1"
	}
	sort.Strings(unmapped)
	app.Unmapped = append(app.Unmapped, unmapped...)
	return app, nil
}

var dbProps = map[string]string{"connectionString": "DATABASE_URL", "host": "HOSTNAME", "port": "PORT",
	"user": "USERNAME", "password": "PASSWORD", "database": "DATABASE"}

var kvProps = map[string]string{"connectionString": "REDIS_URL", "host": "HOSTNAME", "port": "PORT"}

// blueprintEnv translates a service's envVars. Values Render keeps (generateValue, sync: false)
// are secrets; references to databases and services become ${name.FIELD} bindings.
func blueprintEnv(in []bpEnv, groups map[string][]bpEnv, svcs map[string]bpService, dbs map[string]bool) []model.EnvVar {
	var out []model.EnvVar
	idx := map[string]int{}
	add := func(e model.EnvVar) {
		if i, ok := idx[e.Key]; ok {
			out[i] = e
			return
		}
		idx[e.Key] = len(out)
		out = append(out, e)
	}
	bind := func(key, v string) {
		add(model.EnvVar{Key: key, Value: v, Scope: model.ScopeRuntime, Bindings: bindingsIn(v)})
	}
	for _, e := range in {
		switch {
		case e.FromGroup != "":
			for _, g := range groups[e.FromGroup] {
				if g.Key == "" {
					continue
				}
				add(plainOrSecret(g))
			}
		case e.Key == "":
		case e.FromDatabase != nil:
			if f, ok := dbProps[e.FromDatabase.Property]; ok && dbs[e.FromDatabase.Name] {
				bind(e.Key, "${"+e.FromDatabase.Name+"."+f+"}")
			} else {
				add(model.EnvVar{Key: e.Key, Secret: true, Scope: model.ScopeRuntime})
			}
		case e.FromService != nil:
			fs := e.FromService
			target, known := svcs[fs.Name]
			switch {
			case fs.Type == "keyvalue" || fs.Type == "redis":
				if f, ok := kvProps[fs.Property]; ok && dbs[fs.Name] {
					bind(e.Key, "${"+fs.Name+"."+f+"}")
				} else {
					add(model.EnvVar{Key: e.Key, Secret: true, Scope: model.ScopeRuntime})
				}
			case fs.EnvVarKey != "" && known:
				found := false
				for _, te := range target.EnvVars {
					if te.Key == fs.EnvVarKey && te.FromService == nil && te.FromDatabase == nil {
						v := plainOrSecret(te)
						v.Key = e.Key
						add(v)
						found = true
					}
				}
				if !found {
					add(model.EnvVar{Key: e.Key, Secret: true, Scope: model.ScopeRuntime})
				}
			case known && fs.Property == "host":
				bind(e.Key, "${"+fs.Name+".PRIVATE_DOMAIN}")
			case known && fs.Property == "port":
				add(model.EnvVar{Key: e.Key, Value: strconv.Itoa(servicePort(target)), Scope: model.ScopeRuntime})
			case known && fs.Property == "hostport":
				bind(e.Key, "${"+fs.Name+".PRIVATE_DOMAIN}:"+strconv.Itoa(servicePort(target)))
			default:
				add(model.EnvVar{Key: e.Key, Secret: true, Scope: model.ScopeRuntime})
			}
		default:
			add(plainOrSecret(e))
		}
	}
	return out
}

func plainOrSecret(e bpEnv) model.EnvVar {
	if e.GenerateValue || (e.Sync != nil && !*e.Sync) {
		return model.EnvVar{Key: e.Key, Secret: true, Scope: model.ScopeBoth}
	}
	return model.EnvVar{Key: e.Key, Value: e.Value, Scope: model.ScopeBoth}
}

func servicePort(s bpService) int {
	for _, e := range s.EnvVars {
		if e.Key == "PORT" && e.Value != "" {
			if p, err := strconv.Atoi(e.Value); err == nil {
				return p
			}
		}
	}
	return DefaultPort
}

var bindingRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)

func bindingsIn(v string) []string {
	var out []string
	for _, m := range bindingRe.FindAllStringSubmatch(v, -1) {
		out = append(out, m[1])
	}
	return out
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
