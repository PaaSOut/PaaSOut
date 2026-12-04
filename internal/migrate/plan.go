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
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/pricing"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/providers/digitalocean"
	"github.com/hillelcoren/paasout/internal/providers/ssh"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/secrets"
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
	Provider string `json:"provider,omitempty"` // for New
	Region   string `json:"region,omitempty"`
	Size     string `json:"size,omitempty"`
	SSHKey   string `json:"ssh_key,omitempty"` // public key path for a new server
	VPC      string `json:"vpc,omitempty"`     // for New: the provider's private network id
	EnvFile  string `json:"env_file,omitempty"`
	Repo     string `json:"repo,omitempty"`
	// CurrentCost is the app's monthly bill on its PaaS today (USD), for the savings line.
	CurrentCost float64 `json:"current_cost,omitempty"`
	// Databases is "attach" (default: managed databases stay where they are) or "move" (recreate
	// them on the server and copy their data).
	Databases string `json:"databases,omitempty"`
	// DBEngine names the engine of a database PaaSOut can't identify (mysql, postgres).
	DBEngine string `json:"db_engine,omitempty"`
	// Keep names components and databases that stay where they are (--keep), sorted.
	Keep []string `json:"keep,omitempty"`
	// Skip names features PaaSOut would add on the server that this plan opts out of (--skip;
	// see Features), sorted.
	Skip []string `json:"skip,omitempty"`
}

// DataCopy is one database whose data apply copies onto the server.
type DataCopy struct {
	Database string       `json:"database"`
	Engine   model.Engine `json:"engine"`
	From     string       `json:"from"`     // the old database, without credentials
	EnvKeys  []string     `json:"env_keys"` // where its old connection comes from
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
	SSHUser    string  `json:"ssh_user,omitempty"` // for new servers
}

// Action is one step apply will take.
type Action = runtimes.Action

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
	// DatabaseMB is the part of ThisAppMB allowed for the app's databases on the server.
	DatabaseMB int  `json:"database_memory_mb,omitempty"`
	OverheadMB int  `json:"overhead_mb"`
	Fits       bool `json:"fits"`
	// DiskFreeGB is the server's free disk (a new server's whole disk), when known.
	DiskFreeGB int `json:"disk_free_gb,omitempty"`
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
	FromSource     []string          `json:"secrets_from_source,omitempty"` // read from the source at apply
	MissingSecrets []string          `json:"missing_secrets,omitempty"`
	Gotchas        []gotchas.Finding `json:"gotchas"`
	Blockers       int               `json:"blockers"`
	Capacity       *Capacity         `json:"capacity,omitempty"`
	PreviewURL     string            `json:"preview_url,omitempty"`
	// DataCopies are the databases whose data apply copies onto the server (--databases move).
	DataCopies []DataCopy `json:"data_copies,omitempty"`
	// Placement says, for each component and database, whether it moves or stays (--keep).
	Placement []Placement `json:"placement,omitempty"`
	// Savings compares today's cost with the new one (estimate; not part of the plan id).
	Savings     *pricing.Savings `json:"savings,omitempty"`
	ServerFacts *runtimes.Facts  `json:"server_facts,omitempty"`
}

// Built is a plan plus the in-memory things apply needs.
type Built struct {
	Plan    *Plan
	App     *model.App
	Bundle  *runtimes.Bundle
	Runtime runtimes.Runtime
}

// Planner hooks (overridable in tests).
var (
	probe = func(ctx context.Context, host string) (*runtimes.Facts, error) {
		return ssh.Server{Target: host}.Probe(ctx)
	}
	getProvider = providers.Get
)

// BuildPlan computes a plan. It only reads: the source, the env file's keys, the server
// (read-only probe) or the provider's sizes.
func BuildPlan(ctx context.Context, in Inputs, progress func(string)) (*Built, error) {
	return buildPlan(ctx, in, progress, false)
}

// buildPlan is BuildPlan; forceNew plans --new as a new server even though PaaSOut's server of
// that name is in the inventory (see Verify).
func buildPlan(ctx context.Context, in Inputs, progress func(string), forceNew bool) (*Built, error) {
	if progress == nil {
		progress = func(string) {}
	}
	if in.Runtime == "" {
		in.Runtime = "compose"
	}
	in.Keep = KeepNames(in.Keep)
	skip, err := SkipNames(in.Skip)
	if err != nil {
		return nil, err
	}
	in.Skip = skip
	rt, ok := runtimes.Get(in.Runtime)
	if !ok {
		return nil, commands.Errorf("UNKNOWN_RUNTIME", commands.ExitUsage, "available: "+strings.Join(runtimes.Names(), ", ")+"; see `paasout targets`", "runtime %q isn't available", in.Runtime)
	}
	progress("reading " + in.Source)
	app, err := Load(ctx, in.Source)
	if err != nil {
		return nil, sourceError(err)
	}
	values := map[string]string{}
	if in.EnvFile != "" {
		if values, err = secrets.ReadEnvFile(in.EnvFile); err != nil {
			return nil, commands.Errorf("ENV_FILE", commands.ExitUsage, "check the path and KEY=VALUE format", "cannot read the env file: %v", err)
		}
	}
	copies, dbFindings, keep, err := prepareDatabases(app, in, values)
	if err != nil {
		return nil, err
	}
	// From here on the app is what moves: kept components are out of it for every runtime,
	// for the server's size and for the savings.
	kept := split(app, keep)
	app = kept.App
	mounted := app // what the runtime mounts: no volumes with --skip volumes
	if in.Skipped("volumes") {
		mounted = withoutVolumes(app)
	}
	bundle, err := rt.Generate(mounted, runtimes.Options{AppName: in.Name, Skip: in.Skip})
	if err != nil {
		return nil, err
	}
	if err := checkAppName(bundle.App, in.Name != ""); err != nil {
		return nil, err
	}
	envKeys, err := EnvKeys(in.EnvFile)
	if err != nil {
		return nil, commands.Errorf("ENV_FILE", commands.ExitUsage, "check the path and KEY=VALUE format", "cannot read the env file: %v", err)
	}
	report := Analyze(app, bundle.App, in.Runtime, in.Repo, envKeys, bundle.SecretKeys, in.Skip)
	report.Place(kept)

	p := &Plan{
		SchemaVersion: commands.SchemaVersion, CreatedAt: time.Now().UTC(), Inputs: in,
		App: bundle.App, Source: app.Source, Runtime: in.Runtime,
		SecretKeys: bundle.SecretKeys, FromSource: report.FromSource, MissingSecrets: report.MissingSecrets, Gotchas: append(dbFindings, report.Gotchas...),
		DataCopies: copies, Placement: report.Placement,
	}
	missingDB, readableDB := sourceKeyStatus(app, copies, values)
	p.MissingSecrets = append(p.MissingSecrets, missingDB...)
	p.FromSource = append(p.FromSource, readableDB...)
	if len(copies) > 0 && !rt.Info().DataMove {
		p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "data-move-runtime", Severity: gotchas.Blocker, Title: "This runtime can't take a data copy yet",
			Detail: "Copying database data is supported on " + strings.Join(dataMoveRuntimes(), ", ") + ".",
			Fix:    "Use one of those runtimes, or --databases attach to keep the database where it is."})
	}
	for _, f := range bundle.Files {
		sum := sha256.Sum256(f.Content)
		p.Files = append(p.Files, FileRef{Path: f.Path, SHA256: hex.EncodeToString(sum[:]), Bytes: len(f.Content)})
	}
	if err := resolveTarget(ctx, p, app, bundle, report, progress, forceNew); err != nil {
		return nil, err
	}
	settings := map[string]bool{}
	for _, k := range envKeys {
		settings[k] = true
	}
	sp := rt.PlanServer(runtimes.ServerState{New: p.Target.New, Facts: p.ServerFacts, Bundle: bundle, Settings: settings})
	p.Actions = append(p.Actions, sp.Actions...)
	if a, sizeGB := volumeAction(mounted); a != nil {
		p.Actions = append(p.Actions, *a)
		if p.Capacity != nil {
			p.Gotchas = append(p.Gotchas, volumeDiskFinding(sizeGB, p.Capacity.DiskFreeGB)...)
		}
	}
	for _, c := range copies {
		p.Actions = append(p.Actions, Action{ID: "copy-data-" + c.Database, Effect: commands.EffectCreate,
			Title:  fmt.Sprintf("Copy the data of %s (%s) onto the server", c.Database, c.From),
			Detail: "A test copy, then a row-count check of every table. The old app keeps running and writing to the old database; `paasout cutover` makes the final copy when you switch. Needs the old database to accept connections from the server (trusted sources / firewall)."})
	}
	planBackups(p, app, rt, settings)
	p.Gotchas = append(sp.Findings, p.Gotchas...)
	sortFindings(p.Gotchas)
	for _, g := range p.Gotchas {
		if g.Severity == gotchas.Blocker {
			p.Blockers++
		}
	}
	p.PlanID = planID(p, settingsDigest(values))
	p.Savings = savings(ctx, app, p)
	return &Built{Plan: p, App: app, Bundle: bundle, Runtime: rt}, nil
}

// savings compares the app's current cost with what the target adds: a new server's price, or
// nothing for a server that's already paid for.
func savings(ctx context.Context, app *model.App, p *Plan) *pricing.Savings {
	cur := pricing.Estimate(ctx, app, p.Inputs.CurrentCost)
	if p.Target.New {
		name := p.Target.Provider
		if prov, ok := getProvider(p.Target.Provider); ok {
			name = prov.Info().Title
		}
		return keptOnBill(pricing.Compare(cur, p.Target.MonthlyUSD, pricing.NewServerBasis(name, p.Target.Size)), p.Inputs)
	}
	basis := "your existing server " + p.Target.Server + ", already paid for"
	if p.Capacity != nil && len(p.Capacity.OtherApps) > 0 {
		basis += " and shared with " + strings.Join(p.Capacity.OtherApps, ", ")
	}
	s := keptOnBill(pricing.Compare(cur, 0, basis), p.Inputs)
	if s != nil {
		s.ExistingServer = true
	}
	return s
}

// keptOnBill notes the kept parts (--keep) that today's cost includes: --current-cost is the
// whole bill, and they go on billing on the old platform. A source's own estimate prices only
// what moves, so it has none.
func keptOnBill(s *pricing.Savings, in Inputs) *pricing.Savings {
	if s != nil && in.CurrentCost > 0 {
		s.KeptOnBill = in.Keep
	}
	return s
}

// checkAppName refuses an app name on the server that model.ValidAppName doesn't take (runs of
// hyphens: acme---staging would share acme-staging's volumes), suggesting one it does. fromFlag
// says the name came from --name rather than the source.
func checkAppName(name string, fromFlag bool) error {
	if model.ValidAppName(name) {
		return nil
	}
	code, what := "BAD_APP", "the app's name"
	if fromFlag {
		code, what = "BAD_FLAG", "--name"
	}
	return commands.Errorf(code, commands.ExitUsage, "pass --name "+model.Slug(name)+" (or another name of that form)",
		"%s %q can't be the app's name on the server: it takes lowercase letters, digits and single hyphens, so that no two apps share a volume or a cron file", what, name)
}

func sourceError(err error) error {
	type hinter interface{ Hint() string }
	if h, ok := err.(hinter); ok {
		return commands.Errorf("SOURCE_UNREADABLE", commands.ExitUsage, h.Hint(), "%v", err)
	}
	return commands.Errorf("SOURCE_UNREADABLE", commands.ExitUsage, "pass a spec file, a repo directory, or an API reference such as do:<app-id>; `paasout sources` lists them", "%v", err)
}

func sortFindings(fs []gotchas.Finding) {
	rank := map[gotchas.Severity]int{gotchas.Blocker: 0, gotchas.Warning: 1, gotchas.Info: 2}
	sort.SliceStable(fs, func(i, j int) bool { return rank[fs[i].Severity] < rank[fs[j].Severity] })
}

func resolveTarget(ctx context.Context, p *Plan, app *model.App, b *runtimes.Bundle, r *Report, progress func(string), forceNew bool) error {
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
	case in.New && existing != nil && existing.CreatedBy == "paasout" && forceNew:
		// Verify, for the plan whose own apply created it: recompute the new-server plan.
		return planNewServer(ctx, p, app, r, progress)
	case in.New && existing != nil && existing.CreatedBy == "paasout":
		// PaaSOut already created it (e.g. an earlier apply): plan it as the existing server it
		// is, so every check (other apps, capacity, clashes) runs against what's really there.
		p.Inputs.New = false
		p.Target = fromInventory(existing)
	case in.New && existing != nil:
		return commands.Errorf("SERVER_EXISTS", commands.ExitUsage,
			"drop --new to put the app next to what's on it, or choose another --server name",
			"you already have a server named %q (paasout servers list shows it)", existing.Name)
	case in.New:
		return planNewServer(ctx, p, app, r, progress)
	case existing != nil:
		p.Target = fromInventory(existing)
	case in.Host != "":
		name := in.Server
		if name == "" {
			name = hostAddress(in.Host)
		}
		p.Target = Target{Server: name, Host: in.Host, Address: hostAddress(in.Host), Provider: "ssh"}
	case in.Server != "":
		return commands.Errorf("UNKNOWN_SERVER", commands.ExitUsage,
			"`paasout servers list` shows your servers. To use a server you already run under this name, add --host user@address; to create it, add --new",
			"no server named %q", in.Server)
	default:
		return missingTarget()
	}
	return planExistingServer(ctx, p, app, b, progress)
}

func fromInventory(s *state.Server) Target {
	return Target{Server: s.Name, Host: s.Host, Address: s.Address, Provider: s.Provider, Region: s.Region, Size: s.Size, MemoryMB: s.MemoryMB}
}

func missingTarget() error {
	hint := "choose where the app goes: --new [--provider " + strings.Join(providers.Names(), "|") + "] to create a server, or --host user@address for one you already run"
	if servers, _ := state.Servers(); len(servers) > 0 {
		var names []string
		for _, s := range servers {
			names = append(names, s.Name)
		}
		hint += ", or --server NAME to put it next to an app you've moved: " + strings.Join(names, ", ")
	}
	return commands.Errorf("MISSING_TARGET", commands.ExitUsage, hint, "no server given")
}

// regionFor picks the new server's region: as given, the same DO region for App Platform apps
// (so the droplet can join the app's VPC), or the provider's region nearest the app's.
func regionFor(prov providers.Provider, app *model.App, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if prov.Info().Name == "digitalocean" && app.Source.Kind == "digitalocean-app-platform" {
		if r, ok := digitalocean.RegionForAppPlatform(app.Region); ok {
			return r
		}
	}
	return prov.RegionFor(providers.AreaOf(app.Region))
}

func planNewServer(ctx context.Context, p *Plan, app *model.App, r *Report, progress func(string)) error {
	in := p.Inputs
	if in.Provider == "" {
		in.Provider = "digitalocean"
		p.Inputs.Provider = in.Provider
	}
	prov, ok := getProvider(in.Provider)
	if !ok {
		return commands.Errorf("UNKNOWN_PROVIDER", commands.ExitUsage, "available: "+strings.Join(providers.Names(), ", ")+"; or use --host for any existing server", "no provider %q", in.Provider)
	}
	info := prov.Info()
	name := in.Server
	if name == "" {
		name = "paasout-" + compose.Slug(app.Name)
		p.Inputs.Server = name
	}
	region := regionFor(prov, app, in.Region)
	c, err := prov.Client()
	if err != nil {
		return commands.AsError(err)
	}
	progress("reading " + info.Title + " server sizes")
	sizes, err := c.Sizes(ctx)
	if err != nil {
		return err
	}
	var size providers.Size
	if in.Size != "" {
		if size, ok = providers.FindSize(sizes, in.Size); !ok {
			return commands.Errorf("UNKNOWN_SIZE", commands.ExitUsage, "size slugs: "+info.SizeHelp, "%s has no size %q", info.Title, in.Size)
		}
		if len(size.Regions) > 0 && !slices.Contains(size.Regions, region) {
			return commands.Errorf("SIZE_NOT_IN_REGION", commands.ExitUsage, "choose a --region where it's offered ("+strings.Join(size.Regions, ", ")+") or another --size",
				"%s doesn't offer size %s in %s", info.Title, in.Size, region)
		}
	} else {
		need := r.SuggestedServerMB
		if need < 2048 {
			need = 2048 // image builds want headroom
		}
		if size, ok = providers.PickSize(sizes, region, need); !ok {
			return commands.Errorf("NO_SIZE", commands.ExitUsage, "pass --size and --region explicitly; size slugs: "+info.SizeHelp, "no shared-CPU %s size in %s has %d MB", info.Title, region, need)
		}
	}
	keyPath, _, err := providers.LocalPublicKey(in.SSHKey)
	if err != nil {
		return commands.Errorf("NO_SSH_KEY", commands.ExitUsage, "create one with `ssh-keygen -t ed25519` or pass --ssh-key path/to/key.pub", "%v", err)
	}
	vpc := in.VPC
	if vpc == "" && info.Name == "digitalocean" && uuidRe.MatchString(app.Extra["vpc"]) && in.Region == "" {
		vpc = app.Extra["vpc"] // join the app's VPC so private database hosts keep working
	}
	p.Target = Target{Server: name, New: true, Provider: info.Name, Region: region, Size: size.Slug, MemoryMB: size.MemoryMB,
		MonthlyUSD: size.PriceMonthly, VPC: vpc, SSHUser: info.SSHUser}
	price := fmt.Sprintf("$%.2f/month", size.PriceMonthly)
	if size.Currency != "" && size.Currency != "USD" {
		price = fmt.Sprintf("about $%.2f/month (billed in %s)", size.PriceMonthly, size.Currency)
	}
	p.Actions = append(p.Actions,
		Action{ID: "ssh-key", Effect: commands.EffectCreate, Title: "Make sure your SSH key is on your " + info.Title + " account", Detail: keyPath + " (added only if it isn't there)"},
		Action{ID: "create-server", Effect: commands.EffectCostsMoney,
			Title:  fmt.Sprintf("Create %s server %s: %s in %s, %s", info.Title, name, size.Slug, region, price),
			Detail: fmt.Sprintf("Ubuntu 24.04, %d MB RAM, %d vCPU, %d GB disk. First boot installs Docker, a firewall (ssh, 80, 443) and 2 GB swap%s. Reuses a PaaSOut server named %s if one exists.%s", size.MemoryMB, size.VCPUs, size.DiskGB, securityNote(in), name, vpcNote(vpc))},
	)
	p.Capacity = &Capacity{ServerMB: size.MemoryMB, ThisAppMB: app.TotalMemoryMB(), DatabaseMB: app.DatabasesMemoryMB(), OverheadMB: ServerOverheadMB, DiskFreeGB: size.DiskGB}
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
	// Only the compose runtime needs the Compose plugin; the others need Docker (or install it).
	if facts.Docker == "" || (facts.Compose == "" && p.Runtime == "compose") {
		p.Actions = append(p.Actions, Action{ID: "install-docker", Effect: commands.EffectCreate,
			Title: "Install Docker and the Compose plugin (get.docker.com), plus git, curl and openssl if missing"})
	} else if missing := missingTools(facts); len(missing) > 0 {
		p.Actions = append(p.Actions, Action{ID: "install-tools", Effect: commands.EffectCreate, Title: "Install " + strings.Join(missing, ", ")})
	}
	// Other apps on the server: capacity and clashes, whatever runtime deployed them.
	capa := &Capacity{ServerMB: facts.MemoryMB, ThisAppMB: app.TotalMemoryMB(), DatabaseMB: app.DatabasesMemoryMB(), OverheadMB: ServerOverheadMB, DiskFreeGB: facts.DiskFreeGB}
	mine := map[string]bool{}
	for _, d := range b.Manifest.Domains {
		mine[d] = true
	}
	for _, m := range facts.Apps {
		if m.App == p.App {
			p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "app-exists", Severity: gotchas.Warning, Title: "The app is already on this server",
				Detail: fmt.Sprintf("%s is already deployed here (with %s); applying replaces it and redeploys.", p.App, m.Runtime),
				Fix:    "Pass --name to deploy a second copy under another name."})
			if m.Runtime != "" && m.Runtime != p.Runtime {
				p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "runtime-switch", Severity: gotchas.Blocker, Title: "The app runs on another runtime here",
					Detail: fmt.Sprintf("%s is deployed here with %s, not %s.", p.App, m.Runtime, p.Runtime),
					Fix:    "Use --runtime " + m.Runtime + ", or --name to deploy a separate copy."})
			}
			continue
		}
		capa.OtherApps = append(capa.OtherApps, m.App)
		capa.OtherAppsMB += m.MemoryMB
		for _, d := range m.Domains {
			if mine[d] {
				p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "domain-clash", Severity: gotchas.Blocker, Title: "Domain already served on this server",
					Detail: fmt.Sprintf("%s is already routed to app %s on this server.", d, m.App),
					Fix:    "Remove it from one of the apps first."})
			}
		}
	}
	p.Gotchas = append(p.Gotchas, ssh.SecurityFindings(facts)...)
	capa.Fits = capa.OtherAppsMB+capa.ThisAppMB+capa.OverheadMB <= capa.ServerMB
	p.Capacity = capa
	if !capa.Fits && capa.ServerMB > 0 {
		p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "capacity", Severity: gotchas.Warning, Title: "The server may be too small",
			Detail: fmt.Sprintf("Apps here reserve %d MB (%d for this one, its databases on the server included) plus ~%d MB for the system, on a %d MB server. Containers are capped at their old platform sizes, so real use is often lower.",
				capa.OtherAppsMB+capa.ThisAppMB, capa.ThisAppMB, capa.OverheadMB, capa.ServerMB),
			Fix: "Watch `free -m` after deploy, or resize the server at your provider (then reboot)."})
	}
	if p.Target.Address != "" {
		p.PreviewURL = "https://" + p.App + "." + p.Target.Address + ".sslip.io"
	}
	return nil
}

func missingTools(f *runtimes.Facts) []string {
	var out []string
	for _, t := range []string{"git", "curl", "openssl"} {
		if !f.Tools[t] {
			out = append(out, t)
		}
	}
	return out
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func securityNote(in Inputs) string {
	if in.Skipped(SecurityUpdates) {
		return " (no automatic security updates or SSH hardening: --skip security-updates)"
	}
	return ", and turns on automatic security updates (no automatic reboots, so apps aren't restarted unexpectedly) and key-only SSH login"
}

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

// settingsDigest hashes the env file's settings (IsSetting keys: COOLIFY_URL, DOKPLOY_URL,
// PAASOUT_REGISTRY_*, PAASOUT_GIT_TOKEN...), which decide where apply deploys and as whom. Only
// the digest goes into the plan id; the values never reach the plan.
func settingsDigest(values map[string]string) string {
	h := sha256.New()
	for _, k := range secrets.Keys(values) {
		if IsSetting(k) {
			fmt.Fprintf(h, "%s=%q\n", k, values[k])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// planID hashes everything that defines what apply will do (not volatile facts like free RAM),
// including the digest of the env file's settings.
func planID(p *Plan, settings string) string {
	type rule struct{ Rule, Severity string }
	var gs []rule
	for _, g := range p.Gotchas {
		gs = append(gs, rule{g.Rule, string(g.Severity)})
	}
	in := p.Inputs
	data, _ := json.Marshal(struct {
		Inputs   Inputs
		Target   Target
		Actions  []Action
		Files    []FileRef
		Secrets  []string
		Missing  []string
		Gotchas  []rule
		Settings string
	}{in, p.Target, p.Actions, p.Files, p.SecretKeys, p.MissingSecrets, gs, settings})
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
		return nil, commands.Errorf("PLAN_UNREADABLE", commands.ExitUsage, "check the path, or make the plan with `paasout plan`", "can't read the plan file %s: %v", path, err)
	}
	var p Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, commands.Errorf("PLAN_INVALID", commands.ExitUsage, "make a fresh one with `paasout plan`", "%s isn't a PaaSOut plan file: %v", path, err)
	}
	return &p, nil
}

// providerTitle names a provider for people (Hetzner Cloud, not hetzner).
func providerTitle(name string) string {
	if p, ok := providers.Get(name); ok {
		return p.Info().Title
	}
	return name
}

// runtimeTitle names a runtime for people (Docker Compose + Caddy, not compose).
func runtimeTitle(name string) string {
	if r, ok := runtimes.Get(name); ok {
		return r.Info().Title
	}
	return name
}

// GotchaLine counts the gotchas for people: "Gotchas: 0 blockers, 2 warnings, 5 handled for you."
func GotchaLine(c map[gotchas.Severity]int) string {
	return fmt.Sprintf("Gotchas: %s, %s, %d handled for you.", countOf(c[gotchas.Blocker], "blocker"), countOf(c[gotchas.Warning], "warning"), c[gotchas.Info])
}

// countOf is "1 blocker" or "2 blockers".
func countOf(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// Text renders a plan compactly.
func (p *Plan) Text() string {
	var b strings.Builder
	where := p.Target.Server
	if p.Target.New {
		where += " (new " + providerTitle(p.Target.Provider) + " server)"
	} else {
		where += " (" + p.Target.Host + ")"
	}
	fmt.Fprintf(&b, "Plan %s: move %s to %s, run by %s.\n", p.PlanID, p.App, where, runtimeTitle(p.Runtime))
	if len(p.Placement) > 0 {
		b.WriteString("What moves and what stays:\n")
		for _, pl := range p.Placement {
			fmt.Fprintf(&b, "  - %s\n", pl.Line())
		}
	}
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
		this := fmt.Sprintf("%d MB for this app", c.ThisAppMB)
		if c.DatabaseMB > 0 {
			this += fmt.Sprintf(" (%d MB of it for its databases on the server)", c.DatabaseMB)
		}
		fmt.Fprintf(&b, "Capacity: %s%s + ~%d MB system, on %d MB: %s.\n", this, others, c.OverheadMB, c.ServerMB, fit)
	}
	if p.Target.MonthlyUSD > 0 {
		fmt.Fprintf(&b, "New cost: $%.2f/month for the server.\n", p.Target.MonthlyUSD)
	}
	if p.Savings != nil {
		b.WriteString(p.Savings.Text() + "\n")
	}
	if p.PreviewURL != "" {
		fmt.Fprintf(&b, "Preview URL after apply: %s\n", p.PreviewURL)
	}
	if len(p.MissingSecrets) > 0 {
		fmt.Fprintf(&b, "Missing secrets (%d): %s\n", len(p.MissingSecrets), strings.Join(p.MissingSecrets, ", "))
	}
	b.WriteString(GotchaLine(gotchas.Count(p.Gotchas)) + "\n")
	for _, g := range p.Gotchas {
		if g.Severity == gotchas.Info {
			continue
		}
		fmt.Fprintf(&b, "  [%s] %s: %s", g.Severity, g.Title, g.Detail)
		if g.Fix != "" {
			b.WriteString(" Fix: " + g.Fix)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
