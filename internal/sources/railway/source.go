package railway

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
)

func init() { sources.Register(&APISource{}) }

// APISource reads railway:<project-id>[/<environment>].
type APISource struct {
	// BaseURL overrides the GraphQL endpoint (tests).
	BaseURL string
}

func (s *APISource) Info() sources.Info {
	return sources.Info{
		Kind:      Kind,
		Name:      "railway-api",
		Title:     "Railway (public API)",
		Refs:      []string{"railway:<project-id>", "railway:<project-id>/<environment>"},
		TokenEnv:  []string{APITokenEnv, ProjectTokenEnv},
		TokenHelp: "an account or workspace token (Account Settings > Tokens) in " + APITokenEnv + ", or a project token (Project Settings > Tokens) in " + ProjectTokenEnv,
		Secrets:   "Railway returns variable values to the token, so PaaSOut reads them itself at apply time (straight to the server, never shown); reference variables to databases and services become PaaSOut bindings.",
		Prefix:    "railway",
	}
}

func (s *APISource) Match(ref string) bool { return strings.HasPrefix(ref, "railway:") }

func parseRef(ref string) (project, env string, err error) {
	rest := strings.TrimPrefix(ref, "railway:")
	project, env, _ = strings.Cut(rest, "/")
	if project == "" {
		return "", "", fmt.Errorf("pass railway:<project-id> (or railway:<project-id>/<environment>); `paasout sources apps railway` lists them")
	}
	return project, env, nil
}

func (s *APISource) Load(ctx context.Context, ref string) (*model.App, error) {
	projectID, envWanted, err := parseRef(ref)
	if err != nil {
		return nil, err
	}
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	snap, err := read(ctx, c, projectID, envWanted)
	if err != nil {
		return nil, err
	}
	app := Translate(snap, ref)
	if len(app.Components) == 0 {
		return nil, fmt.Errorf("Railway project %s has no services to migrate in %s", snap.Project.Name, snap.Environment.Name)
	}
	return app, nil
}

// read fetches a project's environment. Branches and volumes are best effort: a token or
// schema that refuses them leaves a note instead of failing the whole read.
func read(ctx context.Context, c *Client, projectID, envWanted string) (*Snapshot, error) {
	p, err := c.Project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	env, err := envName(p.Environments, envWanted)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Project: *p, Environment: env}
	mounts, volErr := c.Volumes(ctx, p.ID, env.ID)
	for _, svc := range p.Services {
		in, err := c.Instance(ctx, svc.ID, env.ID)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc.Name, err)
		}
		if in.ID == "" && in.ServiceName == "" {
			continue // the service isn't deployed in this environment
		}
		vars, err := c.Variables(ctx, p.ID, env.ID, svc.ID, true)
		if err != nil {
			return nil, fmt.Errorf("service %s variables: %w", svc.Name, err)
		}
		doms, err := c.Domains(ctx, p.ID, env.ID, svc.ID)
		if err != nil {
			return nil, fmt.Errorf("service %s domains: %w", svc.Name, err)
		}
		branch, err := c.Branch(ctx, p.ID, env.ID, svc.ID)
		if err != nil && isAuth(err) {
			return nil, err
		}
		sd := ServiceData{ID: svc.ID, Name: svc.Name, Instance: in, Variables: vars, Domains: doms, Branch: branch}
		for _, m := range mounts {
			if m.ServiceID == svc.ID {
				sd.Mounts = append(sd.Mounts, model.Volume{Name: m.Name, Path: m.Path})
			}
		}
		snap.Services = append(snap.Services, sd)
	}
	if volErr != nil {
		if isAuth(volErr) {
			return nil, volErr
		}
		snap.VolumesUnknown = true
	}
	return snap, nil
}

func isAuth(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Auth()
}

// SecretValues reads the variables marked FromSource again, rendered (references resolved),
// at apply time. When two services set the same key differently, the first component wins
// (the runtime has one secrets file per app); the gotcha railway-conflicting-variables says so.
func (s *APISource) SecretValues(ctx context.Context, app *model.App) (map[string]string, error) {
	c, err := NewClient(s.BaseURL)
	if err != nil {
		return nil, err
	}
	projectID, envID := app.Source.ID, app.Extra["railway_environment_id"]
	if projectID == "" || envID == "" {
		return nil, fmt.Errorf("the app wasn't read from the Railway API")
	}
	ids := map[string]string{}
	for _, pair := range strings.Split(app.Extra["railway_service_ids"], ",") {
		if k, v, ok := strings.Cut(pair, "="); ok {
			ids[k] = v
		}
	}
	out := map[string]string{}
	for _, comp := range app.Components {
		var want []string
		for _, e := range comp.Env {
			if e.FromSource {
				want = append(want, e.Key)
			}
		}
		id := ids[comp.Name]
		if len(want) == 0 || id == "" {
			continue
		}
		vals, err := c.Variables(ctx, projectID, envID, id, false)
		if err != nil {
			return nil, err
		}
		for _, k := range want {
			if _, done := out[k]; done {
				continue
			}
			if v, ok := vals[k]; ok {
				out[k] = v
			}
		}
	}
	return out, nil
}

// List lists the projects the token can read.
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
		var names []string
		for _, svc := range p.Services {
			names = append(names, svc.Name)
		}
		sort.Strings(names)
		detail := fmt.Sprintf("%d service(s)", len(names))
		if len(names) > 0 {
			detail += ": " + strings.Join(names, ", ")
		}
		out = append(out, sources.AppRef{Ref: "railway:" + p.ID, Name: p.Name, Detail: detail})
	}
	return out, nil
}
