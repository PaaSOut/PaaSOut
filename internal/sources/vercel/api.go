// Package vercel reads Vercel projects: from the REST API (vercel:<project-id-or-name>), and
// from a vercel.json in a repo. A static framework becomes a static site; Next.js and other
// server frameworks become a Node service built with buildpacks and started with npm start.
//
// Docs followed:
//   - REST API: https://vercel.com/docs/rest-api (Authorization: Bearer, teamId query)
//   - Projects: https://vercel.com/docs/rest-api/projects/find-a-project-by-id-or-name (GET /v9/projects/{idOrName}),
//     https://vercel.com/docs/rest-api/projects/retrieve-a-list-of-projects (GET /v10/projects)
//   - Env: https://vercel.com/docs/rest-api/projects/retrieve-the-environment-variables-of-a-project-by-id-or-name
//     (GET /v10/projects/{idOrName}/env),
//     https://vercel.com/docs/rest-api/projects/retrieve-the-decrypted-value-of-an-environment-variable-of-a-project-by-id
//     (GET /v1/projects/{idOrName}/env/{id})
//   - Domains: https://vercel.com/docs/rest-api/projects/retrieve-project-domains (GET /v9/projects/{idOrName}/domains)
//   - Errors: https://vercel.com/docs/rest-api/errors
//   - vercel.json: https://vercel.com/docs/project-configuration
//   - Cron jobs: https://vercel.com/docs/cron-jobs, https://vercel.com/docs/cron-jobs/manage-cron-jobs
//   - System env vars: https://vercel.com/docs/environment-variables/system-environment-variables
//   - Sensitive env vars: https://vercel.com/docs/environment-variables/sensitive-environment-variables
//   - Frameworks: https://vercel.com/docs/frameworks
package vercel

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

// Token variables.
const (
	TokenEnv  = "VERCEL_TOKEN"
	TeamIDEnv = "VERCEL_TEAM_ID"
)

// Client is a minimal, read-only REST client.
type Client struct {
	Token   string
	TeamID  string
	BaseURL string // default https://api.vercel.com
	HTTP    *http.Client
}

// NewClient reads the token and team from the environment.
func NewClient(baseURL string) (*Client, error) {
	tok := strings.TrimSpace(os.Getenv(TokenEnv))
	if tok == "" {
		return nil, fmt.Errorf("set %s to read Vercel projects (create one under Account Settings > Tokens); set %s too for a team's projects", TokenEnv, TeamIDEnv)
	}
	return &Client{Token: tok, TeamID: strings.TrimSpace(os.Getenv(TeamIDEnv)), BaseURL: baseURL}, nil
}

// APIError is a non-2xx answer ({"error": {"code", "message"}}).
type APIError struct {
	Status  int
	Path    string
	Code    string
	Message string
}

func (e *APIError) Error() string {
	switch e.Status {
	case 401, 403:
		return fmt.Sprintf("Vercel refused the token in %s (%d %s): %s", TokenEnv, e.Status, e.Code, e.Message)
	case 404:
		return fmt.Sprintf("Vercel: %s not found (for a team's project, set %s)", e.Path, TeamIDEnv)
	}
	return fmt.Sprintf("Vercel API %s: %d %s", e.Path, e.Status, e.Message)
}

// Hint says how to fix it.
func (e *APIError) Hint() string {
	if e.Status == 401 || e.Status == 403 {
		return "create a token under Account Settings > Tokens scoped to the project's team, export it as " + TokenEnv + ", and set " + TeamIDEnv + " for team projects"
	}
	return ""
}

func (c *Client) get(ctx context.Context, p string, q url.Values, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.vercel.com"
	}
	if q == nil {
		q = url.Values{}
	}
	if c.TeamID != "" {
		q.Set("teamId", c.TeamID)
	}
	u := base + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Vercel API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Path: p, Code: e.Error.Code, Message: e.Error.Message}
	}
	return json.Unmarshal(data, out)
}

// Project is GET /v9/projects/{idOrName}.
type Project struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Framework       *string `json:"framework"`
	RootDirectory   *string `json:"rootDirectory"`
	BuildCommand    *string `json:"buildCommand"`
	InstallCommand  *string `json:"installCommand"`
	OutputDirectory *string `json:"outputDirectory"`
	NodeVersion     string  `json:"nodeVersion"`
	Link            *Link   `json:"link"`
	Crons           *struct {
		Definitions []Cron `json:"definitions"`
	} `json:"crons"`
	ServerlessFunctionRegion string `json:"serverlessFunctionRegion"`
}

// Link is the project's git repository; its fields depend on Type.
type Link struct {
	Type             string `json:"type"` // github, github-limited, github-custom-host, gitlab, bitbucket
	ProductionBranch string `json:"productionBranch"`
	// GitHub.
	Org  string `json:"org"`
	Repo string `json:"repo"`
	Host string `json:"host"`
	// GitLab.
	ProjectURL               string `json:"projectUrl"`
	ProjectNameWithNamespace string `json:"projectNameWithNamespace"`
	// Bitbucket.
	Owner string `json:"owner"`
	Slug  string `json:"slug"`
}

// Cron is a cron job (project crons or vercel.json crons).
type Cron struct {
	Path     string `json:"path"`
	Schedule string `json:"schedule"`
}

// Env is one environment variable.
type Env struct {
	ID                   string   `json:"id"`
	Key                  string   `json:"key"`
	Value                string   `json:"value"`
	Type                 string   `json:"type"`   // plain, encrypted, secret, sensitive, system
	Target               any      `json:"target"` // a list, or one of production / preview / development
	GitBranch            string   `json:"gitBranch"`
	CustomEnvironmentIDs []string `json:"customEnvironmentIds"`
	Decrypted            bool     `json:"decrypted"`
}

// Production reports whether the variable applies to production deployments.
func (e Env) Production() bool {
	if e.GitBranch != "" {
		return false
	}
	switch t := e.Target.(type) {
	case string:
		return t == "production"
	case []any:
		for _, x := range t {
			if x == "production" {
				return true
			}
		}
	}
	return false
}

// Domain is a project domain.
type Domain struct {
	Name      string  `json:"name"`
	Redirect  *string `json:"redirect"`
	GitBranch *string `json:"gitBranch"`
	Verified  bool    `json:"verified"`
}

// Project reads a project.
func (c *Client) Project(ctx context.Context, idOrName string) (*Project, error) {
	var p Project
	err := c.get(ctx, "/v9/projects/"+url.PathEscape(idOrName), nil, &p)
	return &p, err
}

// Envs lists a project's variables (values only for plain ones). The endpoint documents no
// paging parameters: it returns every variable.
func (c *Client) Envs(ctx context.Context, idOrName string) ([]Env, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/v10/projects/"+url.PathEscape(idOrName)+"/env", nil, &raw); err != nil {
		return nil, err
	}
	// The documented response is {envs, pagination} or {envs, ...}; legacy ones a bare object.
	var out struct {
		Envs []Env `json:"envs"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.Envs == nil {
		var one Env
		if json.Unmarshal(raw, &one) == nil && one.Key != "" {
			out.Envs = []Env{one}
		}
	}
	return out.Envs, nil
}

// DecryptedValue reads one variable's value.
func (c *Client) DecryptedValue(ctx context.Context, idOrName, envID string) (string, bool, error) {
	var e Env
	if err := c.get(ctx, "/v1/projects/"+url.PathEscape(idOrName)+"/env/"+url.PathEscape(envID), nil, &e); err != nil {
		return "", false, err
	}
	// Sensitive (and legacy secret) values are write-only: they come back empty or encrypted.
	return e.Value, e.Value != "" && e.Type != "sensitive" && e.Type != "secret", nil
}

// Domains lists a project's domains.
func (c *Client) Domains(ctx context.Context, idOrName string) ([]Domain, error) {
	var all []Domain
	q := url.Values{"limit": {"100"}}
	for page := 0; page < 20; page++ {
		var out struct {
			Domains    []Domain `json:"domains"`
			Pagination *struct {
				Next *int64 `json:"next"`
			} `json:"pagination"`
		}
		if err := c.get(ctx, "/v9/projects/"+url.PathEscape(idOrName)+"/domains", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Domains...)
		if out.Pagination == nil || out.Pagination.Next == nil {
			break
		}
		q.Set("until", fmt.Sprint(*out.Pagination.Next))
	}
	return all, nil
}

// ProjectSummary is a project in a list.
type ProjectSummary struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Framework *string `json:"framework"`
	Link      *Link   `json:"link"`
}

// Projects lists the projects.
func (c *Client) Projects(ctx context.Context) ([]ProjectSummary, error) {
	var all []ProjectSummary
	q := url.Values{"limit": {"100"}}
	for page := 0; page < 20; page++ {
		var out struct {
			Projects   []ProjectSummary `json:"projects"`
			Pagination *struct {
				Next *int64 `json:"next"`
			} `json:"pagination"`
		}
		if err := c.get(ctx, "/v10/projects", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Projects...)
		if out.Pagination == nil || out.Pagination.Next == nil {
			break
		}
		q.Set("from", fmt.Sprint(*out.Pagination.Next))
	}
	return all, nil
}
