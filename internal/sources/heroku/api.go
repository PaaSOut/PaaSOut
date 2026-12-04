package heroku

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
)

func init() { sources.Register(API{}) }

const tokenEnv = "HEROKU_API_KEY"

const tokenHelp = "Create a token with `heroku authorizations:create --scope read,read-protected -d paasout` (read-protected is what lets it read config vars; Account settings > API Key works too but has full access), then export HEROKU_API_KEY=..."

// API reads a live app from the Heroku Platform API.
//
// Refs: heroku:<app> or heroku:<app>@<repo>[#branch]. The Platform API doesn't say where an
// app's code lives (git push to Heroku, or a GitHub integration the public API doesn't expose),
// so the repository comes from the reference; without one the app is still analyzed, but a
// blocker (heroku-repo-unknown) asks for it before apply. Analyzing the local checkout instead
// (a directory with app.json/Procfile) reads the repo from its git remote.
type API struct {
	// BaseURL overrides https://api.heroku.com (tests).
	BaseURL string
	HTTP    *http.Client
}

func (API) Info() sources.Info {
	return sources.Info{
		Kind:  Kind,
		Name:  "heroku-api",
		Title: "Heroku (Platform API)",
		Refs: []string{"heroku:<app-name>", "heroku:<app-name>@<owner>/<repo>#<branch> (GitHub)",
			"heroku:<app-name>@https://gitlab.com/acme/app.git#main"},
		TokenEnv:  []string{tokenEnv},
		TokenHelp: tokenHelp,
		Secrets:   "Config var values are read from Heroku at apply time and go straight to the server; reports show names only.",
		Prefix:    "heroku",
	}
}

func (API) Match(ref string) bool {
	return strings.HasPrefix(ref, "heroku:") && len(ref) > len("heroku:")
}

// ParseRef splits heroku:<app>[@<repo>[#branch]].
func ParseRef(ref string) (app, repo, branch string) {
	rest := strings.TrimPrefix(ref, "heroku:")
	app, repo, _ = strings.Cut(rest, "@") // app names can't contain @
	if i := strings.LastIndex(repo, "#"); i >= 0 {
		repo, branch = repo[:i], repo[i+1:]
	}
	return app, repo, branch
}

type herokuApp struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	GitURL string `json:"git_url"`
	WebURL string `json:"web_url"`
	Region struct {
		Name string `json:"name"`
	} `json:"region"`
	Stack struct {
		Name string `json:"name"`
	} `json:"stack"`
	BuildStack struct {
		Name string `json:"name"`
	} `json:"build_stack"`
}

type formation struct {
	Type     string `json:"type"`
	Quantity int    `json:"quantity"`
	Size     string `json:"size"`
	Command  string `json:"command"`
	DynoSize *struct {
		Name string `json:"name"`
	} `json:"dyno_size"`
}

type apiAddon struct {
	Name         string `json:"name"`
	AddonService struct {
		Name string `json:"name"`
	} `json:"addon_service"`
	Plan struct {
		Name string `json:"name"`
	} `json:"plan"`
	ConfigVars []string `json:"config_vars"`
}

type domain struct {
	Hostname string `json:"hostname"`
	Kind     string `json:"kind"`
}

type buildpackInstallation struct {
	Ordinal   int `json:"ordinal"`
	Buildpack struct {
		URL  string `json:"url"`
		Name string `json:"name"`
	} `json:"buildpack"`
}

type release struct {
	Version int  `json:"version"`
	Current bool `json:"current"`
	Slug    *struct {
		ID string `json:"id"`
	} `json:"slug"`
	Status string `json:"status"`
}

type slug struct {
	Commit       string            `json:"commit"`
	ProcessTypes map[string]string `json:"process_types"`
}

func (s API) Load(ctx context.Context, ref string) (*model.App, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	name, repo, branch := ParseRef(ref)
	p := "/apps/" + url.PathEscape(name)
	var ha herokuApp
	if err := c.get(ctx, p, &ha); err != nil {
		return nil, err
	}
	var forms []formation
	if err := c.list(ctx, p+"/formation", &forms); err != nil {
		return nil, err
	}
	keys, err := c.configKeys(ctx, p)
	if err != nil {
		return nil, err
	}
	var addons []apiAddon
	if err := c.list(ctx, p+"/addons", &addons); err != nil {
		return nil, err
	}
	var domains []domain
	if err := c.list(ctx, p+"/domains", &domains); err != nil {
		return nil, err
	}
	var bps []buildpackInstallation
	if err := c.list(ctx, p+"/buildpack-installations", &bps); err != nil {
		return nil, err
	}
	sl := c.currentSlug(ctx, p) // nil for container-stack apps

	app := &model.App{
		Name:   ha.Name,
		Source: model.Origin{Kind: Kind, Ref: "heroku:" + ha.Name, ID: ha.ID},
		Region: ha.Region.Name,
		Extra:  map[string]string{"live": "1", "stack": ha.Stack.Name},
	}
	build := model.Build{}
	if g := GitSource(repo, branch); g != nil {
		build.Git = g
	} else {
		// Heroku's own git repo: right code, but cloning it needs a Heroku API key on the server.
		build.Git = &model.GitSource{Provider: "heroku", Repo: ha.Name, URL: ha.GitURL, Branch: "main"}
		app.Extra["needs_repo"] = "1"
	}
	// Heroku's GitHub auto-deploys aren't in its Platform API.
	build.Git.DeployOnPushUnknown = true
	if ha.Stack.Name == "container" {
		// heroku.yml isn't readable from the API: assume a Dockerfile at the repo root.
		build.Dockerfile = "Dockerfile"
		app.Extra["container_stack"] = "1"
	} else {
		sort.Slice(bps, func(i, j int) bool { return bps[i].Ordinal < bps[j].Ordinal })
		var names []string
		for _, b := range bps {
			n := b.Buildpack.Name
			if n == "" {
				n = b.Buildpack.URL
			}
			names = append(names, n)
		}
		build.Buildpack = strings.Join(names, ",")
	}
	if sl != nil && sl.Commit != "" {
		app.Extra["commit"] = sl.Commit
	}

	var procs []process
	seen := map[string]bool{}
	for _, f := range forms {
		size := f.Size
		if f.DynoSize != nil && f.DynoSize.Name != "" {
			size = f.DynoSize.Name
		}
		cmd := f.Command
		if sl != nil && cmd == "" {
			cmd = sl.ProcessTypes[f.Type]
		}
		procs = append(procs, process{Type: f.Type, Command: cmd, Quantity: f.Quantity, Size: size, Build: build})
		seen[f.Type] = true
	}
	if sl != nil && sl.ProcessTypes["release"] != "" && !seen["release"] {
		procs = append(procs, process{Type: "release", Command: sl.ProcessTypes["release"], Build: build})
	}
	components(app, procs)
	if len(app.Components) == 0 {
		return nil, fmt.Errorf("Heroku app %s has no running process types (its formation is empty or scaled to 0)", ha.Name)
	}

	var as []addon
	for _, a := range addons {
		as = append(as, addon{Service: a.AddonService.Name, Plan: a.Plan.Name, Name: a.Name, Vars: a.ConfigVars})
	}
	applyAddons(app, as)

	// Every config var is a secret the source reads itself at apply.
	for _, k := range keys {
		app.Env = append(app.Env, model.EnvVar{Key: k, Secret: true, Scope: model.ScopeBoth, FromSource: true})
	}
	for _, d := range domains {
		if d.Kind == "custom" {
			app.Domains = append(app.Domains, model.Domain{Name: d.Hostname, Wildcard: strings.HasPrefix(d.Hostname, "*.")})
		}
	}
	if len(app.Domains) > 0 {
		app.Domains[0].Primary = true
	}
	return app, nil
}

// SecretValues reads the app's config var values. Called only at apply; values go straight to
// the server.
func (s API) SecretValues(ctx context.Context, app *model.App) (map[string]string, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	id := app.Source.ID
	if id == "" {
		id, _, _ = ParseRef(app.Source.Ref)
	}
	var vars map[string]*string
	if err := c.get(ctx, "/apps/"+url.PathEscape(id)+"/config-vars", &vars); err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			want[e.Key] = true
		}
	}
	out := map[string]string{}
	for k, v := range vars {
		if want[k] && v != nil {
			out[k] = *v
		}
	}
	return out, nil
}

// List lists the account's apps.
func (s API) List(ctx context.Context) ([]sources.AppRef, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	var apps []herokuApp
	if err := c.list(ctx, "/apps", &apps); err != nil {
		return nil, err
	}
	var out []sources.AppRef
	for _, a := range apps {
		detail := strings.TrimSpace(a.Region.Name + "  " + a.Stack.Name + "  " + a.WebURL)
		out = append(out, sources.AppRef{Ref: "heroku:" + a.Name, Name: a.Name, Detail: detail})
	}
	return out, nil
}

// ---- client ----

// TokenError is a missing or refused token; Hint says how to get one.
type TokenError struct{ Msg string }

func (e *TokenError) Error() string { return e.Msg }

// Hint says how to create a token.
func (e *TokenError) Hint() string { return tokenHelp + " PaaSOut never prints it." }

type client struct {
	base, token string
	http        *http.Client
}

func (s API) client() (*client, error) {
	tok := os.Getenv(tokenEnv)
	if tok == "" {
		return nil, &TokenError{Msg: "no Heroku token: set HEROKU_API_KEY"}
	}
	base := s.BaseURL
	if base == "" {
		base = "https://api.heroku.com"
	}
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &client{base: strings.TrimRight(base, "/"), token: tok, http: hc}, nil
}

// do performs a GET and returns the body and the Next-Range header (on 206).
func (c *client) do(ctx context.Context, path, rng string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/vnd.heroku+json; version=3")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "paasout")
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("Heroku API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		switch resp.StatusCode {
		case 401, 403:
			return nil, "", &TokenError{Msg: fmt.Sprintf("Heroku refused the token in HEROKU_API_KEY (%d %s): %s; it needs read access to the app (scope read-protected for config vars)", resp.StatusCode, e.ID, e.Message)}
		case 404:
			return nil, "", fmt.Errorf("Heroku API: %s not found (%s); check the app name with `paasout sources apps heroku`", path, e.Message)
		}
		return nil, "", fmt.Errorf("Heroku API GET %s: %d %s", path, resp.StatusCode, e.Message)
	}
	next := ""
	if resp.StatusCode == http.StatusPartialContent {
		next = resp.Header.Get("Next-Range")
	}
	return data, next, nil
}

func (c *client) get(ctx context.Context, path string, out any) error {
	data, _, err := c.do(ctx, path, "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("Heroku API GET %s: unexpected response", path)
	}
	return nil
}

// list follows Range/Next-Range paging and appends every page into out (a pointer to a slice).
func (c *client) list(ctx context.Context, path string, out any) error {
	var all []json.RawMessage
	rng := ""
	for i := 0; i < 100; i++ {
		data, next, err := c.do(ctx, path, rng)
		if err != nil {
			return err
		}
		var page []json.RawMessage
		if err := json.Unmarshal(data, &page); err != nil {
			return fmt.Errorf("Heroku API GET %s: unexpected response", path)
		}
		all = append(all, page...)
		if next == "" {
			break
		}
		rng = next
	}
	joined, _ := json.Marshal(all)
	return json.Unmarshal(joined, out)
}

// configKeys returns the config var names, dropping the values as soon as they're read.
func (c *client) configKeys(ctx context.Context, appPath string) ([]string, error) {
	var vars map[string]json.RawMessage
	if err := c.get(ctx, appPath+"/config-vars", &vars); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// currentSlug returns the slug of the current release (its process_types include the release
// phase command), or nil when there's none (container apps) or it can't be read.
func (c *client) currentSlug(ctx context.Context, appPath string) *slug {
	data, _, err := c.do(ctx, appPath+"/releases", "version ..; order=desc, max=20")
	if err != nil {
		return nil
	}
	var rs []release
	if json.Unmarshal(data, &rs) != nil {
		return nil
	}
	for _, r := range rs {
		if r.Current && r.Slug != nil && r.Slug.ID != "" {
			var s slug
			if c.get(ctx, appPath+"/slugs/"+url.PathEscape(r.Slug.ID), &s) != nil {
				return nil
			}
			return &s
		}
	}
	return nil
}
