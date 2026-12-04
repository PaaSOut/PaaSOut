package fly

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
	"github.com/hillelcoren/paasout/internal/sources/imageref"
)

// TokenEnv is where the API source reads its token.
const TokenEnv = "FLY_API_TOKEN"

// Client is a minimal, read-only Machines API client.
type Client struct {
	Token   string
	BaseURL string // default https://api.machines.dev (paths include /v1)
	HTTP    *http.Client
}

// APIError is a non-2xx answer.
type APIError struct {
	Status  int
	Path    string
	Message string
}

func (e *APIError) Error() string {
	if e.Status == 401 || e.Status == 403 {
		return fmt.Sprintf("Fly.io refused the token in %s (%d): %s", TokenEnv, e.Status, e.Message)
	}
	if e.Status == 404 {
		return fmt.Sprintf("Fly.io: %s not found (check the app name and that %s can read it)", e.Path, TokenEnv)
	}
	return fmt.Sprintf("Fly.io API %s: %d %s", e.Path, e.Status, e.Message)
}

// Hint says how to fix it.
func (e *APIError) Hint() string {
	if e.Status == 401 || e.Status == 403 {
		return "create a read-only token with `fly tokens create readonly` and export it as " + TokenEnv
	}
	return ""
}

func (c *Client) get(ctx context.Context, p string, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.machines.dev"
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base+p, nil)
	if err != nil {
		return err
	}
	// Fly tokens may carry their scheme ("FlyV1 fm2_..."); otherwise they're bearer tokens.
	if strings.HasPrefix(c.Token, "FlyV1 ") {
		req.Header.Set("Authorization", c.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Fly.io API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Path: p, Message: e.Error}
	}
	return json.Unmarshal(data, out)
}

// Machine is one Machine, as GET /v1/apps/{app}/machines returns it.
type Machine struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	State    string        `json:"state"`
	Region   string        `json:"region"`
	Config   MachineConfig `json:"config"`
	ImageRef struct {
		Registry   string `json:"registry"`
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
		Digest     string `json:"digest"`
	} `json:"image_ref"`
}

// MachineConfig is a Machine's config.
type MachineConfig struct {
	Image    string            `json:"image"`
	Env      map[string]string `json:"env"`
	Metadata map[string]string `json:"metadata"`
	Services []struct {
		Protocol     string `json:"protocol"`
		InternalPort int    `json:"internal_port"`
		Ports        []Port `json:"ports"`
		Autostop     any    `json:"autostop"` // "off" | "stop" | "suspend", or a bool
		MinRunning   *int   `json:"min_machines_running"`
	} `json:"services"`
	Guest *struct {
		CPUKind  string `json:"cpu_kind"`
		CPUs     int    `json:"cpus"`
		MemoryMB int    `json:"memory_mb"`
	} `json:"guest"`
	Init struct {
		Cmd        []string `json:"cmd"`
		Entrypoint []string `json:"entrypoint"`
		Exec       []string `json:"exec"`
	} `json:"init"`
	Mounts []struct {
		Volume string `json:"volume"`
		Path   string `json:"path"`
		Name   string `json:"name"`
	} `json:"mounts"`
	Checks map[string]struct {
		Type        string `json:"type"`
		Port        int    `json:"port"`
		Path        string `json:"path"`
		Interval    any    `json:"interval"`
		Timeout     any    `json:"timeout"`
		GracePeriod any    `json:"grace_period"`
	} `json:"checks"`
	Schedule    string `json:"schedule"` // hourly, daily, weekly, monthly
	AutoDestroy bool   `json:"auto_destroy"`
	Statics     []any  `json:"statics"`
}

// Secret is an app secret: a name and a digest, never a value.
type Secret struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// AppInfo is an app in a list.
type AppInfo struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MachineCount int    `json:"machine_count"`
	VolumeCount  int    `json:"volume_count"`
	Status       string `json:"status"`
	Network      string `json:"network"`
}

// Machines lists an app's Machines.
func (c *Client) Machines(ctx context.Context, app string) ([]Machine, error) {
	var out []Machine
	err := c.get(ctx, "/v1/apps/"+url.PathEscape(app)+"/machines", &out)
	return out, err
}

// Secrets lists an app's secret names.
func (c *Client) Secrets(ctx context.Context, app string) ([]Secret, error) {
	var out struct {
		Secrets []Secret `json:"secrets"`
	}
	err := c.get(ctx, "/v1/apps/"+url.PathEscape(app)+"/secrets", &out)
	return out.Secrets, err
}

// Apps lists an organization's apps.
func (c *Client) Apps(ctx context.Context, org string) ([]AppInfo, error) {
	var out struct {
		Apps []AppInfo `json:"apps"`
	}
	err := c.get(ctx, "/v1/apps?org_slug="+url.QueryEscape(org), &out)
	return out.Apps, err
}

// APISource reads fly:<app> from the Machines API.
type APISource struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

func init() { sources.Register(&APISource{}) }

func (s *APISource) Info() sources.Info {
	return sources.Info{
		Kind:      Kind,
		Name:      "fly-api",
		Title:     "Fly.io (Machines API)",
		Refs:      []string{"fly:<app-name>"},
		TokenEnv:  []string{TokenEnv},
		TokenHelp: "fly tokens create readonly (or the dashboard's Tokens page); FLY_ORG picks the organization to list (default personal)",
		Secrets:   "Fly never returns secret values outside the app's own Machines: PaaSOut reads secret names only; supply the values with --env-file (`fly ssh console -C env` prints them from a running Machine).",
		Prefix:    "fly",
	}
}

func (s *APISource) Match(ref string) bool { return strings.HasPrefix(ref, "fly:") }

func (s *APISource) client() (*Client, error) {
	tok := strings.TrimSpace(os.Getenv(TokenEnv))
	if tok == "" {
		return nil, fmt.Errorf("set %s to read Fly.io apps (create one with `fly tokens create readonly`)", TokenEnv)
	}
	return &Client{Token: tok, BaseURL: s.BaseURL}, nil
}

func (s *APISource) Load(ctx context.Context, ref string) (*model.App, error) {
	name := strings.TrimPrefix(ref, "fly:")
	if name == "" {
		return nil, fmt.Errorf("pass fly:<app-name>")
	}
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	machines, err := c.Machines(ctx, name)
	if err != nil {
		return nil, err
	}
	secrets, err := c.Secrets(ctx, name)
	if err != nil {
		return nil, err
	}
	app := TranslateMachines(name, machines, secrets)
	app.Source.Ref = ref
	if len(app.Components) == 0 {
		return nil, fmt.Errorf("fly app %s has no Machines to read", name)
	}
	return app, nil
}

// List lists the apps in FLY_ORG (default personal).
func (s *APISource) List(ctx context.Context) ([]sources.AppRef, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	org := os.Getenv("FLY_ORG")
	if org == "" {
		org = "personal"
	}
	apps, err := c.Apps(ctx, org)
	if err != nil {
		return nil, err
	}
	var out []sources.AppRef
	for _, a := range apps {
		detail := fmt.Sprintf("%d machine(s)", a.MachineCount)
		if a.VolumeCount > 0 {
			detail += fmt.Sprintf(", %d volume(s)", a.VolumeCount)
		}
		if a.Status != "" {
			detail += ", " + a.Status
		}
		out = append(out, sources.AppRef{Ref: "fly:" + a.Name, Name: a.Name, Detail: detail})
	}
	return out, nil
}

// TranslateMachines maps an app's Machines (grouped by process group) and secret names.
func TranslateMachines(name string, machines []Machine, secrets []Secret) *model.App {
	app := &model.App{Name: name, Source: model.Origin{Kind: Kind, Ref: "fly:" + name, ID: name}, Extra: map[string]string{}}
	groups := map[string][]Machine{}
	var order []string
	regions := map[string]int{}
	for _, m := range machines {
		g := m.Config.Metadata["fly_process_group"]
		if g == "" {
			g = DefaultGroup
		}
		if strings.HasPrefix(g, "fly_") || m.State == "destroyed" {
			continue // release-command and other platform Machines
		}
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], m)
		regions[m.Region]++
	}
	sort.Strings(order)
	// The region with the most Machines is the primary one.
	best := 0
	for _, r := range sortedKeys(regions) {
		if regions[r] > best {
			app.Region, best = r, regions[r]
		}
	}
	if len(regions) > 1 {
		app.Extra["regions"] = strings.Join(sortedKeys(regions), ",")
	}
	groupEnv := map[string]map[string]string{}
	for _, g := range order {
		ms := groups[g]
		m := ms[0]
		for _, x := range ms { // prefer a started Machine's config
			if x.State == "started" {
				m = x
				break
			}
		}
		cfg := m.Config
		c := model.Component{Name: g, Kind: model.KindWorker, Instances: len(ms)}
		img := imageref.Parse(cfg.Image)
		if m.ImageRef.Repository != "" {
			img = model.ImageRef{Registry: m.ImageRef.Registry, Repository: m.ImageRef.Repository, Tag: m.ImageRef.Tag, Digest: m.ImageRef.Digest}
		}
		c.Build.Image = &img
		if img.Registry == "registry.fly.io" {
			app.Extra["fly_registry"] = img.String()
		}
		cmd := cfg.Init.Cmd
		if len(cfg.Init.Exec) > 0 {
			cmd = cfg.Init.Exec
		}
		c.Command = shellJoin(cmd)
		if len(cfg.Init.Entrypoint) > 0 {
			addUnmapped(app, "config.init.entrypoint")
		}
		for _, svc := range cfg.Services {
			if a := autoStop(svc.Autostop); a != "" {
				app.Extra["auto_stop"] = a
			}
			if !servesHTTP(svc.Ports) {
				addExtra(app, "tcp_services", fmt.Sprint(svc.InternalPort))
				continue
			}
			if c.HTTPPort == 0 {
				c.Kind, c.HTTPPort = model.KindService, svc.InternalPort
			}
		}
		if g := cfg.Guest; g != nil {
			c.MemoryMB, c.CPUs = g.MemoryMB, float64(g.CPUs)
			c.SizeSlug = fmt.Sprintf("%s-cpu-%dx", g.CPUKind, g.CPUs)
		}
		for _, mt := range cfg.Mounts {
			name := mt.Name // the volume's name; Volume is its id (vol_...)
			if name == "" {
				name = mt.Volume
			}
			c.Volumes = append(c.Volumes, model.Volume{Name: name, Path: mt.Path})
		}
		for _, k := range sortedKeys(cfg.Checks) {
			ch := cfg.Checks[k]
			if ch.Type == "http" && ch.Path != "" && c.Kind == model.KindService {
				c.HealthCheck = &model.HealthCheck{Path: ch.Path, PeriodSeconds: nsOrDuration(ch.Interval), TimeoutSeconds: nsOrDuration(ch.Timeout), InitialDelaySeconds: nsOrDuration(ch.GracePeriod)}
				if ch.Port != 0 && ch.Port != c.HTTPPort {
					c.HealthCheck.Port = ch.Port
				}
				break
			}
		}
		if cfg.Schedule != "" {
			// A scheduled Machine runs on a fixed interval; cron's @hourly ... @monthly match.
			c.Kind, c.Trigger, c.Schedule, c.HTTPPort, c.Instances = model.KindJob, model.TriggerSchedule, "@"+cfg.Schedule, 0, 0
		}
		if len(cfg.Statics) > 0 {
			addUnmapped(app, "config.statics")
		}
		groupEnv[g] = map[string]string{}
		for k, v := range cfg.Env {
			if strings.HasPrefix(k, "FLY_") || k == "PRIMARY_REGION" {
				continue // set by Fly on every Machine, not by the app
			}
			groupEnv[g][k] = v
			if isPrivateHost(v) {
				addExtra(app, "fly_private_hosts", k)
			}
		}
		app.Components = append(app.Components, c)
	}
	// Variables every group shares are app-level; the rest stay on their component.
	for i := range app.Components {
		c := &app.Components[i]
		for _, k := range sortedKeys(groupEnv[c.Name]) {
			v := groupEnv[c.Name][k]
			shared := true
			for _, other := range groupEnv {
				if ov, ok := other[k]; !ok || ov != v {
					shared = false
				}
			}
			e := model.EnvVar{Key: k, Value: v, Scope: model.ScopeRuntime}
			if !shared {
				c.Env = append(c.Env, e)
			} else if !hasEnv(app.Env, k) {
				app.Env = append(app.Env, e)
			}
		}
	}
	for _, s := range secrets {
		if !hasEnv(app.Env, s.Name) {
			app.Env = append(app.Env, model.EnvVar{Key: s.Name, Secret: true, Scope: model.ScopeRuntime})
		}
	}
	app.Extra["certificates"] = "not in the Machines API"
	sort.Strings(app.Unmapped)
	return app
}

func hasEnv(env []model.EnvVar, k string) bool {
	for _, e := range env {
		if e.Key == k {
			return true
		}
	}
	return false
}

func addUnmapped(app *model.App, k string) {
	if !contains(app.Unmapped, k) {
		app.Unmapped = append(app.Unmapped, k)
	}
}

// nsOrDuration reads a Machines API check duration: nanoseconds as a number, or a duration string.
func nsOrDuration(v any) int {
	switch d := v.(type) {
	case float64:
		return int(d / 1e9)
	case string:
		return seconds(d)
	}
	return 0
}

func shellJoin(args []string) string {
	var out []string
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$`;&|<>()*?[]#~{}!") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}
