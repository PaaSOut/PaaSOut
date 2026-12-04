package netlify

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
	"github.com/hillelcoren/paasout/internal/sources/vercel"
)

// TOML is netlify.toml (the keys PaaSOut reads).
type TOML struct {
	Build struct {
		buildKeys
		Functions     string `toml:"functions"`
		EdgeFunctions string `toml:"edge_functions"`
	} `toml:"build"`
	Context       map[string]buildKeys `toml:"context"`
	Redirects     []Redirect           `toml:"redirects"`
	Headers       []map[string]any     `toml:"headers"`
	Functions     map[string]any       `toml:"functions"`
	EdgeFunctions []map[string]any     `toml:"edge_functions"`
	Plugins       []struct {
		Package string `toml:"package"`
	} `toml:"plugins"`
	Images map[string]any `toml:"images"`
}

// buildKeys are the context-aware build settings.
type buildKeys struct {
	Base        string         `toml:"base"`
	Publish     string         `toml:"publish"`
	Command     string         `toml:"command"`
	Environment map[string]any `toml:"environment"`
}

// Redirect is a [[redirects]] rule (or a _redirects line).
type Redirect struct {
	From       string         `toml:"from"`
	To         string         `toml:"to"`
	Status     int            `toml:"status"`
	Force      bool           `toml:"force"`
	Conditions map[string]any `toml:"conditions"`
	Signed     string         `toml:"signed"`
}

type tomlFile struct{}

func (tomlFile) Info() sources.Info {
	return sources.Info{
		Kind:    Kind,
		Name:    "netlify-toml",
		Title:   "Netlify (netlify.toml in a repo)",
		Refs:    []string{"netlify.toml", "path/to/repo (finds netlify.toml)"},
		Secrets: "netlify.toml holds build variables only ([build.environment], committed, so read as values); the site's other variables live on Netlify. Analyze netlify:<site> to read them, or supply them with --env-file.",
	}
}

func (tomlFile) Match(ref string) bool { return filepath.Base(ref) == "netlify.toml" }

func (tomlFile) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	repo, _ := gitinfo.Find(filepath.Dir(ref))
	return ParseTOML(data, ref, repo)
}

// netlifyAdapters are dependencies whose build output only runs on Netlify.
var netlifyAdapters = map[string]string{
	"@astrojs/netlify": "astro", "@sveltejs/adapter-netlify": "sveltekit", "@netlify/remix-adapter": "remix",
	"@netlify/remix-edge-adapter": "remix", "@netlify/remix-runtime": "remix", "@netlify/vite-plugin-react-router": "react-router",
	"@netlify/vite-plugin-tanstack-start": "tanstack-start",
}

// nextRuntime is the plugin that builds Next.js on Netlify; next start replaces it.
const nextRuntime = "@netlify/plugin-nextjs"

// ParseTOML reads a netlify.toml and the repo around it (package.json, lockfiles, functions
// directories, _redirects).
func ParseTOML(data []byte, ref string, repo *gitinfo.Repo) (*model.App, error) {
	var nt TOML
	if err := toml.Unmarshal(data, &nt); err != nil {
		return nil, fmt.Errorf("not a valid netlify.toml: %w", err)
	}
	dir := filepath.Dir(ref)
	if repo == nil || repo.Source == nil {
		return nil, fmt.Errorf("%s isn't in a git repository with an origin remote: push the repo somewhere the server can clone it from", dir)
	}
	// [context.production] overrides [build] for production deploys.
	b := nt.Build.buildKeys
	env := map[string]any{}
	for k, v := range b.Environment {
		env[k] = v
	}
	if p, ok := nt.Context["production"]; ok {
		for _, kv := range [][2]*string{{&b.Base, &p.Base}, {&b.Publish, &p.Publish}, {&b.Command, &p.Command}} {
			if *kv[1] != "" {
				*kv[0] = *kv[1]
			}
		}
		for k, v := range p.Environment {
			env[k] = v
		}
	}
	extra := map[string]string{"netlify_toml": "set"}
	var other []string
	for name, c := range nt.Context {
		if name != "production" && (len(c.Environment) > 0 || c.Command != "" || c.Publish != "" || c.Base != "") {
			other = append(other, name)
		}
	}
	if len(other) > 0 {
		sort.Strings(other)
		extra["netlify_contexts"] = strings.Join(other, ",")
	}

	// netlify.toml sits at the base directory or the repo root; base is relative to the root.
	base := filepath.Clean(filepath.Join(repo.Root, filepath.FromSlash(b.Base)))
	if b.Base == "" {
		base = dir
	}
	git := *repo.Source
	git.DeployOnPush = true // Netlify builds every push to the production branch
	abs, _ := filepath.Abs(base)
	spec := &Spec{Name: filepath.Base(abs), Ref: ref, Base: repo.Rel(base), Publish: b.Publish, Command: b.Command, Git: &git, Extra: extra}

	var pkg struct {
		Name            string            `json:"name"`
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if data, err := os.ReadFile(filepath.Join(base, "package.json")); err == nil {
		_ = json.Unmarshal(data, &pkg)
	}
	if pkg.Name != "" {
		spec.Name = strings.TrimPrefix(pkg.Name[strings.LastIndex(pkg.Name, "/")+1:], "@")
	}
	spec.StartScript = pkg.Scripts["start"] != ""
	for _, l := range [][2]string{{"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"package-lock.json", "npm"}, {"bun.lockb", "bun"}, {"bun.lock", "bun"}} {
		if _, err := os.Stat(filepath.Join(base, l[0])); err == nil && spec.Lockfile == "" {
			spec.Lockfile = l[1]
		}
	}
	if spec.Lockfile == "" && pkg.Name != "" {
		spec.Lockfile = "none" // a checkout, but no lockfile for npm ci: npm install
	}
	spec.Framework = vercel.DetectFramework(base, pkg.Dependencies, pkg.DevDependencies)
	for _, deps := range []map[string]string{pkg.Dependencies, pkg.DevDependencies} {
		for d, fw := range netlifyAdapters {
			if _, ok := deps[d]; ok {
				extra["netlify_adapter"] = fw
			}
		}
	}

	var plugins []string
	for _, p := range nt.Plugins {
		switch {
		case p.Package == nextRuntime:
			if spec.Framework == "" {
				spec.Framework = "nextjs"
			}
		case p.Package != "":
			plugins = append(plugins, p.Package)
		}
	}
	if len(plugins) > 0 {
		extra["netlify_plugins"] = strings.Join(plugins, ",")
	}

	// Redirects: netlify.toml's, then a _redirects file Netlify would find in the publish
	// directory (in a repo, usually its source: public/ or static/).
	rules := nt.Redirects
	if f := findSiteFile(base, b.Publish, "_redirects"); f != "" {
		rules = append(rules, parseRedirectsFile(f)...)
	}
	headers := len(nt.Headers) > 0 || findSiteFile(base, b.Publish, "_headers") != ""
	classifyRoutes(rules, headers, spec)

	// Functions, edge functions and their schedules.
	fnDir := "netlify/functions"
	if d, ok := nt.Functions["directory"].(string); ok && d != "" {
		fnDir = d
	} else if nt.Build.Functions != "" {
		fnDir = nt.Build.Functions
	}
	sched := map[string]bool{}
	for name, v := range nt.Functions {
		if t, ok := v.(map[string]any); ok {
			if s, ok := t["schedule"].(string); ok && s != "" {
				sched[name+" ("+s+")"] = true
			}
		}
	}
	if files := listFunctions(filepath.Join(base, filepath.FromSlash(fnDir))); len(files) > 0 {
		extra["netlify_functions"] = strings.Trim(filepath.ToSlash(fnDir), "/") + "/"
		for name, s := range files {
			if s != "" {
				sched[name+" ("+s+")"] = true
			}
		}
	}
	if len(sched) > 0 {
		extra["netlify_scheduled"] = joinSorted(sched)
	}
	edgeDir := "netlify/edge-functions"
	if nt.Build.EdgeFunctions != "" {
		edgeDir = nt.Build.EdgeFunctions
	}
	var edge []string
	if len(listFunctions(filepath.Join(base, filepath.FromSlash(edgeDir)))) > 0 {
		edge = append(edge, strings.Trim(filepath.ToSlash(edgeDir), "/")+"/")
	}
	if len(nt.EdgeFunctions) > 0 {
		edge = append(edge, "[[edge_functions]] in netlify.toml")
	}
	if len(edge) > 0 {
		extra["netlify_edge_functions"] = strings.Join(edge, ",")
	}
	if nt.Images != nil {
		extra["netlify_image_cdn"] = "netlify.toml [images]"
	}

	// [build.environment]: committed, so plain values, set during builds only (Netlify gives
	// netlify.toml variables to builds, not to functions).
	for _, k := range sortedKeys(env) {
		v := model.EnvVar{Key: k, Value: fmt.Sprint(env[k]), Scope: model.ScopeBuild}
		if strings.Contains(v.Value, "${") {
			// Netlify doesn't expand ${...}; keep it from being read as a PaaSOut binding.
			v.Secret, v.Value = true, ""
		}
		spec.Env = append(spec.Env, v)
	}
	return Translate(spec)
}

func sortedKeys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// findSiteFile looks for a _redirects or _headers file where a repo keeps the publish
// directory's static files.
func findSiteFile(base, publish, name string) string {
	for _, d := range []string{publish, "public", "static", "src", "."} {
		if d == "" {
			continue
		}
		p := filepath.Join(base, filepath.FromSlash(d), name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

var redirectStatusRe = regexp.MustCompile(`^(\d{3})(!?)$`)

// parseRedirectsFile reads a _redirects file: "from to [status[!]] [Key=value ...]" per line.
func parseRedirectsFile(path string) []Redirect {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Redirect
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		// Query parameters (id=:id) come between from and to.
		to := 1
		for to < len(f)-1 && strings.Contains(f[to], "=") && !strings.HasPrefix(f[to], "/") && !strings.Contains(f[to], "://") {
			to++
		}
		r := Redirect{From: f[0], To: f[to], Status: 301}
		for _, x := range f[to+1:] {
			if strings.HasPrefix(x, "#") {
				break
			}
			if m := redirectStatusRe.FindStringSubmatch(x); m != nil {
				r.Status, _ = strconv.Atoi(m[1])
				r.Force = m[2] == "!"
				continue
			}
			// Conditions are capitalised (Country=, Language=, Role=, Cookie=); query
			// parameters aren't.
			if k, v, ok := strings.Cut(x, "="); ok && k != "" && k[0] >= 'A' && k[0] <= 'Z' {
				if r.Conditions == nil {
					r.Conditions = map[string]any{}
				}
				r.Conditions[k] = v
			}
		}
		out = append(out, r)
	}
	return out
}

// classifyRoutes turns redirect rules into the SPA catch-all (handled) and notes for the
// netlify-redirects rule: plain redirects and rewrites, conditional ones and proxies.
func classifyRoutes(rules []Redirect, headers bool, spec *Spec) {
	routing, conds, proxies := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range rules {
		status := r.Status
		if status == 0 {
			status = 301
		}
		external := strings.HasPrefix(r.To, "http://") || strings.HasPrefix(r.To, "https://")
		switch {
		case len(r.Conditions) > 0:
			for k := range r.Conditions {
				conds[k] = true
			}
		case r.From == "/*" && r.To == "/index.html" && status == 200:
			spec.SPA = true
		case external && status == 200:
			proxies[r.From+" -> "+hostOf(r.To)] = true
		case status == 200:
			routing["rewrites"] = true
		default:
			routing["redirects"] = true
		}
		if r.Signed != "" {
			proxies[r.From+" (signed)"] = true
		}
	}
	if headers {
		routing["headers"] = true
	}
	for k, set := range map[string]map[string]bool{"netlify_routing": routing, "netlify_redirect_conditions": conds, "netlify_proxies": proxies} {
		if len(set) > 0 {
			spec.Extra[k] = joinSorted(set)
		}
	}
}

func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	h, _, _ := strings.Cut(u, "/")
	return h
}

var scheduleRe = regexp.MustCompile(`schedule\s*:\s*["']([^"']+)["']`)

// listFunctions lists the functions in a directory (a file, or a directory with an index),
// with the schedule each exports in its config, if any.
func listFunctions(dir string) map[string]string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, e := range entries {
		name, path := e.Name(), filepath.Join(dir, e.Name())
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		if e.IsDir() {
			found := false
			for _, ext := range []string{".mjs", ".js", ".ts", ".mts", ".cjs", ".tsx", ".go"} {
				for _, f := range []string{"index", name, "main"} {
					if _, err := os.Stat(filepath.Join(path, f+ext)); err == nil && !found {
						path, found = filepath.Join(path, f+ext), true
					}
				}
			}
			if !found {
				continue
			}
		} else {
			switch filepath.Ext(name) {
			case ".js", ".mjs", ".cjs", ".ts", ".mts", ".tsx", ".jsx", ".go", ".rs", ".zip":
				name = strings.TrimSuffix(name, filepath.Ext(name))
			default:
				continue
			}
		}
		out[name] = ""
		if b, err := os.ReadFile(path); err == nil && len(b) < 1<<20 {
			if m := scheduleRe.FindSubmatch(b); m != nil {
				out[name] = string(m[1])
			}
		}
	}
	return out
}
