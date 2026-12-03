// Package railway reads Railway apps: a whole project (one environment) from Railway's public
// GraphQL API (railway:<project-id>[/<environment>]), and a single service's railway.json or
// railway.toml from a repo.
//
// Docs followed:
//   - Public API: https://docs.railway.com/reference/public-api, https://docs.railway.com/guides/public-api
//     (endpoint https://backboard.railway.com/graphql/v2; account/workspace tokens use
//     "Authorization: Bearer", project tokens "Project-Access-Token")
//   - Projects, services, variables, environments, domains, volumes:
//     https://docs.railway.com/guides/manage-projects, /guides/manage-services, /guides/manage-variables,
//     /guides/manage-environments, /guides/manage-domains, /integrations/api/manage-volumes
//   - CLI tokens (RAILWAY_TOKEN = project token, RAILWAY_API_TOKEN = account/workspace token):
//     https://docs.railway.com/reference/cli-api
//   - Reference variables (${{Service.VAR}}, ${{shared.VAR}}): https://docs.railway.com/guides/variables
//   - Railway-provided variables: https://docs.railway.com/reference/variables
//   - Config as code (railway.json / railway.toml): https://docs.railway.com/reference/config-as-code
//   - Database templates and their variables: https://docs.railway.com/databases/postgresql (and
//     /mysql, /redis, /mongodb)
package railway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Token variables, in order of preference.
const (
	APITokenEnv     = "RAILWAY_API_TOKEN" // account or workspace token
	ProjectTokenEnv = "RAILWAY_TOKEN"     // project token
)

// Endpoint is Railway's public GraphQL API.
const Endpoint = "https://backboard.railway.com/graphql/v2"

// Client is a minimal, read-only GraphQL client.
type Client struct {
	Token        string
	TokenEnv     string // the variable the token came from, named in errors
	ProjectToken bool   // a project token (Project-Access-Token header)
	BaseURL      string // default Endpoint
	HTTP         *http.Client
}

// NewClient reads the token from the environment.
func NewClient(baseURL string) (*Client, error) {
	if t := strings.TrimSpace(os.Getenv(APITokenEnv)); t != "" {
		return &Client{Token: t, TokenEnv: APITokenEnv, BaseURL: baseURL}, nil
	}
	if t := strings.TrimSpace(os.Getenv(ProjectTokenEnv)); t != "" {
		return &Client{Token: t, TokenEnv: ProjectTokenEnv, ProjectToken: true, BaseURL: baseURL}, nil
	}
	return nil, fmt.Errorf("set %s (an account or workspace token) or %s (a project token) to read Railway projects", APITokenEnv, ProjectTokenEnv)
}

// Error is a refused or failed API call.
type Error struct {
	Status   int
	TokenEnv string
	Message  string
	Code     string // GraphQL extensions.code
}

func (e *Error) Error() string {
	if e.Auth() {
		return fmt.Sprintf("Railway refused the token in %s (%s): check it's valid and can read this project", e.TokenEnv, strings.TrimSpace(fmt.Sprintf("%d %s", e.Status, e.Message)))
	}
	if e.Status >= 300 {
		return fmt.Sprintf("Railway API: %d %s", e.Status, e.Message)
	}
	return "Railway API: " + e.Message
}

// Auth reports whether the token was refused.
func (e *Error) Auth() bool {
	return e.Status == 401 || e.Status == 403 || strings.Contains(strings.ToLower(e.Message), "not authorized")
}

// Hint says how to fix it.
func (e *Error) Hint() string {
	if e.Auth() {
		return "create a token under Account Settings > Tokens (or a project token under Project Settings > Tokens) and export it as " + APITokenEnv + " (or " + ProjectTokenEnv + ")"
	}
	return ""
}

// Validation reports whether the query itself was rejected (a field the schema doesn't have).
func (e *Error) Validation() bool {
	return e.Code == "GRAPHQL_VALIDATION_FAILED" || e.Code == "GRAPHQL_PARSE_FAILED"
}

// Query runs a GraphQL query and decodes data into out.
func (c *Client) Query(ctx context.Context, query string, vars map[string]any, out any) error {
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	base := c.BaseURL
	if base == "" {
		base = Endpoint
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "paasout")
	if c.ProjectToken {
		req.Header.Set("Project-Access-Token", c.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Railway API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				Code string `json:"code"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(data, &env)
	if resp.StatusCode >= 300 || len(env.Errors) > 0 {
		e := &Error{Status: resp.StatusCode, TokenEnv: c.TokenEnv}
		if len(env.Errors) > 0 {
			e.Message, e.Code = env.Errors[0].Message, env.Errors[0].Extensions.Code
		}
		if resp.StatusCode == 429 {
			e.Message = "rate limited; try again in a minute"
		}
		return e
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

// ---- the queries PaaSOut runs ----

type edges[T any] struct {
	Edges []struct {
		Node T `json:"node"`
	} `json:"edges"`
}

func (e edges[T]) nodes() []T {
	out := make([]T, 0, len(e.Edges))
	for _, x := range e.Edges {
		out = append(out, x.Node)
	}
	return out
}

// Named is an id and a name.
type Named struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Project is a project with its services and environments.
type Project struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Services     []Named
	Environments []Named
}

const projectQuery = `query project($id: String!) {
  project(id: $id) {
    id
    name
    services { edges { node { id name } } }
    environments { edges { node { id name } } }
  }
}`

// Project reads a project.
func (c *Client) Project(ctx context.Context, id string) (*Project, error) {
	var out struct {
		Project struct {
			ID           string       `json:"id"`
			Name         string       `json:"name"`
			Services     edges[Named] `json:"services"`
			Environments edges[Named] `json:"environments"`
		} `json:"project"`
	}
	if err := c.Query(ctx, projectQuery, map[string]any{"id": id}, &out); err != nil {
		return nil, err
	}
	p := out.Project
	return &Project{ID: p.ID, Name: p.Name, Services: p.Services.nodes(), Environments: p.Environments.nodes()}, nil
}

// Instance is a service's settings in one environment.
type Instance struct {
	ID                string `json:"id"`
	ServiceName       string `json:"serviceName"`
	StartCommand      string `json:"startCommand"`
	BuildCommand      string `json:"buildCommand"`
	RootDirectory     string `json:"rootDirectory"`
	HealthcheckPath   string `json:"healthcheckPath"`
	Region            string `json:"region"`
	NumReplicas       int    `json:"numReplicas"`
	RestartPolicyType string `json:"restartPolicyType"`
	Builder           string `json:"builder"` // NIXPACKS, RAILPACK, DOCKERFILE, HEROKU, PAKETO
	CronSchedule      string `json:"cronSchedule"`
	PreDeployCommand  any    `json:"preDeployCommand"` // a string or a list of commands
	SleepApplication  bool   `json:"sleepApplication"`
	Source            *struct {
		Repo  string `json:"repo"`
		Image string `json:"image"`
	} `json:"source"`
}

// The documented fields (reference/public-api) plus source, builder, cronSchedule,
// preDeployCommand and sleepApplication, which the dashboard reads from the same type.
const instanceQuery = `query instance($serviceId: String!, $environmentId: String!) {
  serviceInstance(serviceId: $serviceId, environmentId: $environmentId) {
    id
    serviceName
    startCommand
    buildCommand
    rootDirectory
    healthcheckPath
    region
    numReplicas
    restartPolicyType
    builder
    cronSchedule
    preDeployCommand
    sleepApplication
    source { repo image }
  }
}`

// Instance reads a service's settings in an environment.
func (c *Client) Instance(ctx context.Context, serviceID, envID string) (*Instance, error) {
	var out struct {
		ServiceInstance Instance `json:"serviceInstance"`
	}
	err := c.Query(ctx, instanceQuery, map[string]any{"serviceId": serviceID, "environmentId": envID}, &out)
	return &out.ServiceInstance, err
}

const variablesQuery = `query variables($projectId: String!, $environmentId: String!, $serviceId: String, $unrendered: Boolean) {
  variables(projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId, unrendered: $unrendered)
}`

// Variables reads a service's variables. unrendered keeps references such as
// ${{Postgres.DATABASE_URL}} as written; otherwise they're resolved.
func (c *Client) Variables(ctx context.Context, projectID, envID, serviceID string, unrendered bool) (map[string]string, error) {
	var out struct {
		Variables map[string]string `json:"variables"`
	}
	err := c.Query(ctx, variablesQuery, map[string]any{"projectId": projectID, "environmentId": envID, "serviceId": serviceID, "unrendered": unrendered}, &out)
	return out.Variables, err
}

// Domains are a service's domains.
type Domains struct {
	Custom  []string
	Railway []string
	Port    int // the target port of the first domain that sets one
}

const domainsQuery = `query domains($projectId: String!, $environmentId: String!, $serviceId: String!) {
  domains(projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId) {
    serviceDomains { domain targetPort }
    customDomains { domain }
  }
}`

// Domains reads a service's domains.
func (c *Client) Domains(ctx context.Context, projectID, envID, serviceID string) (*Domains, error) {
	type d struct {
		Domain     string `json:"domain"`
		TargetPort *int   `json:"targetPort"`
	}
	var out struct {
		Domains struct {
			ServiceDomains []d `json:"serviceDomains"`
			CustomDomains  []d `json:"customDomains"`
		} `json:"domains"`
	}
	if err := c.Query(ctx, domainsQuery, map[string]any{"projectId": projectID, "environmentId": envID, "serviceId": serviceID}, &out); err != nil {
		return nil, err
	}
	res := &Domains{}
	for _, x := range append(out.Domains.CustomDomains, out.Domains.ServiceDomains...) {
		if x.TargetPort != nil && res.Port == 0 {
			res.Port = *x.TargetPort
		}
	}
	for _, x := range out.Domains.CustomDomains {
		res.Custom = append(res.Custom, x.Domain)
	}
	for _, x := range out.Domains.ServiceDomains {
		res.Railway = append(res.Railway, x.Domain)
	}
	return res, nil
}

const triggersQuery = `query triggers($projectId: String!, $environmentId: String!, $serviceId: String!) {
  deploymentTriggers(projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId) {
    edges { node { branch repository provider } }
  }
}`

// Branch returns the branch a service deploys from ("" if unknown).
func (c *Client) Branch(ctx context.Context, projectID, envID, serviceID string) (string, error) {
	var out struct {
		Triggers edges[struct {
			Branch string `json:"branch"`
		}] `json:"deploymentTriggers"`
	}
	if err := c.Query(ctx, triggersQuery, map[string]any{"projectId": projectID, "environmentId": envID, "serviceId": serviceID}, &out); err != nil {
		return "", err
	}
	for _, n := range out.Triggers.nodes() {
		if n.Branch != "" {
			return n.Branch, nil
		}
	}
	return "", nil
}

// Mount is a volume mounted into a service.
type Mount struct {
	ServiceID string
	Name      string // the volume's name
	Path      string
}

const volumesQuery = `query volumes($id: String!) {
  project(id: $id) {
    volumes { edges { node { name volumeInstances { edges { node { mountPath serviceId environmentId } } } } } }
  }
}`

// Volumes lists the volumes mounted in an environment.
func (c *Client) Volumes(ctx context.Context, projectID, envID string) ([]Mount, error) {
	type inst struct {
		MountPath     string `json:"mountPath"`
		ServiceID     string `json:"serviceId"`
		EnvironmentID string `json:"environmentId"`
	}
	var out struct {
		Project struct {
			Volumes edges[struct {
				Name            string      `json:"name"`
				VolumeInstances edges[inst] `json:"volumeInstances"`
			}] `json:"volumes"`
		} `json:"project"`
	}
	if err := c.Query(ctx, volumesQuery, map[string]any{"id": projectID}, &out); err != nil {
		return nil, err
	}
	var res []Mount
	for _, v := range out.Project.Volumes.nodes() {
		for _, i := range v.VolumeInstances.nodes() {
			if i.EnvironmentID == "" || i.EnvironmentID == envID {
				res = append(res, Mount{ServiceID: i.ServiceID, Name: v.Name, Path: i.MountPath})
			}
		}
	}
	return res, nil
}

const projectsQuery = `query { projects { edges { node { id name services { edges { node { name } } } } } } }`

const projectTokenQuery = `query { projectToken { projectId environmentId } }`

// Projects lists the projects the token can read. A project token sees its own project.
func (c *Client) Projects(ctx context.Context) ([]Project, error) {
	if c.ProjectToken {
		var out struct {
			ProjectToken struct {
				ProjectID string `json:"projectId"`
			} `json:"projectToken"`
		}
		if err := c.Query(ctx, projectTokenQuery, nil, &out); err != nil {
			return nil, err
		}
		p, err := c.Project(ctx, out.ProjectToken.ProjectID)
		if err != nil {
			return nil, err
		}
		return []Project{*p}, nil
	}
	var out struct {
		Projects edges[struct {
			ID       string       `json:"id"`
			Name     string       `json:"name"`
			Services edges[Named] `json:"services"`
		}] `json:"projects"`
	}
	if err := c.Query(ctx, projectsQuery, nil, &out); err != nil {
		return nil, err
	}
	var res []Project
	for _, p := range out.Projects.nodes() {
		res = append(res, Project{ID: p.ID, Name: p.Name, Services: p.Services.nodes()})
	}
	return res, nil
}
