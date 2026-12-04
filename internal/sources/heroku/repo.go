package heroku

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"gopkg.in/yaml.v3"
)

func init() {
	sources.Register(Repo{})
	// app.json first: it says the most. A plain Procfile marks a Heroku-style repo too, unless a
	// render.yaml sits next to it (the render source then reads that).
	sources.RegisterSpecFile("app.json")
	sources.RegisterSpecFile("heroku.yml")
	sources.RegisterSpecFile("Procfile")
}

// Repo reads a Heroku-style repo checkout: app.json, Procfile and heroku.yml, with the code's
// repository taken from the checkout's git remote.
type Repo struct{}

func (Repo) Info() sources.Info {
	return sources.Info{
		Kind:  Kind,
		Name:  "heroku-repo",
		Title: "Heroku app repo (app.json, Procfile, heroku.yml)",
		Refs:  []string{"path/to/repo (finds app.json, heroku.yml or Procfile)", "path/to/app.json", "path/to/Procfile"},
		Secrets: "A repo holds variable names only (app.json env): supply the values with --env-file, " +
			"or analyze heroku:<app> to read config vars from Heroku at apply.",
	}
}

// Match accepts a Heroku app.json (not an Expo one), a heroku.yml, or a Procfile with no
// render.yaml next to it.
func (Repo) Match(ref string) bool {
	st, err := os.Stat(ref)
	if err != nil || st.IsDir() {
		return false
	}
	dir := filepath.Dir(ref)
	switch filepath.Base(ref) {
	case "app.json":
		var m map[string]json.RawMessage
		data, err := os.ReadFile(ref)
		if err != nil || json.Unmarshal(data, &m) != nil {
			return false
		}
		if _, expo := m["expo"]; expo {
			return false
		}
		for _, k := range []string{"env", "addons", "formation", "scripts", "buildpacks", "stack", "repository"} {
			if _, ok := m[k]; ok {
				return true
			}
		}
		return exists(filepath.Join(dir, "Procfile"))
	case "heroku.yml":
		return true
	case "Procfile":
		return !exists(filepath.Join(dir, "render.yaml")) && !exists(filepath.Join(dir, "render.yml"))
	}
	return false
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// appJSON is the part of app.json PaaSOut reads.
type appJSON struct {
	Name       string                     `json:"name"`
	Repository string                     `json:"repository"`
	Stack      string                     `json:"stack"`
	Env        map[string]json.RawMessage `json:"env"`
	Formation  map[string]struct {
		Quantity *int   `json:"quantity"`
		Size     string `json:"size"`
	} `json:"formation"`
	Addons     []json.RawMessage `json:"addons"`
	Buildpacks []struct {
		URL string `json:"url"`
	} `json:"buildpacks"`
	Scripts map[string]json.RawMessage `json:"scripts"`
}

type appEnv struct {
	Description string  `json:"description"`
	Value       *string `json:"value"`
	Required    *bool   `json:"required"`
	Generator   string  `json:"generator"`
}

// herokuYML is heroku.yml.
type herokuYML struct {
	Setup struct {
		Addons []struct {
			Plan string `yaml:"plan"`
			As   string `yaml:"as"`
		} `yaml:"addons"`
		Config map[string]string `yaml:"config"`
	} `yaml:"setup"`
	Build struct {
		Docker map[string]yaml.Node `yaml:"docker"`
		Config map[string]string    `yaml:"config"`
	} `yaml:"build"`
	Release struct {
		Image   string    `yaml:"image"`
		Command yaml.Node `yaml:"command"`
	} `yaml:"release"`
	Run map[string]yaml.Node `yaml:"run"`
}

func (Repo) Load(_ context.Context, ref string) (*model.App, error) {
	dir := filepath.Dir(ref)
	var aj appJSON
	if data, err := os.ReadFile(filepath.Join(dir, "app.json")); err == nil {
		if err := json.Unmarshal(data, &aj); err != nil {
			return nil, fmt.Errorf("app.json: %w", err)
		}
	}
	var hy *herokuYML
	if data, err := os.ReadFile(filepath.Join(dir, "heroku.yml")); err == nil {
		hy = &herokuYML{}
		if err := yaml.Unmarshal(data, hy); err != nil {
			return nil, fmt.Errorf("heroku.yml: %w", err)
		}
	}
	procfile := map[string]string{}
	if data, err := os.ReadFile(filepath.Join(dir, "Procfile")); err == nil {
		procfile = ParseProcfile(string(data))
	}

	abs, _ := filepath.Abs(dir)
	name := aj.Name
	if name == "" {
		name = filepath.Base(abs)
	}
	app := &model.App{Name: name, Source: model.Origin{Kind: Kind, Ref: ref}, Extra: map[string]string{}}

	// Where the code comes from: the checkout's git remote, else app.json's repository.
	root, remote, branch := ReadGit(dir)
	sourceDir := ""
	if root != "" {
		if rel, err := filepath.Rel(root, abs); err == nil && rel != "." {
			sourceDir = filepath.ToSlash(rel)
		}
	}
	git := GitSource(remote, branch)
	if git == nil {
		git = GitSource(aj.Repository, branch)
	}
	if git == nil {
		git = &model.GitSource{Provider: "git", Repo: "(unknown)", Branch: "main"}
		app.Extra["needs_repo"] = "1"
	}
	git.DeployOnPushUnknown = true // app.json doesn't say whether GitHub pushes deployed it
	base := model.Build{Git: git, SourceDir: sourceDir}
	var bps []string
	for _, b := range aj.Buildpacks {
		bps = append(bps, b.URL)
	}
	base.Buildpack = strings.Join(bps, ",")

	// Process types: heroku.yml run (it wins over the Procfile), else the Procfile.
	commands := procfile
	builds := map[string]model.Build{}
	if hy != nil {
		app.Extra["container_stack"] = "1"
		for proc, n := range hy.Build.Docker {
			df := dockerfile(n)
			if df == "" {
				continue
			}
			rel := path.Join(sourceDir, df) // relative to heroku.yml, which is in dir
			ctx := path.Dir(rel)            // Heroku builds in the Dockerfile's directory
			if ctx == "." {
				ctx = ""
			}
			builds[proc] = model.Build{Git: git, Dockerfile: rel, SourceDir: ctx}
		}
		if len(hy.Run) > 0 {
			commands = map[string]string{}
			for proc, n := range hy.Run {
				cmd, image := runEntry(n)
				commands[proc] = cmd
				if b, ok := builds[image]; ok && image != "" {
					builds[proc] = b
				}
			}
		} else if len(commands) == 0 {
			for proc := range hy.Build.Docker {
				if proc != "release" {
					commands[proc] = "" // the Dockerfile's CMD
				}
			}
		}
		if cmd := strings.Join(stringList(hy.Release.Command), " && "); cmd != "" {
			commands["release"] = cmd
			if b, ok := builds[hy.Release.Image]; ok {
				builds["release"] = b
			}
		}
		for k, v := range hy.Build.Config {
			app.Env = append(app.Env, model.EnvVar{Key: k, Value: v, Scope: model.ScopeBuild})
		}
		for k, v := range hy.Setup.Config {
			app.Env = append(app.Env, model.EnvVar{Key: k, Value: v, Scope: model.ScopeRuntime})
		}
	}
	if len(commands) == 0 {
		return nil, fmt.Errorf("%s: no Procfile or heroku.yml run section, so the process types are unknown", dir)
	}
	buildFor := func(proc string) model.Build {
		if b, ok := builds[proc]; ok {
			return b
		}
		if b, ok := builds["web"]; ok {
			return b
		}
		for _, k := range sortedKeys(builds) {
			return builds[k]
		}
		return base
	}
	var procs []process
	for _, t := range sortedKeys(commands) {
		p := process{Type: t, Command: commands[t], Quantity: 1, Build: buildFor(t)}
		if f, ok := aj.Formation[t]; ok {
			p.Size = f.Size
			if f.Quantity != nil {
				p.Quantity = *f.Quantity
			}
		}
		procs = append(procs, p)
	}
	components(app, procs)
	if len(app.Components) == 0 {
		return nil, fmt.Errorf("%s: every process type is scaled to 0 in app.json", dir)
	}

	// scripts.postdeploy runs once, when the app is created: kept as a manual job, never run on
	// every deploy.
	if raw, ok := aj.Scripts["postdeploy"]; ok {
		if cmd := scriptCommand(raw); cmd != "" {
			web := app.Components[0]
			app.Components = append(app.Components, model.Component{Name: "postdeploy", Kind: model.KindJob,
				Trigger: model.TriggerManual, Command: cmd, Build: web.Build})
			app.Extra["postdeploy"] = "1"
		}
	}

	// app.json env: generated or required-without-value variables are secrets.
	var optional []string
	for _, k := range sortedKeys(aj.Env) {
		raw := aj.Env[k]
		var s string
		if json.Unmarshal(raw, &s) == nil {
			app.Env = append(app.Env, model.EnvVar{Key: k, Value: s, Scope: model.ScopeBoth})
			continue
		}
		var e appEnv
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		switch {
		case e.Generator == "secret":
			app.Env = append(app.Env, model.EnvVar{Key: k, Secret: true, Scope: model.ScopeBoth})
		case e.Value != nil:
			app.Env = append(app.Env, model.EnvVar{Key: k, Value: *e.Value, Scope: model.ScopeBoth})
		case e.Required == nil || *e.Required:
			app.Env = append(app.Env, model.EnvVar{Key: k, Secret: true, Scope: model.ScopeBoth})
		default:
			optional = append(optional, k)
		}
	}
	if len(optional) > 0 {
		app.Extra["optional_env"] = strings.Join(optional, ",")
	}

	// Add-ons: data add-ons stay at Heroku, reached through the config var they set.
	var addons []addon
	for _, raw := range aj.Addons {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			addons = append(addons, addon{Plan: s})
			continue
		}
		var o struct {
			Plan    string         `json:"plan"`
			As      string         `json:"as"`
			Options map[string]any `json:"options"`
		}
		if json.Unmarshal(raw, &o) == nil && o.Plan != "" {
			a := addon{Plan: o.Plan, Name: o.As}
			if o.As != "" {
				a.Vars = []string{strings.ToUpper(o.As) + "_URL"}
			}
			if v, ok := o.Options["version"].(string); ok {
				a.Version = v
			}
			addons = append(addons, a)
		}
	}
	if hy != nil {
		for _, a := range hy.Setup.Addons {
			ad := addon{Plan: a.Plan, Name: a.As}
			if a.As != "" {
				ad.Vars = []string{strings.ToUpper(a.As) + "_URL"}
			}
			addons = append(addons, ad)
		}
	}
	for _, v := range applyAddons(app, addons) {
		if !app.HasEnv(v) {
			app.Env = append(app.Env, model.EnvVar{Key: v, Secret: true, Scope: model.ScopeRuntime})
		}
	}
	return app, nil
}

// dockerfile reads a build.docker entry: a path or {dockerfile, target}.
func dockerfile(n yaml.Node) string {
	if n.Kind == yaml.ScalarNode {
		return n.Value
	}
	var o struct {
		Dockerfile string `yaml:"dockerfile"`
	}
	_ = n.Decode(&o)
	return o.Dockerfile
}

// runEntry reads a run entry: a command string or {command, image}.
func runEntry(n yaml.Node) (cmd, image string) {
	if n.Kind == yaml.ScalarNode {
		return n.Value, ""
	}
	var o struct {
		Command yaml.Node `yaml:"command"`
		Image   string    `yaml:"image"`
	}
	_ = n.Decode(&o)
	return strings.Join(stringList(o.Command), " && "), o.Image
}

func stringList(n yaml.Node) []string {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value == "" {
			return nil
		}
		return []string{n.Value}
	case yaml.SequenceNode:
		var out []string
		_ = n.Decode(&out)
		return out
	}
	return nil
}

func scriptCommand(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(raw, &o)
	return o.Command
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
