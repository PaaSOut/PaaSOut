// Package migrate is the engine: analyze an app, plan its move to a server (new or existing,
// alone or next to other apps), and apply exactly that plan.
package migrate

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/pricing"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/sources"
)

// Report is the result of analyzing an app: what it is, what moves automatically, what
// needs a person, and which secrets must be supplied. It never contains secret values.
type Report struct {
	App            string                   `json:"app"`
	Source         model.Origin             `json:"source"`
	Region         string                   `json:"region,omitempty"`
	Components     []ComponentSummary       `json:"components"`
	Databases      []model.Database         `json:"databases,omitempty"`
	Domains        []string                 `json:"domains,omitempty"`
	SecretKeys     []string                 `json:"secret_keys,omitempty"`
	FromSource     []string                 `json:"secrets_from_source,omitempty"` // the source reads these itself at apply
	MissingSecrets []string                 `json:"missing_secrets,omitempty"`
	Gotchas        []gotchas.Finding        `json:"gotchas"`
	Counts         map[gotchas.Severity]int `json:"counts"`
	// MemoryMB is the RAM what moves needs: its services and workers, and DatabaseMB.
	MemoryMB int `json:"memory_mb"`
	// DatabaseMB is the part of MemoryMB allowed for databases that run on the server (moved,
	// or dev databases recreated there).
	DatabaseMB int `json:"database_memory_mb,omitempty"`
	// SuggestedServerMB is RAM for a server running only this app (app + OS, Docker, Caddy, builds).
	SuggestedServerMB int      `json:"suggested_server_memory_mb"`
	Unmapped          []string `json:"unmapped,omitempty"`
	// CurrentCost is what the app costs on its PaaS today, when known.
	CurrentCost *pricing.Current `json:"current_cost,omitempty"`
	// Placement says, for each component and database, whether it moves or stays, and how to
	// change that (--keep NAME, --databases move).
	Placement []Placement `json:"placement"`
}

// ComponentSummary is one component in a report.
type ComponentSummary struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Build     string   `json:"build"`
	Command   string   `json:"command,omitempty"`
	Instances int      `json:"instances,omitempty"`
	MemoryMB  int      `json:"memory_mb,omitempty"`
	HTTPPort  int      `json:"http_port,omitempty"`
	Routes    []string `json:"routes,omitempty"`
	When      string   `json:"when,omitempty"` // jobs: pre_deploy, schedule "0 3 * * *", ...
}

// ServerOverheadMB is RAM kept for the OS, Docker, Caddy and image builds.
const ServerOverheadMB = 1024

// Load reads an app from a source reference.
func Load(ctx context.Context, source string) (*model.App, error) {
	return sources.Load(ctx, source)
}

// Analyze builds a report. name is the app's name on the server (the bundle's; "" for the app's
// own); envKeys are the keys of a supplied env file (nil if none); skip names the features the
// plan leaves out (--skip).
func Analyze(app *model.App, name, runtime, repoDir string, envKeys, secretKeys, skip []string) *Report {
	r := &Report{App: app.Name, Source: app.Source, Region: app.Region, Databases: app.Databases, Unmapped: app.Unmapped,
		Placement: placements(app, nil)}
	for _, c := range app.Components {
		r.Components = append(r.Components, summarize(c))
	}
	for _, d := range app.Domains {
		r.Domains = append(r.Domains, d.Name)
	}
	r.SecretKeys = secretKeys
	if r.SecretKeys == nil {
		r.SecretKeys = app.SecretNames()
	}
	have := map[string]bool{}
	for _, k := range envKeys {
		have[k] = true
	}
	readable := map[string]bool{}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			readable[e.Key] = true
		}
	}
	for _, k := range r.SecretKeys {
		switch {
		case have[k]:
		case readable[k]:
			r.FromSource = append(r.FromSource, k)
		default:
			r.MissingSecrets = append(r.MissingSecrets, k)
		}
	}
	r.Gotchas = gotchas.Check(gotchas.Input{App: app, Name: name, Runtime: runtime, RepoDir: repoDir, Skip: skip})
	r.Counts = gotchas.Count(r.Gotchas)
	r.MemoryMB, r.DatabaseMB = app.TotalMemoryMB(), app.DatabasesMemoryMB()
	r.SuggestedServerMB = r.MemoryMB + ServerOverheadMB
	return r
}

func summarize(c model.Component) ComponentSummary {
	cs := ComponentSummary{Name: c.Name, Kind: string(c.Kind), Build: buildDesc(c.Build), Command: c.Command,
		Instances: c.Instances, MemoryMB: c.MemoryMB, HTTPPort: c.HTTPPort}
	for _, rt := range c.Routes {
		cs.Routes = append(cs.Routes, rt.Domain+rt.Path)
	}
	if c.Kind == model.KindJob {
		cs.When = string(c.Trigger)
		if c.Schedule != "" {
			cs.When += " " + c.Schedule
		}
	}
	return cs
}

// Place adds what --keep decided to a report made from the app that moves: the kept components
// (listed in the source's order, marked as staying), where everything goes, and the findings.
// Memory and the suggested server size stay those of what moves.
func (r *Report) Place(k *Kept) {
	r.Placement = k.Placement
	if len(k.Components) > 0 {
		have := map[string]ComponentSummary{}
		for _, c := range r.Components {
			have[c.Name] = c
		}
		r.Components = nil
		for _, c := range k.full.Components {
			if s, ok := have[c.Name]; ok {
				r.Components = append(r.Components, s)
			} else {
				r.Components = append(r.Components, summarize(c))
			}
		}
	}
	r.Gotchas = append(r.Gotchas, k.Findings...)
	sortFindings(r.Gotchas)
	r.Counts = gotchas.Count(r.Gotchas)
}

func (r *Report) placement(typ, name string) (Placement, bool) {
	for _, p := range r.Placement {
		if p.Type == typ && p.Name == name {
			return p, true
		}
	}
	return Placement{}, false
}

func buildDesc(b model.Build) string {
	switch {
	case b.Image != nil:
		return "image " + b.Image.String()
	case b.Git != nil && b.Dockerfile != "":
		return fmt.Sprintf("%s@%s, Dockerfile %s", b.Git.Repo, b.Git.Branch, b.Dockerfile)
	case b.Git != nil:
		s := fmt.Sprintf("%s@%s, buildpack", b.Git.Repo, b.Git.Branch)
		if b.Buildpack != "" {
			s += " (" + b.Buildpack + ")"
		}
		return s
	}
	return "none"
}

// Text renders a report compactly for people and agents.
func (r *Report) Text() string {
	var b strings.Builder
	stay := 0
	for _, p := range r.Placement {
		if p.Type == "component" && !p.Moves {
			stay++
		}
	}
	ram := fmt.Sprintf("~%d MB RAM", r.MemoryMB)
	if r.DatabaseMB > 0 {
		ram += fmt.Sprintf(" (%d MB of it for the databases on the server)", r.DatabaseMB)
	}
	if stay > 0 {
		fmt.Fprintf(&b, "%s (%s, %s): %d components, %d staying on %s; what moves needs %s, and a server for it alone ~%d MB.\n",
			r.App, r.Source.Kind, r.Source.Ref, len(r.Components), stay, PlatformTitle(r.Source.Kind), ram, r.SuggestedServerMB)
	} else {
		fmt.Fprintf(&b, "%s (%s, %s): %d components, %s; a server for it alone needs ~%d MB.\n",
			r.App, r.Source.Kind, r.Source.Ref, len(r.Components), ram, r.SuggestedServerMB)
	}
	for _, c := range r.Components {
		line := fmt.Sprintf("  - %s [%s] %s", c.Name, c.Kind, c.Build)
		if c.When != "" {
			line += ", runs " + c.When
		}
		if c.Instances > 1 {
			line += fmt.Sprintf(", %d instances", c.Instances)
		}
		if p, ok := r.placement("component", c.Name); ok {
			line += ": " + p.Text()
		}
		b.WriteString(line + "\n")
	}
	for _, d := range r.Databases {
		kind := "dev database (recreated on the server)"
		if d.Managed {
			kind = "managed cluster (stays attached)"
		}
		p, placed := r.placement("database", d.Name)
		if placed {
			kind = "dev database"
			if d.Managed || d.Moved {
				kind = "managed cluster"
			}
		}
		engine := string(d.Engine)
		if d.Engine == model.EngineOther {
			engine = "engine unknown"
		}
		if d.Inferred {
			kind += ", found through " + strings.Join(keyList(d.EnvKeys), ", ")
		}
		if placed {
			kind += ": " + p.Text()
		}
		fmt.Fprintf(&b, "  - database %s [%s] %s\n", d.Name, engine, kind)
	}
	if len(r.Domains) > 0 {
		fmt.Fprintf(&b, "Domains: %s\n", strings.Join(r.Domains, ", "))
	}
	if len(r.SecretKeys) > 0 {
		fmt.Fprintf(&b, "Secrets to supply (%d): %s\n", len(r.SecretKeys), strings.Join(r.SecretKeys, ", "))
	}
	if len(r.FromSource) > 0 {
		fmt.Fprintf(&b, "Read from %s at apply (no env file needed, never shown) (%d): %s\n", r.Source.Kind, len(r.FromSource), strings.Join(r.FromSource, ", "))
	}
	if len(r.MissingSecrets) > 0 && (len(r.FromSource) > 0 || len(r.MissingSecrets) < len(r.SecretKeys)) {
		fmt.Fprintf(&b, "Values you must still supply in an env file (%d): %s\n", len(r.MissingSecrets), strings.Join(r.MissingSecrets, ", "))
	}
	fmt.Fprintf(&b, "Gotchas: %d blocker, %d warning, %d handled/info.\n", r.Counts[gotchas.Blocker], r.Counts[gotchas.Warning], r.Counts[gotchas.Info])
	for _, g := range r.Gotchas {
		if g.Severity == gotchas.Info {
			continue
		}
		fmt.Fprintf(&b, "  [%s] %s: %s", g.Severity, g.Title, g.Detail)
		if g.Fix != "" {
			b.WriteString(" Fix: " + g.Fix)
		}
		b.WriteString("\n")
	}
	if c := r.CurrentCost; c != nil {
		partial := ""
		if c.Partial {
			partial = ", not counting managed databases or bandwidth"
		}
		fmt.Fprintf(&b, "Today it costs about $%.2f/month (%s%s). `paasout plan` shows the cost after the move.\n", c.MonthlyUSD, c.Basis, partial)
	}
	return strings.TrimRight(b.String(), "\n")
}

// EnvKeys reads the keys (never values) of an env file; nil when path is empty.
func EnvKeys(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	m, err := secrets.ReadEnvFile(path)
	if err != nil {
		return nil, err
	}
	keys := secrets.Keys(m)
	sort.Strings(keys)
	return keys, nil
}
