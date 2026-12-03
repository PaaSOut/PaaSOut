package fly

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
	"github.com/hillelcoren/paasout/internal/sources/imageref"
)

// Kind is this source's Origin.Kind (fly.toml and the API alike).
const Kind = "fly-io"

// DefaultGroup is the process group of an app without [processes].
const DefaultGroup = "app"

var knownKeys = map[string]bool{
	"app": true, "primary_region": true, "build": true, "env": true, "http_service": true, "services": true,
	"processes": true, "deploy": true, "mounts": true, "vm": true, "checks": true, "console_command": true,
}

// unmappedKeys are documented fly.toml settings PaaSOut reads but doesn't reproduce.
var unmappedKeys = []string{"statics", "metrics", "files", "experimental", "restart", "kill_signal", "kill_timeout", "swap_size_mb"}

// ParseConfig reads a fly.toml at ref. repo is the checkout it's in (nil if none).
func ParseConfig(data []byte, ref string, repo *gitinfo.Repo) (*model.App, error) {
	var raw map[string]any
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, fmt.Errorf("not a valid fly.toml: %w", err)
	}
	b, _ := json.Marshal(raw)
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("not a valid fly.toml: %w", err)
	}
	if cfg.App == "" {
		return nil, fmt.Errorf("%s has no app name", ref)
	}
	// Process groups in file order (TOML tables are unordered maps once decoded).
	var groups []string
	for _, k := range md.Keys() {
		if len(k) == 2 && k[0] == "processes" {
			groups = append(groups, k[1])
		}
	}
	if len(groups) == 0 {
		groups = []string{DefaultGroup}
	}
	app := &model.App{Name: cfg.App, Region: cfg.PrimaryRegion, Source: model.Origin{Kind: Kind, Ref: ref}, Extra: map[string]string{}}
	for _, k := range unmappedKeys {
		if _, ok := raw[k]; ok {
			app.Unmapped = append(app.Unmapped, k)
		}
	}
	for k := range raw {
		if !knownKeys[k] && !contains(unmappedKeys, k) {
			app.Unmapped = append(app.Unmapped, k)
		}
	}

	build, buildEnv, err := buildFor(&cfg, filepath.Dir(ref), repo, app)
	if err != nil {
		return nil, err
	}
	for _, k := range sortedKeys(cfg.Env) {
		v := str(cfg.Env[k])
		app.Env = append(app.Env, model.EnvVar{Key: k, Value: v, Scope: model.ScopeRuntime})
		if isPrivateHost(v) {
			addExtra(app, "fly_private_hosts", k)
		}
	}

	// Which groups serve HTTP, and on which port.
	httpPort := map[string]int{}
	var hs *HTTPService = cfg.HTTPService
	if hs != nil {
		port := hs.InternalPort
		if port == 0 {
			port = 8080 // fly.toml's documented default
		}
		for _, g := range serviceGroups(hs.Processes, groups) {
			httpPort[g] = port
		}
		if a := autoStop(hs.AutoStopMachines); a != "" {
			app.Extra["auto_stop"] = a
		}
	}
	for _, s := range cfg.Services {
		if a := autoStop(s.AutoStopMachines); a != "" {
			app.Extra["auto_stop"] = a
		}
		if !servesHTTP(s.Ports) {
			if s.Protocol != "" || len(s.Ports) > 0 {
				addExtra(app, "tcp_services", fmt.Sprint(s.InternalPort))
			}
			continue
		}
		for _, g := range serviceGroups(s.Processes, groups) {
			if httpPort[g] == 0 {
				httpPort[g] = s.InternalPort
			}
		}
	}

	vms, err := tableList[VM](cfg.VM)
	if err != nil {
		return nil, fmt.Errorf("fly.toml [vm]: %w", err)
	}
	for _, g := range groups {
		c := model.Component{Name: g, Kind: model.KindWorker, Build: build, Command: strings.TrimSpace(cfg.Processes[g]), Env: buildEnv, Instances: 1}
		if p := httpPort[g]; p > 0 {
			c.Kind, c.HTTPPort = model.KindService, p
			if hs != nil && hs.MinMachinesRunning != nil && *hs.MinMachinesRunning > 1 {
				c.Instances = *hs.MinMachinesRunning
			}
			c.HealthCheck = healthFor(&cfg, g, p)
		}
		applyVM(&c, vms)
		app.Components = append(app.Components, c)
	}
	if cfg.Deploy != nil && strings.TrimSpace(cfg.Deploy.ReleaseCommand) != "" {
		name := "release"
		if app.Component(name) != nil {
			name = "release-command"
		}
		app.Components = append(app.Components, model.Component{Name: name, Kind: model.KindJob, Trigger: model.TriggerPreDeploy,
			Build: build, Env: buildEnv, Command: strings.TrimSpace(cfg.Deploy.ReleaseCommand)})
	}

	mounts, err := tableList[Mount](cfg.Mounts)
	if err != nil {
		return nil, fmt.Errorf("fly.toml [mounts]: %w", err)
	}
	// A mount without processes is on every process group's Machines; the release command's
	// Machine has no volumes.
	for _, m := range mounts {
		for _, g := range groups {
			if c := app.Component(g); c != nil && (len(m.Processes) == 0 || contains(m.Processes, g)) {
				c.Volumes = append(c.Volumes, model.Volume{Name: m.Source, Path: m.Destination})
			}
		}
	}
	app.Extra["certificates"] = "not in fly.toml"
	sort.Strings(app.Unmapped)
	return app, nil
}

func buildFor(cfg *Config, dir string, repo *gitinfo.Repo, app *model.App) (model.Build, []model.EnvVar, error) {
	var out model.Build
	var env []model.EnvVar
	b := cfg.Build
	if b == nil {
		b = &Build{}
	}
	for _, k := range sortedKeys(b.Args) {
		env = append(env, model.EnvVar{Key: k, Value: b.Args[k], Scope: model.ScopeBuild})
	}
	if b.BuildTarget != "" {
		app.Unmapped = append(app.Unmapped, "build.build-target")
	}
	if b.Image != "" {
		img := imageref.Parse(b.Image)
		out.Image = &img
		return out, env, nil
	}
	if repo == nil || repo.Source == nil {
		return out, nil, fmt.Errorf("%s builds from source, but %s isn't in a git repository with an origin remote: push the repo somewhere the server can clone it from", app.Name, dir)
	}
	git := *repo.Source
	out.Git = &git
	out.SourceDir = repo.Rel(dir)
	switch {
	case b.Builder != "" || len(b.Buildpacks) > 0:
		out.Buildpack = b.Builder
		app.Extra["fly_buildpacks"] = strings.TrimSpace(b.Builder + " " + strings.Join(b.Buildpacks, " "))
	case b.Dockerfile != "":
		out.Dockerfile = path.Join(out.SourceDir, filepath.ToSlash(b.Dockerfile))
	default:
		if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil {
			out.Dockerfile = path.Join(out.SourceDir, "Dockerfile")
		} else {
			app.Extra["no_dockerfile"] = "set" // fly deploy would have needed one: built with buildpacks instead
		}
	}
	return out, env, nil
}

// serviceGroups is the groups a service applies to: its processes list; without one, the
// conventional web group (app or web) when there is one, else every group.
func serviceGroups(procs, groups []string) []string {
	if len(procs) > 0 {
		return procs
	}
	if len(groups) > 1 {
		for _, g := range []string{DefaultGroup, "web"} {
			if contains(groups, g) {
				return []string{g}
			}
		}
	}
	return groups
}

func servesHTTP(ports []Port) bool {
	for _, p := range ports {
		for _, h := range p.Handlers {
			if h == "http" {
				return true
			}
		}
	}
	return false
}

func healthFor(cfg *Config, group string, port int) *model.HealthCheck {
	if hs := cfg.HTTPService; hs != nil && len(hs.Checks) > 0 && hs.Checks[0].Path != "" {
		c := hs.Checks[0]
		return &model.HealthCheck{Path: c.Path, PeriodSeconds: seconds(c.Interval), TimeoutSeconds: seconds(c.Timeout), InitialDelaySeconds: seconds(c.GracePeriod)}
	}
	for _, s := range cfg.Services {
		if len(s.HTTPChecks) > 0 && s.HTTPChecks[0].Path != "" && contains(serviceGroups(s.Processes, []string{group}), group) {
			c := s.HTTPChecks[0]
			return &model.HealthCheck{Path: c.Path, PeriodSeconds: seconds(c.Interval), TimeoutSeconds: seconds(c.Timeout), InitialDelaySeconds: seconds(c.GracePeriod)}
		}
	}
	for _, name := range sortedKeys(cfg.Checks) {
		c := cfg.Checks[name]
		if c.Type != "http" || c.Path == "" || (len(c.Processes) > 0 && !contains(c.Processes, group)) {
			continue
		}
		hc := &model.HealthCheck{Path: c.Path, PeriodSeconds: seconds(c.Interval), TimeoutSeconds: seconds(c.Timeout), InitialDelaySeconds: seconds(c.GracePeriod)}
		if c.Port != 0 && c.Port != port {
			hc.Port = c.Port
		}
		return hc
	}
	return nil
}

func applyVM(c *model.Component, vms []VM) {
	for _, vm := range vms {
		if len(vm.Processes) > 0 && !contains(vm.Processes, c.Name) {
			continue
		}
		mem, cpus := 0, 0.0
		if s, ok := sizes[vm.Size]; ok {
			mem, cpus = int(s[0]), s[1]
			c.SizeSlug = vm.Size
		}
		if m := MemoryMB(vm.Memory); m > 0 {
			mem = m
		} else if vm.MemoryMB > 0 {
			mem = vm.MemoryMB
		}
		if vm.CPUs > 0 {
			cpus = float64(vm.CPUs)
		}
		c.MemoryMB, c.CPUs = mem, cpus
		return
	}
	if c.MemoryMB == 0 && c.Kind != model.KindJob {
		c.MemoryMB, c.CPUs, c.SizeSlug = 256, 1, "shared-cpu-1x" // Fly's default Machine size
	}
}

func isPrivateHost(v string) bool {
	return strings.Contains(v, ".internal") || strings.Contains(v, ".flycast")
}

func addExtra(app *model.App, key, v string) {
	if old := app.Extra[key]; old != "" {
		for _, x := range strings.Split(old, ",") {
			if x == v {
				return
			}
		}
		v = old + "," + v
	}
	app.Extra[key] = v
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
