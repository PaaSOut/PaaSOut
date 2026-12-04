package railway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

func init() {
	sources.Register(configFile{})
	sources.RegisterSpecFile("railway.json")
	sources.RegisterSpecFile("railway.toml")
}

// Config is railway.json / railway.toml (config as code).
type Config struct {
	Build        *BuildConfig              `json:"build" toml:"build"`
	Deploy       *DeployConfig             `json:"deploy" toml:"deploy"`
	Environments map[string]EnvironmentCfg `json:"environments" toml:"environments"`
}

// EnvironmentCfg overrides the base config in one environment.
type EnvironmentCfg struct {
	Build  *BuildConfig  `json:"build" toml:"build"`
	Deploy *DeployConfig `json:"deploy" toml:"deploy"`
}

// BuildConfig is the build section.
type BuildConfig struct {
	Builder        string   `json:"builder" toml:"builder"` // RAILPACK (default), DOCKERFILE, NIXPACKS (older)
	DockerfilePath string   `json:"dockerfilePath" toml:"dockerfilePath"`
	BuildCommand   string   `json:"buildCommand" toml:"buildCommand"`
	WatchPatterns  []string `json:"watchPatterns" toml:"watchPatterns"`
}

// DeployConfig is the deploy section.
type DeployConfig struct {
	StartCommand       string                    `json:"startCommand" toml:"startCommand"`
	PreDeployCommand   any                       `json:"preDeployCommand" toml:"preDeployCommand"` // a list (documented) or a string
	HealthcheckPath    string                    `json:"healthcheckPath" toml:"healthcheckPath"`
	HealthcheckTimeout int                       `json:"healthcheckTimeout" toml:"healthcheckTimeout"`
	CronSchedule       string                    `json:"cronSchedule" toml:"cronSchedule"`
	NumReplicas        int                       `json:"numReplicas" toml:"numReplicas"`
	MultiRegionConfig  map[string]map[string]any `json:"multiRegionConfig" toml:"multiRegionConfig"`
	SleepApplication   bool                      `json:"sleepApplication" toml:"sleepApplication"`
	RestartPolicyType  string                    `json:"restartPolicyType" toml:"restartPolicyType"`
}

// configFile reads railway.json or railway.toml in a repo.
type configFile struct{}

func (configFile) Info() sources.Info {
	return sources.Info{
		Kind:    Kind,
		Name:    "railway-config",
		Title:   "Railway (railway.json / railway.toml in a repo)",
		Refs:    []string{"railway.json", "railway.toml", "path/to/repo (finds railway.json or railway.toml)"},
		Secrets: "Config files hold build and deploy settings only: variables, databases and domains live in the project. Analyze railway:<project-id> to read them, or supply values with --env-file.",
	}
}

func (configFile) Match(ref string) bool {
	b := filepath.Base(ref)
	return b == "railway.json" || b == "railway.toml"
}

func (configFile) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	repo, _ := gitinfo.Find(filepath.Dir(ref))
	return ParseConfig(data, ref, repo)
}

// ParseConfig reads a railway.json or railway.toml. The production environment's overrides
// apply, as they do on Railway's production deploys.
func ParseConfig(data []byte, ref string, repo *gitinfo.Repo) (*model.App, error) {
	var cfg Config
	if strings.HasSuffix(ref, ".toml") {
		if _, err := toml.Decode(string(data), &cfg); err != nil {
			return nil, fmt.Errorf("not a valid railway.toml: %w", err)
		}
	} else if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("not a valid railway.json: %w", err)
	}
	if cfg.Build == nil && cfg.Deploy == nil {
		return nil, fmt.Errorf("%s has neither a build nor a deploy section", ref)
	}
	build, deploy := cfg.Build, cfg.Deploy
	if build == nil {
		build = &BuildConfig{}
	}
	if deploy == nil {
		deploy = &DeployConfig{}
	}
	if prod, ok := cfg.Environments["production"]; ok {
		merge(build, prod.Build)
		merge(deploy, prod.Deploy)
	}
	dir := filepath.Dir(ref)
	abs, _ := filepath.Abs(dir)
	app := &model.App{Name: bindName(filepath.Base(abs)), Source: model.Origin{Kind: Kind, Ref: ref}, Extra: map[string]string{"railway_config_file": "set"}}
	if repo == nil || repo.Source == nil {
		return nil, fmt.Errorf("%s isn't in a git repository with an origin remote: push the repo somewhere the server can clone it from", dir)
	}
	git := *repo.Source
	git.DeployOnPushUnknown = true // railway.json doesn't say whether the service deploys on push
	c := model.Component{Name: "web", Kind: model.KindService, HTTPPort: 8080, Instances: 1, Command: strings.TrimSpace(deploy.StartCommand)}
	c.Build = model.Build{Git: &git, SourceDir: repo.Rel(dir), Command: strings.TrimSpace(build.BuildCommand)}
	switch strings.ToUpper(build.Builder) {
	case "DOCKERFILE":
		df := build.DockerfilePath
		if df == "" {
			df = "Dockerfile"
		}
		c.Build.Dockerfile = path.Join(c.Build.SourceDir, filepath.ToSlash(df))
	default:
		b := strings.ToUpper(build.Builder)
		if b == "" {
			b = "RAILPACK"
		}
		// Railway uses a Dockerfile at the root when it finds one, whatever the builder says.
		if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil && build.Builder == "" {
			c.Build.Dockerfile = path.Join(c.Build.SourceDir, "Dockerfile")
		} else {
			app.Extra["railway_builder"] = b
		}
	}
	if deploy.HealthcheckPath != "" {
		c.HealthCheck = &model.HealthCheck{Path: deploy.HealthcheckPath}
	}
	if deploy.NumReplicas > 0 {
		c.Instances = deploy.NumReplicas
	}
	if len(deploy.MultiRegionConfig) > 0 {
		total, regions := 0, []string{}
		for _, r := range sortedKeys(deploy.MultiRegionConfig) {
			regions = append(regions, r)
			if n, ok := deploy.MultiRegionConfig[r]["numReplicas"].(float64); ok {
				total += int(n)
			} else if n, ok := deploy.MultiRegionConfig[r]["numReplicas"].(int64); ok {
				total += int(n)
			}
		}
		app.Region = regions[0]
		if len(regions) > 1 {
			app.Extra["regions"] = strings.Join(regions, ",")
		}
		if total > 0 {
			c.Instances = total
		}
	}
	if deploy.CronSchedule != "" {
		c.Kind, c.Trigger, c.Schedule, c.HTTPPort, c.Instances, c.HealthCheck = model.KindJob, model.TriggerSchedule, deploy.CronSchedule, 0, 0, nil
		c.Name = "cron"
	}
	if deploy.SleepApplication {
		app.Extra["app_sleeping"] = c.Name
	}
	app.Components = append(app.Components, c)
	if cmd := preDeploy(deploy.PreDeployCommand); cmd != "" {
		app.Components = append(app.Components, model.Component{Name: c.Name + "-pre-deploy", Kind: model.KindJob, Trigger: model.TriggerPreDeploy, Build: c.Build, Command: cmd})
	}
	return app, nil
}

// merge copies an environment's set fields over the base section.
func merge[T any](base *T, over *T) {
	if over == nil {
		return
	}
	var b, o map[string]any
	bb, _ := json.Marshal(base)
	ob, _ := json.Marshal(over)
	_ = json.Unmarshal(bb, &b)
	_ = json.Unmarshal(ob, &o)
	for k, v := range o {
		if v == nil || v == "" || v == false || v == float64(0) {
			continue
		}
		b[k] = v
	}
	nb, _ := json.Marshal(b)
	_ = json.Unmarshal(nb, base)
}
