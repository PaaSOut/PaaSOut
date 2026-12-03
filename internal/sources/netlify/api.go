// Package netlify reads Netlify sites: from the API (netlify:<site-id-or-name>), and from a
// netlify.toml in a repo. A static site becomes a static site; Next.js and other server
// frameworks become a Node service built with buildpacks and started with npm start, as for
// Vercel. Netlify Functions, Edge Functions, Forms, Identity and the like are flagged.
//
// Docs followed:
//   - API: https://docs.netlify.com/api/get-started/ (base https://api.netlify.com/api/v1,
//     Authorization: Bearer, ?page / ?per_page up to 100 with a Link rel="next" header)
//   - OpenAPI reference: https://open-api.netlify.com/ (swagger.json 2.65.0):
//     getSite GET /sites/{site_id}, listSites GET /sites (name, filter, page, per_page),
//     getEnvVars GET /accounts/{account_id}/env?site_id=, listSiteForms GET /sites/{site_id}/forms,
//     GET /sites/{site_id}/traffic_splits (a site's split tests), error {code, message}
//   - netlify.toml: https://docs.netlify.com/build/configure-builds/file-based-configuration/
//   - Redirects and proxies: https://docs.netlify.com/manage/routing/redirects/rewrites-proxies/
//   - Scheduled functions: https://docs.netlify.com/build/functions/scheduled-functions/
//   - Edge Functions declarations: https://docs.netlify.com/build/edge-functions/declarations/
//   - Environment variables (scopes, contexts, secret values):
//     https://docs.netlify.com/build/environment-variables/overview/,
//     read-only build variables: https://docs.netlify.com/build/configure-builds/environment-variables/
package netlify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// TokenEnv is the personal access token variable (the Netlify CLI reads the same one).
const TokenEnv = "NETLIFY_AUTH_TOKEN"

// Client is a minimal, read-only API client.
type Client struct {
	Token   string
	BaseURL string // default https://api.netlify.com/api/v1
	HTTP    *http.Client
}

// NewClient reads the token from the environment.
func NewClient(baseURL string) (*Client, error) {
	tok := strings.TrimSpace(os.Getenv(TokenEnv))
	if tok == "" {
		return nil, fmt.Errorf("set %s to read Netlify sites (create a personal access token under User settings > Applications > Personal access tokens)", TokenEnv)
	}
	return &Client{Token: tok, BaseURL: baseURL}, nil
}

// APIError is a non-2xx answer ({"code", "message"}).
type APIError struct {
	Status  int
	Path    string
	Message string
}

func (e *APIError) Error() string {
	switch e.Status {
	case 401, 403:
		return fmt.Sprintf("Netlify refused the token in %s (%d): %s", TokenEnv, e.Status, e.Message)
	case 404:
		return fmt.Sprintf("Netlify: %s not found (is the site in a team the token's user belongs to?)", e.Path)
	}
	return fmt.Sprintf("Netlify API %s: %d %s", e.Path, e.Status, e.Message)
}

// Hint says how to fix it.
func (e *APIError) Hint() string {
	if e.Status == 401 || e.Status == 403 {
		return "create a personal access token under User settings > Applications > Personal access tokens and export it as " + TokenEnv
	}
	return ""
}

// get reads one page; next reports a Link rel="next" header.
func (c *Client) get(ctx context.Context, p string, q url.Values, out any) (next bool, err error) {
	base := c.BaseURL
	if base == "" {
		base = "https://api.netlify.com/api/v1"
	}
	u := base + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("Netlify API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		return false, &APIError{Status: resp.StatusCode, Path: p, Message: e.Message}
	}
	return strings.Contains(resp.Header.Get("Link"), `rel="next"`), json.Unmarshal(data, out)
}

// getAll reads every page of a list.
func getAll[T any](ctx context.Context, c *Client, p string, q url.Values) ([]T, error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("per_page", "100")
	var all []T
	for page := 1; page <= 50; page++ {
		q.Set("page", fmt.Sprint(page))
		var items []T
		next, err := c.get(ctx, p, q, &items)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if !next || len(items) == 0 {
			break
		}
	}
	return all, nil
}

// Site is GET /sites/{site_id} (and an item of GET /sites).
type Site struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	AccountID       string         `json:"account_id"`
	CustomDomain    string         `json:"custom_domain"`
	DomainAliases   []string       `json:"domain_aliases"`
	BuildSettings   *BuildSettings `json:"build_settings"`
	PublishedDeploy *struct {
		Framework         string     `json:"framework"`
		FunctionSchedules []Schedule `json:"function_schedules"`
	} `json:"published_deploy"`
}

// BuildSettings is the site's repository and build settings (the API's repoInfo).
type BuildSettings struct {
	Provider     string `json:"provider"`
	RepoPath     string `json:"repo_path"` // owner/name
	RepoURL      string `json:"repo_url"`
	RepoBranch   string `json:"repo_branch"`
	Dir          string `json:"dir"` // publish directory
	Cmd          string `json:"cmd"`
	FunctionsDir string `json:"functions_dir"`
	StopBuilds   bool   `json:"stop_builds"`
}

// Schedule is a scheduled function of the published deploy.
type Schedule struct {
	Name string `json:"name"`
	Cron string `json:"cron"`
}

// EnvVar is one environment variable (getEnvVars).
type EnvVar struct {
	Key      string     `json:"key"`
	Scopes   []string   `json:"scopes"` // builds, functions, runtime, post-processing (all when empty)
	Values   []EnvValue `json:"values"`
	IsSecret bool       `json:"is_secret"`
}

// EnvValue is a variable's value in one deploy context.
type EnvValue struct {
	ID               string `json:"id"`
	Value            string `json:"value"`
	Context          string `json:"context"` // all, dev, dev-server, branch-deploy, deploy-preview, production, branch
	ContextParameter string `json:"context_parameter"`
}

// Production is the value production deploys get: the production context's, else all's.
func (e EnvVar) Production() (EnvValue, bool) {
	var all *EnvValue
	for i, v := range e.Values {
		switch v.Context {
		case "production":
			return v, true
		case "all":
			all = &e.Values[i]
		}
	}
	if all != nil {
		return *all, true
	}
	return EnvValue{}, false
}

// Form is a Netlify Form the site collects submissions for.
type Form struct {
	Name  string   `json:"name"`
	Paths []string `json:"paths"`
}

// SplitTest is a split test (branch-based traffic split).
type SplitTest struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Active bool   `json:"active"`
}

// Site reads a site by id.
func (c *Client) Site(ctx context.Context, id string) (*Site, error) {
	var s Site
	_, err := c.get(ctx, "/sites/"+url.PathEscape(id), nil, &s)
	return &s, err
}

// SiteByName finds a site by its exact name (listSites' name filter, then an exact match).
func (c *Client) SiteByName(ctx context.Context, name string) (*Site, error) {
	sites, err := getAll[Site](ctx, c, "/sites", url.Values{"name": {name}, "filter": {"all"}})
	if err != nil {
		return nil, err
	}
	for i := range sites {
		if sites[i].Name == name {
			return &sites[i], nil
		}
	}
	return nil, &APIError{Status: 404, Path: "site " + name}
}

// Sites lists every site the token can see.
func (c *Client) Sites(ctx context.Context) ([]Site, error) {
	return getAll[Site](ctx, c, "/sites", url.Values{"filter": {"all"}})
}

// Env lists the variables set on the site (not the team's shared ones).
func (c *Client) Env(ctx context.Context, accountID, siteID string) ([]EnvVar, error) {
	var out []EnvVar
	_, err := c.get(ctx, "/accounts/"+url.PathEscape(accountID)+"/env", url.Values{"site_id": {siteID}}, &out)
	return out, err
}

// Forms lists the site's forms.
func (c *Client) Forms(ctx context.Context, siteID string) ([]Form, error) {
	var out []Form
	_, err := c.get(ctx, "/sites/"+url.PathEscape(siteID)+"/forms", nil, &out)
	return out, err
}

// SplitTests lists the site's split tests.
func (c *Client) SplitTests(ctx context.Context, siteID string) ([]SplitTest, error) {
	var out []SplitTest
	_, err := c.get(ctx, "/sites/"+url.PathEscape(siteID)+"/traffic_splits", nil, &out)
	return out, err
}
