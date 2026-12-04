package render

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/heroku"
)

func init() { sources.Register(API{}) }

const tokenEnv = "RENDER_API_KEY"

const tokenHelp = "Create an API key in the Render Dashboard (Account Settings > API Keys), then export RENDER_API_KEY=... Render API keys can't be limited to read-only, so PaaSOut only ever sends GET requests with it."

// API reads services from the Render API: render:<service-id>, render:<service-name>, or
// several services as one app: render:<id-or-name>,<id-or-name>,...
type API struct {
	// BaseURL overrides https://api.render.com/v1 (tests).
	BaseURL string
	HTTP    *http.Client
}

func (API) Info() sources.Info {
	return sources.Info{
		Kind:      Kind,
		Name:      "render-api",
		Title:     "Render (API)",
		Refs:      []string{"render:<service-id>", "render:<service-name>", "render:<web-id>,<worker-id>,<cron-id> (several services as one app)"},
		TokenEnv:  []string{tokenEnv},
		TokenHelp: tokenHelp,
		Secrets:   "Every Render env var is treated as a secret (Render doesn't mark which are); their values are read from Render at apply time and go straight to the server.",
		Prefix:    "render",
	}
}

func (API) Match(ref string) bool {
	return strings.HasPrefix(ref, "render:") && len(ref) > len("render:")
}

type apiService struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Type              string `json:"type"`
	Repo              string `json:"repo"`
	Branch            string `json:"branch"`
	RootDir           string `json:"rootDir"`
	AutoDeploy        string `json:"autoDeploy"`
	AutoDeployTrigger string `json:"autoDeployTrigger"`
	ImagePath         string `json:"imagePath"`
	Suspended         string `json:"suspended"`
	ServiceDetails    struct {
		Env             string `json:"env"`
		Runtime         string `json:"runtime"`
		Plan            string `json:"plan"`
		Region          string `json:"region"`
		HealthCheckPath string `json:"healthCheckPath"`
		Schedule        string `json:"schedule"`
		URL             string `json:"url"`
		BuildCommand    string `json:"buildCommand"` // static sites
		PublishPath     string `json:"publishPath"`  // static sites
		NumInstances    int    `json:"numInstances"`
		Autoscaling     *struct {
			Enabled bool `json:"enabled"`
			Min     int  `json:"min"`
			Max     int  `json:"max"`
		} `json:"autoscaling"`
		Disk *struct {
			Name      string `json:"name"`
			MountPath string `json:"mountPath"`
			SizeGB    int    `json:"sizeGB"`
		} `json:"disk"`
		OpenPorts []struct {
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
		} `json:"openPorts"`
		EnvSpecificDetails struct {
			DockerCommand    string `json:"dockerCommand"`
			DockerContext    string `json:"dockerContext"`
			DockerfilePath   string `json:"dockerfilePath"`
			BuildCommand     string `json:"buildCommand"`
			StartCommand     string `json:"startCommand"`
			PreDeployCommand string `json:"preDeployCommand"`
		} `json:"envSpecificDetails"`
		Previews *struct {
			Generation string `json:"generation"`
		} `json:"previews"`
		PullRequestPreviewsEnabled string `json:"pullRequestPreviewsEnabled"`
	} `json:"serviceDetails"`
}

var apiTypes = map[string]string{"web_service": "web", "private_service": "pserv", "background_worker": "worker",
	"cron_job": "cron", "static_site": "static"}

var serviceIDRe = regexp.MustCompile(`^(srv|crn)-[a-z0-9]+$`)

func (s API) Load(ctx context.Context, ref string) (*model.App, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	svcs, err := c.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	var models []service
	var ids []string
	for _, as := range svcs {
		sv, err := c.toService(ctx, as)
		if err != nil {
			return nil, err
		}
		models = append(models, sv)
		ids = append(ids, as.ID)
	}
	app := buildApp(svcs[0].Name, "render:"+strings.Join(ids, ","), models)
	app.Source.ID = strings.Join(ids, ",")
	app.Region = svcs[0].ServiceDetails.Region
	app.Extra["live"] = "1"
	for _, as := range svcs {
		if as.Suspended == "suspended" {
			app.Extra["suspended"] = appendList(app.Extra["suspended"], as.Name)
		}
	}
	return app, nil
}

// resolve turns the reference into services: ids directly, names through the list filter.
func (c *client) resolve(ctx context.Context, ref string) ([]apiService, error) {
	var out []apiService
	for _, want := range strings.Split(strings.TrimPrefix(ref, "render:"), ",") {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		if serviceIDRe.MatchString(want) {
			var s apiService
			if err := c.get(ctx, "/services/"+url.PathEscape(want), &s); err != nil {
				return nil, err
			}
			out = append(out, s)
			continue
		}
		var page []struct {
			Service apiService `json:"service"`
		}
		if err := c.get(ctx, "/services?limit=100&name="+url.QueryEscape(want), &page); err != nil {
			return nil, err
		}
		var match []apiService
		for _, p := range page {
			if p.Service.Name == want {
				match = append(match, p.Service)
			}
		}
		switch len(match) {
		case 0:
			return nil, fmt.Errorf("no Render service named %q (`paasout sources apps render` lists them)", want)
		case 1:
			out = append(out, match[0])
		default:
			var ids []string
			for _, m := range match {
				ids = append(ids, m.ID)
			}
			return nil, fmt.Errorf("several Render services are named %q (%s): pass the id", want, strings.Join(ids, ", "))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no Render service in %q", ref)
	}
	return out, nil
}

func (c *client) toService(ctx context.Context, as apiService) (service, error) {
	d := as.ServiceDetails
	typ := apiTypes[as.Type]
	if typ == "" {
		typ = as.Type
	}
	rt := d.Runtime
	if rt == "" {
		rt = d.Env
	}
	es := d.EnvSpecificDetails
	sv := service{ID: as.ID, Name: as.Name, Type: typ, Runtime: rt, RootDir: as.RootDir,
		DockerfilePath: es.DockerfilePath, DockerContext: es.DockerContext, DockerCommand: es.DockerCommand,
		BuildCommand: es.BuildCommand, StartCommand: es.StartCommand, PreDeployCommand: es.PreDeployCommand,
		HealthCheckPath: d.HealthCheckPath, Plan: d.Plan, Instances: d.NumInstances, Schedule: d.Schedule,
		Image: as.ImagePath,
		Previews: d.PullRequestPreviewsEnabled == "yes" ||
			(d.Previews != nil && d.Previews.Generation != "" && d.Previews.Generation != "off")}
	if typ == "static" {
		sv.BuildCommand, sv.PublishPath = d.BuildCommand, d.PublishPath
	}
	if d.Autoscaling != nil && d.Autoscaling.Enabled {
		sv.Scale = &model.Range{Min: d.Autoscaling.Min, Max: d.Autoscaling.Max}
	}
	if d.Disk != nil {
		sv.Disk = &model.Volume{Name: d.Disk.Name, Path: d.Disk.MountPath, SizeGB: d.Disk.SizeGB}
	}
	for _, p := range d.OpenPorts {
		if p.Port > 0 && (p.Protocol == "" || strings.EqualFold(p.Protocol, "tcp")) {
			sv.Port = p.Port
			break
		}
	}
	if rt != "image" {
		sv.Git = heroku.GitSource(as.Repo, as.Branch)
		if sv.Git == nil {
			return sv, fmt.Errorf("Render service %s has no repository the server can build from (repo %q)", as.Name, as.Repo)
		}
		sv.Git.DeployOnPush = as.AutoDeployTrigger == "commit" || as.AutoDeployTrigger == "checksPass" ||
			(as.AutoDeployTrigger == "" && as.AutoDeploy == "yes")
	}
	keys, err := c.envKeys(ctx, as.ID)
	if err != nil {
		return sv, err
	}
	for _, k := range keys {
		sv.Env = append(sv.Env, model.EnvVar{Key: k, Secret: true, Scope: model.ScopeBoth, FromSource: true})
	}
	if typ == "web" || typ == "static" {
		var page []struct {
			CustomDomain struct {
				Name string `json:"name"`
			} `json:"customDomain"`
			Cursor string `json:"cursor"`
		}
		if err := c.get(ctx, "/services/"+url.PathEscape(as.ID)+"/custom-domains?limit=100", &page); err != nil {
			return sv, err
		}
		for _, p := range page {
			sv.Domains = append(sv.Domains, p.CustomDomain.Name)
		}
	}
	return sv, nil
}

// envKeys returns the names of a service's own variables and those of the environment groups
// linked to it.
func (c *client) envKeys(ctx context.Context, id string) ([]string, error) {
	vals, err := c.envValues(ctx, id)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

type envGroup struct {
	ID           string `json:"id"`
	ServiceLinks []struct {
		ID string `json:"id"`
	} `json:"serviceLinks"`
}

// envGroups lists every environment group of the workspace, a page of 100 at a time: the next
// page starts at the last item's cursor (a sibling of the item, or of a wrapped envGroup). A full
// page without a cursor is an error, so groups are never silently left out.
func (c *client) envGroups(ctx context.Context) ([]envGroup, error) {
	var out []envGroup
	cursor := ""
	for i := 0; i < 1000; i++ {
		p := "/env-groups?limit=100"
		if cursor != "" {
			p += "&cursor=" + url.QueryEscape(cursor)
		}
		var page []struct {
			envGroup
			EnvGroup *envGroup `json:"envGroup"`
			Cursor   string    `json:"cursor"`
		}
		if err := c.get(ctx, p, &page); err != nil {
			return nil, err
		}
		for _, g := range page {
			if g.EnvGroup != nil {
				g.envGroup = *g.EnvGroup
			}
			out = append(out, g.envGroup)
		}
		if len(page) < 100 {
			return out, nil
		}
		if cursor = page[len(page)-1].Cursor; cursor == "" {
			return nil, fmt.Errorf("Render API: more than 100 environment groups and no cursor to read the rest")
		}
	}
	return nil, fmt.Errorf("Render API: too many environment groups to read")
}

// envValues reads a service's variables: linked environment groups first, the service's own
// variables override them.
func (c *client) envValues(ctx context.Context, id string) (map[string]string, error) {
	out := map[string]string{}
	groups, err := c.envGroups(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		linked := false
		for _, l := range g.ServiceLinks {
			linked = linked || l.ID == id
		}
		if !linked {
			continue
		}
		var full struct {
			EnvVars []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"envVars"`
		}
		if err := c.get(ctx, "/env-groups/"+url.PathEscape(g.ID), &full); err != nil {
			return nil, err
		}
		for _, e := range full.EnvVars {
			out[e.Key] = e.Value
		}
	}
	cursor := ""
	for i := 0; i < 100; i++ {
		p := "/services/" + url.PathEscape(id) + "/env-vars?limit=100"
		if cursor != "" {
			p += "&cursor=" + url.QueryEscape(cursor)
		}
		var page []struct {
			EnvVar struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"envVar"`
			Cursor string `json:"cursor"`
		}
		if err := c.get(ctx, p, &page); err != nil {
			return nil, err
		}
		for _, e := range page {
			out[e.EnvVar.Key] = e.EnvVar.Value
		}
		if len(page) < 100 {
			break
		}
		cursor = page[len(page)-1].Cursor
	}
	return out, nil
}

// SecretValues reads every variable of the app's services. Called only at apply; values go
// straight to the server. A key set to different values on two services can't share the app's
// one secrets file, so that's an error naming the key.
func (s API) SecretValues(ctx context.Context, app *model.App) (map[string]string, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			want[e.Key] = true
		}
	}
	out := map[string]string{}
	for _, id := range strings.Split(app.Source.ID, ",") {
		if id == "" {
			continue
		}
		vals, err := c.envValues(ctx, id)
		if err != nil {
			return nil, err
		}
		for k, v := range vals {
			if !want[k] {
				continue
			}
			if old, ok := out[k]; ok && old != v {
				return nil, fmt.Errorf("%s differs between the app's Render services; put the value to use in --env-file", k)
			}
			out[k] = v
		}
	}
	return out, nil
}

// List lists the account's services.
func (s API) List(ctx context.Context) ([]sources.AppRef, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	var out []sources.AppRef
	cursor := ""
	for i := 0; i < 100; i++ {
		p := "/services?limit=100&includePreviews=false"
		if cursor != "" {
			p += "&cursor=" + url.QueryEscape(cursor)
		}
		var page []struct {
			Service apiService `json:"service"`
			Cursor  string     `json:"cursor"`
		}
		if err := c.get(ctx, p, &page); err != nil {
			return nil, err
		}
		for _, e := range page {
			sv := e.Service
			detail := []string{apiTypes[sv.Type]}
			if sv.ServiceDetails.Region != "" {
				detail = append(detail, sv.ServiceDetails.Region)
			}
			if sv.ServiceDetails.URL != "" {
				detail = append(detail, sv.ServiceDetails.URL)
			}
			if sv.Suspended == "suspended" {
				detail = append(detail, "suspended")
			}
			out = append(out, sources.AppRef{Ref: "render:" + sv.ID, Name: sv.Name, Detail: strings.Join(detail, "  ")})
		}
		if len(page) < 100 {
			break
		}
		cursor = page[len(page)-1].Cursor
	}
	return out, nil
}

// ---- client ----

// TokenError is a missing or refused API key; Hint says how to get one.
type TokenError struct{ Msg string }

func (e *TokenError) Error() string { return e.Msg }

// Hint says how to create a key.
func (e *TokenError) Hint() string { return tokenHelp + " PaaSOut never prints it." }

type client struct {
	base, token string
	http        *http.Client
}

func (s API) client() (*client, error) {
	tok := os.Getenv(tokenEnv)
	if tok == "" {
		return nil, &TokenError{Msg: "no Render API key: set RENDER_API_KEY"}
	}
	base := s.BaseURL
	if base == "" {
		base = "https://api.render.com/v1"
	}
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &client{base: strings.TrimRight(base, "/"), token: tok, http: hc}, nil
}

func (c *client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "paasout")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Render API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		short, _, _ := strings.Cut(path, "?")
		switch resp.StatusCode {
		case 401, 403:
			return &TokenError{Msg: fmt.Sprintf("Render refused the API key in RENDER_API_KEY (%d): %s; check it's valid and belongs to the workspace that owns the service", resp.StatusCode, e.Message)}
		case 404:
			return fmt.Errorf("Render API: %s not found", short)
		}
		return fmt.Errorf("Render API GET %s: %s %s", short, strconv.Itoa(resp.StatusCode), e.Message)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("Render API GET %s: unexpected response", path)
	}
	return nil
}
