package netlify

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

// The vercel package, whose framework tables this source shares, is initialised first, so a
// repo with both a vercel.json and a netlify.toml keeps resolving to vercel.json (pass the
// netlify.toml itself to read that).
func init() {
	sources.Register(&APISource{})
	sources.Register(tomlFile{})
	sources.RegisterSpecFile("netlify.toml")
}

// APISource reads netlify:<site-id-or-name>.
type APISource struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

func (s *APISource) Info() sources.Info {
	return sources.Info{
		Name:      "netlify-api",
		Title:     "Netlify (API)",
		Refs:      []string{"netlify:<site-id-or-name>"},
		TokenEnv:  []string{TokenEnv},
		TokenHelp: "User settings > Applications > Personal access tokens (a token sees every team its user is in)",
		Secrets:   "Variable values are read by PaaSOut at apply time (straight to the server, never shown); variables marked Contains secret values can't be read back from Netlify, so supply them with --env-file. Only the production value is read, and only variables set on the site (not the team's shared ones).",
		Prefix:    "netlify",
	}
}

func (s *APISource) Match(ref string) bool { return strings.HasPrefix(ref, "netlify:") }

var siteIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (s *APISource) site(ctx context.Context, c *Client, id string) (*Site, error) {
	if siteIDRe.MatchString(id) {
		return c.Site(ctx, id)
	}
	return c.SiteByName(ctx, id)
}

func (s *APISource) Load(ctx context.Context, ref string) (*model.App, error) {
	id := strings.TrimPrefix(ref, "netlify:")
	if id == "" {
		return nil, fmt.Errorf("pass netlify:<site-id-or-name>; `paasout sources apps netlify` lists them")
	}
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	site, err := s.site(ctx, c, id)
	if err != nil {
		return nil, err
	}
	envs, err := c.Env(ctx, site.AccountID, site.ID)
	if err != nil {
		return nil, err
	}
	forms, err := c.Forms(ctx, site.ID)
	if err != nil {
		return nil, err
	}
	splits, err := c.SplitTests(ctx, site.ID)
	if err != nil {
		return nil, err
	}
	spec := &Spec{Name: site.Name, ID: site.ID, Ref: ref, Extra: map[string]string{"netlify_api": "set"}}
	if b := site.BuildSettings; b != nil {
		spec.Command, spec.Publish, spec.Git = b.Cmd, b.Dir, gitFromBuild(b)
		if b.FunctionsDir != "" {
			spec.Extra["netlify_functions_dir"] = b.FunctionsDir
		}
	}
	if d := site.PublishedDeploy; d != nil {
		spec.Framework = d.Framework
		if f, ok := apiFrameworks[d.Framework]; ok {
			spec.Framework = f
		}
		var sched []string
		for _, f := range d.FunctionSchedules {
			sched = append(sched, f.Name+" ("+f.Cron+")")
		}
		if len(sched) > 0 {
			sort.Strings(sched)
			spec.Extra["netlify_scheduled"] = strings.Join(sched, ",")
		}
	}
	spec.Env = translateEnv(envs, spec.Extra)
	spec.Domains = translateDomains(site)
	var names []string
	for _, f := range forms {
		names = append(names, f.Name)
	}
	if len(names) > 0 {
		sort.Strings(names)
		spec.Extra["netlify_forms"] = strings.Join(names, ",")
	}
	for _, t := range splits {
		if t.Active {
			spec.Extra["netlify_split_test"] = "set"
		}
	}
	return Translate(spec)
}

// gitFromBuild turns the site's repository settings into a git source. Netlify builds every
// push to the production branch unless builds are stopped.
func gitFromBuild(b *BuildSettings) *model.GitSource {
	u := b.RepoURL
	if u == "" && b.RepoPath != "" && b.Provider == "github" {
		u = "https://github.com/" + b.RepoPath
	}
	g := gitinfo.Parse(u)
	if g == nil {
		return nil
	}
	g.Branch = b.RepoBranch
	if g.Branch == "" {
		g.Branch = "main"
	}
	g.DeployOnPush = !b.StopBuilds
	return g
}

// translateEnv keeps every variable with a production value as a secret PaaSOut reads at
// apply (names only in the model). Values marked secret can't be read back; values for other
// deploy contexts and scope limits are noted for the netlify-env-contexts rule.
func translateEnv(envs []EnvVar, extra map[string]string) []model.EnvVar {
	var out []model.EnvVar
	unreadable, contexts, scopes := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range envs {
		for _, v := range e.Values {
			if v.Context != "production" && v.Context != "all" {
				contexts[e.Key] = true
			}
		}
		if _, ok := e.Production(); !ok {
			continue
		}
		v := model.EnvVar{Key: e.Key, Secret: true, FromSource: !e.IsSecret, Scope: scopeOf(e.Scopes)}
		if e.IsSecret {
			unreadable[e.Key] = true
		}
		if len(e.Scopes) > 0 && len(e.Scopes) < 4 {
			scopes[e.Key+" ("+strings.Join(e.Scopes, ", ")+")"] = true
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	for k, set := range map[string]map[string]bool{"netlify_unreadable_env": unreadable, "netlify_env_contexts": contexts, "netlify_env_scopes": scopes} {
		if len(set) > 0 {
			extra[k] = joinSorted(set)
		}
	}
	return out
}

// scopeOf maps Netlify's scopes (builds, functions, runtime, post-processing; all when none)
// to when the variable is set on the server.
func scopeOf(scopes []string) model.EnvScope {
	if len(scopes) == 0 {
		return model.ScopeBoth
	}
	build, run := false, false
	for _, s := range scopes {
		switch s {
		case "builds":
			build = true
		default: // functions, runtime, post-processing: while the site runs
			run = true
		}
	}
	switch {
	case build && !run:
		return model.ScopeBuild
	case run && !build:
		return model.ScopeRuntime
	}
	return model.ScopeBoth
}

// translateDomains keeps the custom domain (primary) and its aliases; *.netlify.app is dropped.
func translateDomains(s *Site) []model.Domain {
	var out []model.Domain
	seen := map[string]bool{}
	for i, d := range append([]string{s.CustomDomain}, s.DomainAliases...) {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" || seen[d] || strings.HasSuffix(d, ".netlify.app") {
			continue
		}
		seen[d] = true
		out = append(out, model.Domain{Name: d, Primary: i == 0, Wildcard: strings.HasPrefix(d, "*.")})
	}
	if len(out) > 0 && !out[0].Primary {
		out[0].Primary = true
	}
	return out
}

// SecretValues reads the production values of the readable variables.
func (s *APISource) SecretValues(ctx context.Context, app *model.App) (map[string]string, error) {
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	if app.Source.ID == "" {
		return nil, fmt.Errorf("the app wasn't read from the Netlify API")
	}
	want := map[string]bool{}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			want[e.Key] = true
		}
	}
	site, err := c.Site(ctx, app.Source.ID)
	if err != nil {
		return nil, err
	}
	envs, err := c.Env(ctx, site.AccountID, site.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range envs {
		if !want[e.Key] || e.IsSecret {
			continue
		}
		if v, ok := e.Production(); ok {
			out[e.Key] = v.Value
		}
	}
	return out, nil
}

// List lists the sites the token can see.
func (s *APISource) List(ctx context.Context) ([]sources.AppRef, error) {
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	sites, err := c.Sites(ctx)
	if err != nil {
		return nil, err
	}
	var out []sources.AppRef
	for _, st := range sites {
		var detail []string
		if d := st.PublishedDeploy; d != nil && d.Framework != "" {
			detail = append(detail, d.Framework)
		}
		if b := st.BuildSettings; b != nil {
			if g := gitFromBuild(b); g != nil {
				detail = append(detail, g.Repo+"@"+g.Branch)
			}
		}
		if st.CustomDomain != "" {
			detail = append(detail, st.CustomDomain)
		}
		out = append(out, sources.AppRef{Ref: "netlify:" + st.ID, Name: st.Name, Detail: strings.Join(detail, ", ")})
	}
	return out, nil
}
