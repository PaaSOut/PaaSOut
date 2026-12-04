package vercel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

func init() {
	sources.Register(&APISource{})
	sources.Register(jsonFile{})
	sources.RegisterSpecFile("vercel.json")
}

// APISource reads vercel:<project-id-or-name>.
type APISource struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

func (s *APISource) Info() sources.Info {
	return sources.Info{
		Kind:      Kind,
		Name:      "vercel-api",
		Title:     "Vercel (REST API)",
		Refs:      []string{"vercel:<project-id-or-name>"},
		TokenEnv:  []string{TokenEnv},
		TokenHelp: "Account Settings > Tokens (scope it to the project's team); set " + TeamIDEnv + " for a team's projects",
		Secrets:   "Plain variables are read as values; encrypted ones are read by PaaSOut at apply time (straight to the server, never shown); sensitive ones are write-only on Vercel, so supply them with --env-file. Only production variables are read.",
		Prefix:    "vercel",
	}
}

func (s *APISource) Match(ref string) bool { return strings.HasPrefix(ref, "vercel:") }

func (s *APISource) Load(ctx context.Context, ref string) (*model.App, error) {
	id := strings.TrimPrefix(ref, "vercel:")
	if id == "" {
		return nil, fmt.Errorf("pass vercel:<project-id-or-name>; `paasout sources apps vercel` lists them")
	}
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	p, err := c.Project(ctx, id)
	if err != nil {
		return nil, err
	}
	envs, err := c.Envs(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	doms, err := c.Domains(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	spec := &Spec{Name: p.Name, ID: p.ID, Ref: ref, Framework: deref(p.Framework), RootDirectory: deref(p.RootDirectory),
		BuildCommand: deref(p.BuildCommand), InstallCommand: deref(p.InstallCommand), OutputDir: deref(p.OutputDirectory),
		Git: gitFromLink(p.Link), Extra: map[string]string{}}
	if p.Crons != nil {
		spec.Crons = p.Crons.Definitions
	}
	spec.Env = translateEnv(envs, spec.Extra)
	spec.Domains = translateDomains(doms, spec.Extra)
	return Translate(spec)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// gitFromLink turns the project's link into a git source.
func gitFromLink(l *Link) *model.GitSource {
	if l == nil {
		return nil
	}
	branch := l.ProductionBranch
	if branch == "" {
		branch = "main"
	}
	g := &model.GitSource{Branch: branch, DeployOnPush: true}
	switch {
	case strings.HasPrefix(l.Type, "github") && l.Org != "" && l.Repo != "":
		host := "github.com"
		if l.Host != "" {
			host = l.Host
		}
		g.Provider, g.Repo, g.URL = "github", l.Org+"/"+l.Repo, "https://"+host+"/"+l.Org+"/"+l.Repo+".git"
		if host != "github.com" {
			g.Provider, g.Repo = "git", g.URL
		}
	case l.Type == "gitlab" && l.ProjectURL != "":
		u := strings.TrimSuffix(l.ProjectURL, "/")
		g.Provider, g.Repo, g.URL = "gitlab", strings.TrimPrefix(strings.TrimPrefix(u, "https://gitlab.com/"), "http://gitlab.com/"), u+".git"
	case l.Type == "bitbucket" && l.Owner != "" && l.Slug != "":
		g.Provider, g.Repo, g.URL = "bitbucket", l.Owner+"/"+l.Slug, "https://bitbucket.org/"+l.Owner+"/"+l.Slug+".git"
	default:
		return nil
	}
	return g
}

// translateEnv keeps production variables: plain ones with their values, encrypted ones as
// secrets PaaSOut reads at apply time, sensitive and legacy secret ones as names only.
func translateEnv(envs []Env, extra map[string]string) []model.EnvVar {
	var out []model.EnvVar
	seen := map[string]bool{}
	var unreadable []string
	for _, e := range envs {
		if !e.Production() || len(e.CustomEnvironmentIDs) > 0 || seen[e.Key] {
			continue
		}
		seen[e.Key] = true
		v := model.EnvVar{Key: e.Key, Scope: model.ScopeBoth} // Vercel exposes variables to builds and functions
		switch e.Type {
		case "plain":
			v.Value = e.Value
			if strings.Contains(v.Value, "${") {
				// Vercel doesn't expand ${...}; keep it from being read as a PaaSOut binding.
				v.Secret, v.FromSource, v.Value = true, true, ""
			}
		case "system":
			continue // Vercel's own (VERCEL_URL, ...): the vercel-system-env gotcha covers them
		case "encrypted":
			v.Secret, v.FromSource = true, true
		default: // sensitive, secret: write-only
			v.Secret = true
			unreadable = append(unreadable, e.Key)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(unreadable) > 0 {
		sort.Strings(unreadable)
		extra["vercel_unreadable_env"] = strings.Join(unreadable, ",")
	}
	return out
}

// translateDomains keeps production custom domains; *.vercel.app, branch and redirect-only
// domains are dropped (redirects are noted).
func translateDomains(doms []Domain, extra map[string]string) []model.Domain {
	var out []model.Domain
	var redirects []string
	for _, d := range doms {
		switch {
		case strings.HasSuffix(d.Name, ".vercel.app"), d.GitBranch != nil && *d.GitBranch != "":
			continue
		case d.Redirect != nil && *d.Redirect != "":
			redirects = append(redirects, d.Name+"->"+*d.Redirect)
			continue
		}
		out = append(out, model.Domain{Name: d.Name, Wildcard: strings.HasPrefix(d.Name, "*.")})
	}
	sort.Slice(out, func(i, j int) bool {
		return len(out[i].Name) < len(out[j].Name) || (len(out[i].Name) == len(out[j].Name) && out[i].Name < out[j].Name)
	})
	if len(out) > 0 {
		out[0].Primary = true // the shortest (usually the apex)
	}
	if len(redirects) > 0 {
		extra["domain_redirects"] = strings.Join(redirects, ",")
	}
	return out
}

// SecretValues reads the decrypted values of the encrypted production variables.
func (s *APISource) SecretValues(ctx context.Context, app *model.App) (map[string]string, error) {
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	if app.Source.ID == "" {
		return nil, fmt.Errorf("the app wasn't read from the Vercel API")
	}
	want := map[string]bool{}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			want[e.Key] = true
		}
	}
	envs, err := c.Envs(ctx, app.Source.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range envs {
		if !want[e.Key] || !e.Production() || len(e.CustomEnvironmentIDs) > 0 {
			continue
		}
		if _, done := out[e.Key]; done {
			continue
		}
		if e.Type == "plain" {
			out[e.Key] = e.Value
			continue
		}
		v, ok, err := c.DecryptedValue(ctx, app.Source.ID, e.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out[e.Key] = v
		}
	}
	return out, nil
}

// List lists the projects (of VERCEL_TEAM_ID's team when set).
func (s *APISource) List(ctx context.Context) ([]sources.AppRef, error) {
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	ps, err := c.Projects(ctx)
	if err != nil {
		return nil, err
	}
	var out []sources.AppRef
	for _, p := range ps {
		detail := deref(p.Framework)
		if detail == "" {
			detail = "other"
		}
		if g := gitFromLink(p.Link); g != nil {
			detail += ", " + g.Repo + "@" + g.Branch
		}
		out = append(out, sources.AppRef{Ref: "vercel:" + p.ID, Name: p.Name, Detail: detail})
	}
	return out, nil
}

// ---- vercel.json ----

// JSON is vercel.json.
type JSON struct {
	Framework       *string                   `json:"framework"`
	BuildCommand    string                    `json:"buildCommand"`
	InstallCommand  string                    `json:"installCommand"`
	OutputDirectory string                    `json:"outputDirectory"`
	Rewrites        []map[string]any          `json:"rewrites"`
	Redirects       []map[string]any          `json:"redirects"`
	Headers         []map[string]any          `json:"headers"`
	Routes          []map[string]any          `json:"routes"`
	CleanURLs       bool                      `json:"cleanUrls"`
	TrailingSlash   *bool                     `json:"trailingSlash"`
	Functions       map[string]map[string]any `json:"functions"`
	Crons           []Cron                    `json:"crons"`
	Regions         []string                  `json:"regions"`
	Builds          []any                     `json:"builds"`
	Images          map[string]any            `json:"images"`
}

type jsonFile struct{}

func (jsonFile) Info() sources.Info {
	return sources.Info{
		Kind:    Kind,
		Name:    "vercel-json",
		Title:   "Vercel (vercel.json in a repo)",
		Refs:    []string{"vercel.json", "path/to/repo (finds vercel.json)"},
		Secrets: "vercel.json holds no variables: they live in the project. Analyze vercel:<project> to read them, or supply them with --env-file.",
	}
}

func (jsonFile) Match(ref string) bool { return filepath.Base(ref) == "vercel.json" }

func (jsonFile) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	repo, _ := gitinfo.Find(filepath.Dir(ref))
	return ParseJSON(data, ref, repo)
}

// ParseJSON reads a vercel.json and the repo around it (package.json, lockfiles).
func ParseJSON(data []byte, ref string, repo *gitinfo.Repo) (*model.App, error) {
	var vj JSON
	if err := json.Unmarshal(data, &vj); err != nil {
		return nil, fmt.Errorf("not a valid vercel.json: %w", err)
	}
	dir := filepath.Dir(ref)
	abs, _ := filepath.Abs(dir)
	spec := &Spec{Name: filepath.Base(abs), Ref: ref, BuildCommand: vj.BuildCommand, InstallCommand: vj.InstallCommand,
		OutputDir: vj.OutputDirectory, Crons: vj.Crons, Extra: map[string]string{"vercel_json": "set"}}
	if repo == nil || repo.Source == nil {
		return nil, fmt.Errorf("%s isn't in a git repository with an origin remote: push the repo somewhere the server can clone it from", dir)
	}
	git := *repo.Source
	spec.Git = &git
	spec.RootDirectory = repo.Rel(dir)

	var pkg struct {
		Name            string            `json:"name"`
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		_ = json.Unmarshal(b, &pkg)
	}
	if pkg.Name != "" {
		spec.Name = strings.TrimPrefix(pkg.Name[strings.LastIndex(pkg.Name, "/")+1:], "@")
	}
	spec.StartScript = pkg.Scripts["start"] != ""
	for _, l := range [][2]string{{"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"package-lock.json", "npm"}, {"bun.lockb", "bun"}, {"bun.lock", "bun"}} {
		if _, err := os.Stat(filepath.Join(dir, l[0])); err == nil && spec.Lockfile == "" {
			spec.Lockfile = l[1]
		}
	}
	if spec.Lockfile == "" && pkg.Name != "" {
		spec.Lockfile = "none" // a checkout, but no lockfile for npm ci: npm install
	}
	if vj.Framework != nil {
		spec.Framework = *vj.Framework
	} else {
		spec.Framework = DetectFramework(dir, pkg.Dependencies, pkg.DevDependencies)
	}

	var routing []string
	for _, r := range vj.Rewrites {
		if d, _ := r["destination"].(string); d == "/index.html" || d == "/" {
			if src, _ := r["source"].(string); strings.Contains(src, "(.*)") || strings.Contains(src, ":path*") || src == "/:path*" {
				spec.SPA = true
				continue
			}
		}
		routing = append(routing, "rewrites")
		break
	}
	if len(vj.Redirects) > 0 {
		routing = append(routing, "redirects")
	}
	if len(vj.Headers) > 0 {
		routing = append(routing, "headers")
	}
	if len(vj.Routes) > 0 {
		routing = append(routing, "routes")
	}
	if vj.CleanURLs {
		routing = append(routing, "cleanUrls")
	}
	if vj.TrailingSlash != nil {
		routing = append(routing, "trailingSlash")
	}
	if len(routing) > 0 {
		spec.Extra["vercel_routing"] = strings.Join(routing, ",")
	}
	if len(vj.Functions) > 0 {
		var globs []string
		for g := range vj.Functions {
			globs = append(globs, g)
		}
		sort.Strings(globs)
		spec.Extra["vercel_functions"] = strings.Join(globs, ",")
	}
	// Edge Middleware and an api/ directory of Vercel Functions, as Vercel finds them.
	for _, m := range []string{"middleware.ts", "middleware.js", "src/middleware.ts", "src/middleware.js"} {
		if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
			spec.Extra["vercel_middleware"] = m
			break
		}
	}
	if spec.Framework != "nextjs" {
		if entries, err := os.ReadDir(filepath.Join(dir, "api")); err == nil && len(entries) > 0 {
			spec.Extra["vercel_functions"] = strings.TrimPrefix(spec.Extra["vercel_functions"]+",api/", ",")
		}
	}
	if len(vj.Builds) > 0 {
		spec.Extra["vercel_functions"] = strings.TrimPrefix(spec.Extra["vercel_functions"]+",builds", ",")
	}
	app, err := Translate(spec)
	if err != nil {
		return nil, err
	}
	if len(vj.Regions) > 0 {
		app.Region = vj.Regions[0]
	}
	if vj.Images != nil {
		app.Unmapped = append(app.Unmapped, "images")
	}
	return app, nil
}

// DetectFramework does what Vercel's framework detection does for the common cases: look at
// dependencies and config files.
func DetectFramework(dir string, deps ...map[string]string) string {
	has := func(name string) bool {
		for _, d := range deps {
			if _, ok := d[name]; ok {
				return true
			}
		}
		return false
	}
	for _, c := range []struct{ dep, fw string }{
		{"next", "nextjs"}, {"nuxt", "nuxtjs"}, {"@sveltejs/kit", "sveltekit"}, {"@remix-run/react", "remix"},
		{"@react-router/dev", "react-router"}, {"@solidjs/start", "solidstart"}, {"@tanstack/react-start", "tanstack-start"},
		{"astro", "astro"}, {"gatsby", "gatsby"}, {"react-scripts", "create-react-app"}, {"@docusaurus/core", "docusaurus-2"},
		{"vitepress", "vitepress"}, {"vuepress", "vuepress"}, {"@11ty/eleventy", "eleventy"}, {"@angular/core", "angular"},
		{"@nestjs/core", "nestjs"}, {"hono", "hono"}, {"fastify", "fastify"}, {"express", "express"}, {"vite", "vite"},
	} {
		if has(c.dep) {
			return c.fw
		}
	}
	for _, f := range [][2]string{{"hugo.toml", "hugo"}, {"_config.yml", "jekyll"}} {
		if _, err := os.Stat(filepath.Join(dir, f[0])); err == nil {
			return f[1]
		}
	}
	return ""
}
