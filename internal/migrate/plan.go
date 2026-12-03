package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/providers/digitalocean"
	"github.com/hillelcoren/paasout/internal/providers/ssh"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/state"
)

// Inputs are everything a plan is computed from. Apply recomputes the plan from them and
// refuses to run if the result differs from what was approved.
type Inputs struct {
	Source   string `json:"source"`
	Runtime  string `json:"runtime"`
	Name     string `json:"name,omitempty"`     // app name on the server
	Server   string `json:"server,omitempty"`   // inventory name (existing) or the new server's name
	Host     string `json:"host,omitempty"`     // an existing server not yet in the inventory
	New      bool   `json:"new,omitempty"`      // create a new server
	Provider string `json:"provider,omitempty"` // for New: digitalocean
	Region   string `json:"region,omitempty"`
	Size     string `json:"size,omitempty"`
	SSHKey   string `json:"ssh_key,omitempty"` // public key path for a new server
	VPC      string `json:"vpc,omitempty"`     // for New: the provider's private network id
	EnvFile  string `json:"env_file,omitempty"`
	Repo     string `json:"repo,omitempty"`
}

// Target is the server the app goes to.
type Target struct {
	Server     string  `json:"server"`
	Host       string  `json:"host,omitempty"` // user@address; empty until a new server exists
	Address    string  `json:"address,omitempty"`
	New        bool    `json:"new"`
	Provider   string  `json:"provider"`
	Region     string  `json:"region,omitempty"`
	Size       string  `json:"size,omitempty"`
	MemoryMB   int     `json:"memory_mb,omitempty"`
	MonthlyUSD float64 `json:"monthly_usd,omitempty"` // new servers only
	VPC        string  `json:"vpc,omitempty"`
}

// Action is one step apply will take.
type Action struct {
	ID     string          `json:"id"`
	Effect commands.Effect `json:"effect"`
	Title  string          `json:"title"`
	Detail string          `json:"detail,omitempty"`
}

// FileRef is a generated file, by hash (the content is regenerated at apply).
type FileRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

// Capacity compares the server's RAM with what its apps reserve.
type Capacity struct {
	ServerMB    int      `json:"server_memory_mb"`
	OtherAppsMB int      `json:"other_apps_memory_mb"`
	OtherApps   []string `json:"other_apps,omitempty"`
	ThisAppMB   int      `json:"this_app_memory_mb"`
	OverheadMB  int      `json:"overhead_mb"`
	Fits        bool     `json:"fits"`
}

// Plan is a reviewable, approvable description of a migration.
type Plan struct {
	SchemaVersion  string            `json:"schema_version"`
	PlanID         string            `json:"plan_id"`
	CreatedAt      time.Time         `json:"created_at"`
	Inputs         Inputs            `json:"inputs"`
	App            string            `json:"app"`
	Source         model.Origin      `json:"source"`
	Runtime        string            `json:"runtime"`
	Target         Target            `json:"target"`
	Actions        []Action          `json:"actions"`
	Files          []FileRef         `json:"files"`
	SecretKeys     []string          `json:"secret_keys,omitempty"`
	MissingSecrets []string          `json:"missing_secrets,omitempty"`
	Gotchas        []gotchas.Finding `json:"gotchas"`
	Blockers       int               `json:"blockers"`
	Capacity       *Capacity         `json:"capacity,omitempty"`
	PreviewURL     string            `json:"preview_url,omitempty"`
	ServerFacts    *ssh.Facts        `json:"server_facts,omitempty"`
}

// Built is a plan plus the in-memory things apply needs.
type Built struct {
	Plan   *Plan
	App    *model.App
	Bundle *runtimes.Bundle
}

// Planner hooks (overridable in tests).
var (
	probe    = func(ctx context.Context, host string) (*ssh.Facts, error) { return ssh.Server{Target: host}.Probe(ctx) }
	doClient = func() (*digitalocean.Client, error) { return digitalocean.New() }
)

// BuildPlan computes a plan. It only reads: the source, the env file's keys, the server
// (read-only probe) or the provider's sizes.
func BuildPlan(ctx context.Context, in Inputs, progress func(string)) (*Built, error) {
	if progress == nil {
		progress = func(string) {}
	}
	if in.Runtime == "" {
		in.Runtime = "compose"
	}
	rt, ok := runtimes.Get(in.Runtime)
	if !ok {
		return nil, commands.Errorf("UNKNOWN_RUNTIME", commands.ExitUsage, "available: "+strings.Join(runtimes.Names(), ", ")+"; see `paasout targets`", "runtime %q isn't available yet", in.Runtime)
	}
	progress("reading " + in.Source)
	app, err := Load(ctx, in.Source)
	if err != nil {
		return nil, commands.Errorf("SOURCE_UNREADABLE", commands.ExitUsage, "pass an App Platform spec (.do/app.yaml) or a repo directory containing one; see `paasout sources`", "%v", err)
	}
	bundle, err := rt.Generate(app, runtimes.Options{AppName: in.Name})
	if err != nil {
		return nil, err
	}
	envKeys, err := EnvKeys(in.EnvFile)
	if err != nil {
		return nil, commands.Errorf("ENV_FILE", commands.ExitUsage, "check the path and KEY=VALUE format", "cannot read the env file: %v", err)
	}
	report := Analyze(app, in.Runtime, in.Repo, envKeys, bundle.SecretKeys)

	p := &Plan{
		SchemaVersion: commands.SchemaVersion, CreatedAt: time.Now().UTC(), Inputs: in,
		App: bundle.App, Source: app.Source, Runtime: in.Runtime,
		SecretKeys: bundle.SecretKeys, MissingSecrets: report.MissingSecrets, Gotchas: report.Gotchas,
	}
	if in.EnvFile == "" && len(bundle.SecretKeys) > 0 {
		p.MissingSecrets = bundle.SecretKeys
	}
	for _, f := range bundle.Files {
		sum := sha256.Sum256(f.Content)
		p.Files = append(p.Files, FileRef{Path: f.Path, SHA256: hex.EncodeToString(sum[:]), Bytes: len(f.Content)})
	}

	if err := resolveTarget(ctx, p, app, bundle, report, progress); err != nil {
		return nil, err
	}
	addAppActions(p, app, bundle)
	for _, g := range p.Gotchas {
		if g.Severity == gotchas.Blocker {
			p.Blockers++
		}
	}
	p.PlanID = planID(p)
	return &Built{Plan: p, App: app, Bundle: bundle}, nil
}

func resolveTarget(ctx context.Context, p *Plan, app *model.App, b *runtimes.Bundle, r *Report, progress func(string)) error {
	in := p.Inputs
	var existing *state.Server
	var err error
	if in.Server != "" {
		if existing, err = state.FindServer(in.Server); err != nil {
			return err
		}
	} else if in.Host != "" {
		existing, _ = state.FindServerByHost(in.Host)
	}
	switch {
	case in.New && existing != nil && existing.CreatedBy == "paasout":
		// PaaSOut already created it (e.g. an earlier apply): plan it as the existing server it
		// is, so every check (other apps, capacity, clashes) runs against what's really there.
		p.Inputs.New = false
		p.Target = Target{Server: existing.Name, Host: existing.Host, Address: existing.Address, Provider: existing.Provider,
			Region: existing.Region, Size: existing.Size, MemoryMB: existing.MemoryMB}
	case in.New && existing != nil:
		return commands.Errorf("SERVER_EXISTS", commands.ExitUsage,
			"drop --new to add the app to it, or choose another --server name",
			"a server named %q is already in your inventory", existing.Name)
	case in.New:
		return planNewServer(ctx, p, app, r, progress)
	case existing != nil:
		p.Target = Target{Server: existing.Name, Host: existing.Host, Address: existing.Address, Provider: existing.Provider,
			Region: existing.Region, Size: existing.Size, MemoryMB: existing.MemoryMB}
	case in.Host != "":
		name := in.Server
		if name == "" {
			name = hostAddress(in.Host)
		}
		p.Target = Target{Server: name, Host: in.Host, Address: hostAddress(in.Host), Provider: "ssh"}
	case in.Server != "":
		return commands.Errorf("UNKNOWN_SERVER", commands.ExitUsage,
			"add --host user@address to use an existing server under this name, or --new to create it; `paasout servers list` shows known servers",
			"no server named %q in your inventory", in.Server)
	default:
		return missingTarget()
	}
	return planExistingServer(ctx, p, app, b, progress)
}

func missingTarget() error {
	hint := "choose where the app goes: --new [--server <name>] to create a DigitalOcean droplet, --host user@address for an existing server"
	if servers, _ := state.Servers(); len(servers) > 0 {
		var names []string
		for _, s := range servers {
			names = append(names, s.Name)
		}
		hint += ", or --server with one of yours: " + strings.Join(names, ", ")
	}
	return commands.Errorf("MISSING_TARGET", commands.ExitUsage, hint, "no target server given")
}

func planNewServer(ctx context.Context, p *Plan, app *model.App, r *Report, progress func(string)) error {
	in := p.Inputs
	if in.Provider == "" {
		in.Provider = "digitalocean"
		p.Inputs.Provider = in.Provider
	}
	if in.Provider != "digitalocean" {
		return commands.Errorf("UNKNOWN_PROVIDER", commands.ExitUsage, "available: digitalocean (Hetzner and Vultr are planned); or use --host for any existing server", "provider %q isn't available yet", in.Provider)
	}
	name := in.Server
	if name == "" {
		name = "paasout-" + compose.Slug(app.Name)
		p.Inputs.Server = name
	}
	region := in.Region
	if region == "" {
		region = digitalocean.RegionFor(app.Region)
	}
	c, err := doClient()
	if err != nil {
		return commands.Errorf("NO_PROVIDER_TOKEN", commands.ExitUsage, "export DIGITALOCEAN_TOKEN=... (a token with droplet and ssh_key scopes); PaaSOut never prints it", "%v", err)
	}
	progress("reading DigitalOcean droplet sizes")
	sizes, err := c.Sizes(ctx)
	if err != nil {
		return err
	}
	var size digitalocean.Size
	var ok bool
	if in.Size != "" {
		if size, ok = digitalocean.FindSize(sizes, in.Size); !ok {
			return commands.Errorf("UNKNOWN_SIZE", commands.ExitUsage, "see https://slugs.do-api.dev for size slugs, e.g. s-2vcpu-4gb", "no droplet size %q", in.Size)
		}
	} else {
		need := r.SuggestedServerMB
		if need < 2048 {
			need = 2048 // image builds want headroom
		}
		if size, ok = digitalocean.PickSize(sizes, region, need); !ok {
			return commands.Errorf("NO_SIZE", commands.ExitUsage, "pass --size and --region explicitly", "no Basic droplet in %s has %d MB", region, need)
		}
	}
	keyPath, _, err := digitalocean.LocalPublicKey(in.SSHKey)
	if err != nil {
		return commands.Errorf("NO_SSH_KEY", commands.ExitUsage, "create one with `ssh-keygen -t ed25519` or pass --ssh-key path/to/key.pub", "%v", err)
	}
	vpc := in.VPC
	if vpc == "" && uuidRe.MatchString(app.Extra["vpc"]) && in.Region == "" {
		vpc = app.Extra["vpc"] // join the app's VPC so private database hosts keep working
	}
	p.Target = Target{Server: name, New: true, Provider: "digitalocean", Region: region, Size: size.Slug, MemoryMB: size.MemoryMB, MonthlyUSD: size.PriceMonthly, VPC: vpc}
	p.Actions = append(p.Actions,
		Action{ID: "ssh-key", Effect: commands.EffectCreate, Title: "Make sure your SSH key is on your DigitalOcean account", Detail: keyPath + " (added only if it isn't there)"},
		Action{ID: "create-server", Effect: commands.EffectCostsMoney,
			Title:  fmt.Sprintf("Create droplet %s: %s in %s, $%.2f/month", name, size.Slug, region, size.PriceMonthly),
			Detail: fmt.Sprintf("Ubuntu 24.04, %d MB RAM, %d vCPU, %d GB disk. First boot installs Docker, a firewall (ssh, 80, 443) and 2 GB swap. Reuses a PaaSOut droplet named %s if one exists.%s", size.MemoryMB, size.VCPUs, size.DiskGB, name, vpcNote(vpc))},
		Action{ID: "edge", Effect: commands.EffectCreate, Title: "Set up the server's shared edge: Caddy on ports 80/443 with automatic HTTPS", Detail: "Once per server; every app added later shares it."},
	)
	p.Capacity = &Capacity{ServerMB: size.MemoryMB, ThisAppMB: app.TotalMemoryMB(), OverheadMB: ServerOverheadMB}
	p.Capacity.Fits = p.Capacity.ThisAppMB+ServerOverheadMB <= size.MemoryMB
	p.PreviewURL = "https://" + p.App + ".<new-server-ip>.sslip.io"
	return nil
}

func planExistingServer(ctx context.Context, p *Plan, app *model.App, b *runtimes.Bundle, progress func(string)) error {
	progress("inspecting " + p.Target.Host + " (read-only)")
	facts, err := probe(ctx, p.Target.Host)
	if err != nil {
		return err
	}
	p.ServerFacts = facts
	if ip := net.ParseIP(hostAddress(p.Target.Host)); ip != nil && !ip.IsLoopback() && !ip.IsPrivate() {
		p.Target.Address = ip.String() // the address we connect to is the public one
	} else if facts.PublicIP != "" {
		p.Target.Address = facts.PublicIP
	}
	p.Target.MemoryMB = facts.MemoryMB
	if facts.Docker == "" || facts.Compose == "" {
		p.Actions = append(p.Actions, Action{ID: "install-docker", Effect: commands.EffectCreate,
			Title: "Install Docker and the Compose plugin (get.docker.com), plus git, curl and openssl if missing"})
	} else if missing := missingTools(facts); len(missing) > 0 {
		p.Actions = append(p.Actions, Action{ID: "install-tools", Effect: commands.EffectCreate, Title: "Install " + strings.Join(missing, ", ")})
	}
	if !facts.Edge {
		for port, proc := range map[string]string{"80": facts.Port80, "443": facts.Port443} {
			if proc != "" { // no PaaSOut edge here, so whatever listens (even a container) isn't ours
				what := proc
				if proc == "docker-proxy" {
					what = "A Docker container (e.g. Traefik, nginx-proxy or another platform)"
				}
				p.Gotchas = append([]gotchas.Finding{{Rule: "port-in-use", Severity: gotchas.Blocker, Title: "Port " + port + " is taken",
					Detail: fmt.Sprintf("%s already listens on port %s, where the server's edge (Caddy) must listen.", what, port),
					Fix:    "Stop it (and move its sites behind PaaSOut's Caddy), or use another server."}}, p.Gotchas...)
			}
		}
		p.Actions = append(p.Actions, Action{ID: "edge", Effect: commands.EffectCreate, Title: "Set up the server's shared edge: Caddy on ports 80/443 with automatic HTTPS", Detail: "Once per server; every app added later shares it."})
	}
	// Other apps on the server: capacity and clashes.
	capa := &Capacity{ServerMB: facts.MemoryMB, ThisAppMB: app.TotalMemoryMB(), OverheadMB: ServerOverheadMB}
	mine := map[string]bool{}
	for _, d := range b.Manifest.Domains {
		mine[d] = true
	}
	for _, m := range facts.Apps {
		if m.App == p.App {
			p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "app-exists", Severity: gotchas.Warning, Title: "The app is already on this server",
				Detail: fmt.Sprintf("%s is already deployed here; applying replaces its files and redeploys it.", p.App),
				Fix:    "Pass --name to deploy a second copy under another name."})
			continue
		}
		capa.OtherApps = append(capa.OtherApps, m.App)
		capa.OtherAppsMB += m.MemoryMB
		for _, d := range m.Domains {
			if mine[d] {
				p.Gotchas = append([]gotchas.Finding{{Rule: "domain-clash", Severity: gotchas.Blocker, Title: "Domain already served on this server",
					Detail: fmt.Sprintf("%s is already routed to app %s on this server.", d, m.App),
					Fix:    "Remove it from one of the apps first."}}, p.Gotchas...)
			}
		}
	}
	capa.Fits = capa.OtherAppsMB+capa.ThisAppMB+capa.OverheadMB <= capa.ServerMB
	p.Capacity = capa
	if !capa.Fits && capa.ServerMB > 0 {
		p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "capacity", Severity: gotchas.Warning, Title: "The server may be too small",
			Detail: fmt.Sprintf("Apps here reserve %d MB (%d for this one) plus ~%d MB for the system, on a %d MB server. Containers are capped at their old platform sizes, so real use is often lower.",
				capa.OtherAppsMB+capa.ThisAppMB, capa.ThisAppMB, capa.OverheadMB, capa.ServerMB),
			Fix: "Watch `free -m` after deploy, or resize the server (on DigitalOcean: Resize, then reboot)."})
	}
	if p.Target.Address != "" {
		p.PreviewURL = "https://" + p.App + "." + p.Target.Address + ".sslip.io"
	}
	return nil
}

func addAppActions(p *Plan, app *model.App, b *runtimes.Bundle) {
	var long, pre []string
	for _, c := range app.Components {
		switch {
		case c.Kind == model.KindService || c.Kind == model.KindWorker:
			long = append(long, c.Name)
		case c.Kind == model.KindJob && c.Trigger == model.TriggerPreDeploy:
			pre = append(pre, c.Name)
		}
	}
	p.Actions = append(p.Actions,
		Action{ID: "upload", Effect: commands.EffectCreate, Title: fmt.Sprintf("Upload %d files to %s", len(b.Files), b.Dir),
			Detail: fmt.Sprintf("compose.yml, Caddyfile, deploy.sh, and secrets.env with %d values (never shown). Inspect them with `paasout export`.", len(b.SecretKeys))},
	)
	detail := "Builds images on the server, then starts " + strings.Join(long, ", ")
	if len(pre) > 0 {
		detail = "Builds images on the server, runs " + strings.Join(pre, ", ") + " first, then starts " + strings.Join(long, ", ")
	}
	p.Actions = append(p.Actions, Action{ID: "deploy", Effect: commands.EffectCreate, Title: "Build and start " + p.App, Detail: detail + "; the old platform keeps running untouched."})
}

func missingTools(f *ssh.Facts) []string {
	var out []string
	for _, t := range []string{"git", "curl", "openssl"} {
		if !f.Tools[t] {
			out = append(out, t)
		}
	}
	return out
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func vpcNote(vpc string) string {
	if vpc == "" {
		return ""
	}
	return " Joins VPC " + vpc + "."
}

// hostAddress is the address part of user@address.
func hostAddress(host string) string {
	if i := strings.LastIndex(host, "@"); i >= 0 {
		return host[i+1:]
	}
	return host
}

// planID hashes everything that defines what apply will do (not volatile facts like free RAM).
func planID(p *Plan) string {
	type rule struct{ Rule, Severity string }
	var gs []rule
	for _, g := range p.Gotchas {
		gs = append(gs, rule{g.Rule, string(g.Severity)})
	}
	in := p.Inputs
	data, _ := json.Marshal(struct {
		Inputs  Inputs
		Target  Target
		Actions []Action
		Files   []FileRef
		Secrets []string
		Missing []string
		Gotchas []rule
	}{in, p.Target, p.Actions, p.Files, p.SecretKeys, p.MissingSecrets, gs})
	sum := sha256.Sum256(data)
	return "plan_" + hex.EncodeToString(sum[:])[:16]
}

// SavePlan writes the plan as JSON.
func SavePlan(p *Plan, path string) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// ReadPlan reads a plan file.
func ReadPlan(path string) (*Plan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, commands.Errorf("PLAN_UNREADABLE", commands.ExitUsage, "create one with `paasout plan`", "cannot read plan %s: %v", path, err)
	}
	var p Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, commands.Errorf("PLAN_INVALID", commands.ExitUsage, "create a fresh one with `paasout plan`", "%s is not a PaaSOut plan: %v", path, err)
	}
	return &p, nil
}

// Text renders a plan compactly.
func (p *Plan) Text() string {
	var b strings.Builder
	where := p.Target.Server
	if p.Target.New {
		where += " (new " + p.Target.Provider + " server)"
	} else {
		where += " (" + p.Target.Host + ")"
	}
	fmt.Fprintf(&b, "Plan %s: move %s to %s with %s.\n", p.PlanID, p.App, where, p.Runtime)
	for i, a := range p.Actions {
		fmt.Fprintf(&b, "  %d. [%s] %s\n", i+1, a.Effect, a.Title)
	}
	if c := p.Capacity; c != nil && c.ServerMB > 0 {
		others := ""
		if len(c.OtherApps) > 0 {
			others = fmt.Sprintf(" + %d MB for %s", c.OtherAppsMB, strings.Join(c.OtherApps, ", "))
		}
		fit := "fits"
		if !c.Fits {
			fit = "TIGHT"
		}
		fmt.Fprintf(&b, "Capacity: %d MB for this app%s + ~%d MB system, on %d MB: %s.\n", c.ThisAppMB, others, c.OverheadMB, c.ServerMB, fit)
	}
	if p.Target.MonthlyUSD > 0 {
		fmt.Fprintf(&b, "New cost: $%.2f/month for the server.\n", p.Target.MonthlyUSD)
	}
	if p.PreviewURL != "" {
		fmt.Fprintf(&b, "Preview URL after apply: %s\n", p.PreviewURL)
	}
	if len(p.MissingSecrets) > 0 {
		fmt.Fprintf(&b, "Missing secrets (%d): %s\n", len(p.MissingSecrets), strings.Join(p.MissingSecrets, ", "))
	}
	counts := gotchas.Count(p.Gotchas)
	fmt.Fprintf(&b, "Gotchas: %d blocker, %d warning, %d handled/info.\n", counts[gotchas.Blocker], counts[gotchas.Warning], counts[gotchas.Info])
	for _, g := range p.Gotchas {
		if g.Severity == gotchas.Blocker {
			fmt.Fprintf(&b, "  [blocker] %s: %s Fix: %s\n", g.Title, g.Detail, g.Fix)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
