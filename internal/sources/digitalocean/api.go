package digitalocean

// The App Platform API, read-only (a token with the custom scope app:read is enough):
//   https://docs.digitalocean.com/reference/api/digitalocean/#tag/Apps
//   GET /v2/apps            list apps (page, per_page; {"apps": [...], "links": {"pages": {"next": ...}}})
//   GET /v2/apps/{id}       one app ({"app": {...}}); app.spec is the app spec as JSON
//   https://github.com/digitalocean/openapi/tree/main/specification/resources/apps (the schemas)
// The live spec is the same structure as a spec file, so it goes through ParseSpec. Secret
// values come back encrypted (EV[...]): only their names are kept, and the user supplies them.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
)

func init() { sources.Register(API{}) }

var tokenEnv = []string{"DIGITALOCEAN_TOKEN", "DIGITALOCEAN_ACCESS_TOKEN"}

const tokenHelp = "Create a read-only token at https://cloud.digitalocean.com/account/api/tokens with the custom scope app:read (nothing else is needed), then export DIGITALOCEAN_TOKEN=..."

// API reads a live app from the App Platform API: do:<app-id> or do:<app-name>.
type API struct {
	// BaseURL overrides https://api.digitalocean.com (tests).
	BaseURL string
	HTTP    *http.Client
}

func (API) Info() sources.Info {
	return sources.Info{
		Kind:      Kind,
		Name:      "digitalocean-api",
		Title:     "DigitalOcean App Platform (API)",
		Refs:      []string{"do:<app-id>", "do:<app-name>"},
		TokenEnv:  tokenEnv,
		TokenHelp: tokenHelp,
		Secrets:   "App Platform returns secret values encrypted (EV[...]), so only their names are read; supply the values with --env-file.",
		Prefix:    "do",
	}
}

func (API) Match(ref string) bool { return strings.HasPrefix(ref, "do:") && len(ref) > 3 }

// liveApp is the part of an App Platform app PaaSOut reads besides its spec.
type liveApp struct {
	ID      string          `json:"id"`
	Spec    json.RawMessage `json:"spec"`
	LiveURL string          `json:"live_url"`
	// DefaultIngress is the app's ondigitalocean.app URL (live_url is its custom domain, if any).
	DefaultIngress string `json:"default_ingress"`
	Region         *struct {
		Slug string `json:"slug"`
	} `json:"region"`
}

func (a liveApp) name() string {
	var s struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(a.Spec, &s)
	return s.Name
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (s API) Load(ctx context.Context, ref string) (*model.App, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	want := strings.TrimPrefix(ref, "do:")
	var app *liveApp
	if uuidRe.MatchString(want) {
		var out struct {
			App liveApp `json:"app"`
		}
		if err := c.get(ctx, "/v2/apps/"+url.PathEscape(want), &out); err != nil {
			return nil, err
		}
		app = &out.App
	} else {
		apps, err := c.list(ctx)
		if err != nil {
			return nil, err
		}
		for i := range apps {
			if apps[i].name() == want || apps[i].ID == want {
				app = &apps[i]
				break
			}
		}
		if app == nil {
			return nil, fmt.Errorf("no App Platform app named %q in this account (`paasout sources apps do` lists them)", want)
		}
	}
	if len(app.Spec) == 0 {
		return nil, fmt.Errorf("App Platform returned app %s without a spec", app.ID)
	}
	out, err := ParseSpec(app.Spec, "do:"+app.ID)
	if err != nil {
		return nil, err
	}
	out.Source.ID = app.ID
	if out.Region == "" && app.Region != nil {
		out.Region = app.Region.Slug
	}
	// The live spec has console-set variables, domains and the VPC: no stale-repo warning.
	out.Extra["live"] = "1"
	if app.DefaultIngress != "" {
		out.Extra["platform_url"] = strings.TrimSuffix(app.DefaultIngress, "/")
	}
	return out, nil
}

// List lists the account's apps.
func (s API) List(ctx context.Context) ([]sources.AppRef, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	apps, err := c.list(ctx)
	if err != nil {
		return nil, err
	}
	var out []sources.AppRef
	for _, a := range apps {
		var detail []string
		if a.Region != nil && a.Region.Slug != "" {
			detail = append(detail, a.Region.Slug)
		}
		if a.LiveURL != "" {
			detail = append(detail, a.LiveURL)
		}
		out = append(out, sources.AppRef{Ref: "do:" + a.ID, Name: a.name(), Detail: strings.Join(detail, "  ")})
	}
	return out, nil
}

func (s API) client() (*apiClient, error) {
	tok := ""
	for _, k := range tokenEnv {
		if v := os.Getenv(k); v != "" {
			tok = v
			break
		}
	}
	if tok == "" {
		return nil, &TokenError{Msg: "no DigitalOcean token: set DIGITALOCEAN_TOKEN (or DIGITALOCEAN_ACCESS_TOKEN)"}
	}
	base := s.BaseURL
	if base == "" {
		base = "https://api.digitalocean.com"
	}
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &apiClient{base: strings.TrimRight(base, "/"), token: tok, http: hc}, nil
}

// TokenError is a missing or refused token; Hint says how to get one.
type TokenError struct{ Msg string }

func (e *TokenError) Error() string { return e.Msg }

// Hint says where to create a token.
func (e *TokenError) Hint() string { return tokenHelp + " PaaSOut never prints it." }

type apiClient struct {
	base, token string
	http        *http.Client
}

func (c *apiClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "paasout")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("DigitalOcean API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return &TokenError{Msg: fmt.Sprintf("DigitalOcean refused the token in DIGITALOCEAN_TOKEN (%d %s): %s; it needs the app:read scope", resp.StatusCode, e.ID, e.Message)}
		}
		if resp.StatusCode == 404 {
			return fmt.Errorf("DigitalOcean API: %s not found", path)
		}
		return fmt.Errorf("DigitalOcean API GET %s: %d %s", path, resp.StatusCode, e.Message)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("DigitalOcean API GET %s: unexpected response: %w", path, err)
	}
	return nil
}

func (c *apiClient) list(ctx context.Context) ([]liveApp, error) {
	var all []liveApp
	for page := 1; page <= 100; page++ {
		var out struct {
			Apps  []liveApp `json:"apps"`
			Links struct {
				Pages struct {
					Next string `json:"next"`
				} `json:"pages"`
			} `json:"links"`
		}
		if err := c.get(ctx, "/v2/apps?per_page=100&page="+strconv.Itoa(page), &out); err != nil {
			return nil, err
		}
		all = append(all, out.Apps...)
		if out.Links.Pages.Next == "" || len(out.Apps) == 0 {
			break
		}
	}
	return all, nil
}
