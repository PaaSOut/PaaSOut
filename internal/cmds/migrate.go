// Package cmds defines every PaaSOut command in the registry. The CLI and the MCP server are
// generated from these definitions; nothing here knows which one is calling, except where a
// person's approval is required.
package cmds

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/pricing"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/state"
)

type analyzeIn struct {
	Source      string   `json:"source" cli:"arg" jsonschema:"the app to read: a spec file or repo directory (.do/app.yaml, render.yaml, fly.toml, railway.json, app.json/Procfile, vercel.json, netlify.toml, compose.yaml) or an API reference such as do:<app> or heroku:<app>; see paasout sources"`
	Runtime     string   `json:"runtime,omitempty" jsonschema:"target runtime, to tailor the gotchas: compose (default), coolify, dokploy, kamal or dokku"`
	EnvFile     string   `json:"env_file,omitempty" jsonschema:"path to a .env file with secret values; only its keys are read, to report which secrets are missing"`
	Repo        string   `json:"repo,omitempty" jsonschema:"path to a local checkout of the app's code, for code-level gotcha checks"`
	Detail      bool     `json:"detail,omitempty" jsonschema:"also list the gotchas PaaSOut handles for you, and full component data, in the summary"`
	CurrentCost float64  `json:"current_cost,omitempty" jsonschema:"what the app costs per month on its PaaS today, in USD (from your bill); otherwise estimated from the PaaS's prices when it publishes them"`
	Keep        []string `json:"keep,omitempty" jsonschema:"a component to leave on the old platform, or a database to leave where it is, while the rest moves; repeat it for more (names as analyze shows them). File storage such as Spaces always stays"`
}

type targetFlags struct {
	Runtime     string   `json:"runtime,omitempty" jsonschema:"what the app runs on afterwards: compose (default: plain Docker Compose + Caddy), coolify, dokploy, kamal or dokku; see paasout targets"`
	Server      string   `json:"server,omitempty" jsonschema:"a server you moved an app to before, or saved with paasout servers add, to put this app next to it (paasout servers list shows them); with --new, the name for the new server; with --host, the name to save it under"`
	Host        string   `json:"host,omitempty" jsonschema:"an existing server as user@address (ssh with your own keys)"`
	New         bool     `json:"new,omitempty" jsonschema:"create a new server for the app at a cloud provider (DigitalOcean unless --provider says otherwise; needs that provider's token)"`
	Provider    string   `json:"provider,omitempty" jsonschema:"provider for --new: digitalocean (default), hetzner, vultr, linode, lightsail or scaleway; see paasout targets"`
	Region      string   `json:"region,omitempty" jsonschema:"region for --new in the provider's own naming, e.g. nyc1 on DigitalOcean (default: nearest to the app's current region)"`
	Size        string   `json:"size,omitempty" jsonschema:"size for --new in the provider's own naming, e.g. s-2vcpu-4gb on DigitalOcean (default: the cheapest shared-CPU size that fits)"`
	SSHKey      string   `json:"ssh_key,omitempty" jsonschema:"public key for --new (default ~/.ssh/id_ed25519.pub)"`
	VPC         string   `json:"vpc,omitempty" jsonschema:"for --new: the provider's VPC/private network id to join (default: the app's own VPC, when the spec has one)"`
	Name        string   `json:"name,omitempty" jsonschema:"the app's name on the server, in lowercase letters, digits and single hyphens (default: its name on the platform)"`
	EnvFile     string   `json:"env_file,omitempty" jsonschema:"path to a .env file with the secret values; values go only to the server and are never shown"`
	Repo        string   `json:"repo,omitempty" jsonschema:"path to a local checkout of the app's code, for code-level gotcha checks"`
	CurrentCost float64  `json:"current_cost,omitempty" jsonschema:"what the app costs per month on its PaaS today, in USD (from your bill), for the savings line; otherwise estimated when the PaaS publishes prices"`
	Databases   string   `json:"databases,omitempty" jsonschema:"attach (default: managed databases stay where they are) or move (recreate Postgres/MySQL/Redis on the server and copy the data; the old connection comes from your env file)"`
	DBEngine    string   `json:"db_engine,omitempty" jsonschema:"mysql or postgres, when PaaSOut can't tell which engine a DB_HOST-style database is"`
	Keep        []string `json:"keep,omitempty" jsonschema:"a component to leave on the old platform, or a database to leave where it is, while the rest moves; repeat it for more (names as analyze shows them). File storage such as Spaces always stays; a kept database stays attached even with --databases move"`
	Skip        []string `json:"skip,omitempty" jsonschema:"a feature PaaSOut would add on the server to leave out (e.g. backups, deploy-on-push, security-updates); repeat it for more. paasout docs getting-started lists them"`
}

type planIn struct {
	Source string `json:"source" cli:"arg" jsonschema:"the app to move: a spec file, a repo directory or an API reference such as do:<app> or heroku:<app>; see paasout sources"`
	targetFlags
	Out string `json:"out,omitempty" jsonschema:"where to write the plan file (default paasout-plan-<app>.json)"`
}

type applyIn struct {
	Plan string `json:"plan" cli:"arg" jsonschema:"path to the plan file written by plan"`
	Yes  bool   `json:"yes,omitempty" jsonschema:"CLI only: confirm without a prompt (for scripts and CI run by a person). Ignored over MCP, where a person approves with paasout approve"`
}

type approveIn struct {
	Plan    string `json:"plan,omitempty" cli:"arg" jsonschema:"path to the plan file to approve (not with --remove)"`
	Cutover bool   `json:"cutover,omitempty" jsonschema:"approve the plan's cutover (the final data copy) instead of the plan itself"`
	PlanID  string `json:"plan_id,omitempty" jsonschema:"approve only if the plan file still holds this plan id, the one you reviewed (it refuses if the plan was made again since)"`
	approveRemoveIn
	Yes bool `json:"yes,omitempty" jsonschema:"approve without the interactive prompt"`
}

type cutoverIn struct {
	Plan   string `json:"plan" cli:"arg" jsonschema:"path to the applied plan file"`
	Repeat bool   `json:"repeat,omitempty" jsonschema:"cut over again although it was done before: replaces the server's live data with the old platform's (needs a fresh approval)"`
	Yes    bool   `json:"yes,omitempty" jsonschema:"CLI only: confirm without a prompt that the old app has stopped writing (for scripts run by a person). Ignored over MCP, where a person approves with paasout approve --cutover"`
}

type exportIn struct {
	Source  string   `json:"source" cli:"arg" jsonschema:"the app: a spec file, a repo directory or an API reference such as do:<app> or heroku:<app>; see paasout sources"`
	Runtime string   `json:"runtime,omitempty" jsonschema:"runtime to generate files for: compose (default), coolify, dokploy, kamal or dokku"`
	Out     string   `json:"out,omitempty" jsonschema:"directory to write into (default ./paasout-<app>)"`
	Name    string   `json:"name,omitempty" jsonschema:"the app's name on the server"`
	Force   bool     `json:"force,omitempty" jsonschema:"overwrite files in a non-empty directory"`
	Keep    []string `json:"keep,omitempty" jsonschema:"a component to leave on the old platform, or a database to leave where it is, while the rest moves; repeat it for more (names as analyze shows them). File storage such as Spaces always stays; kept components get no files"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "analyze", Effect: commands.EffectRead,
		Summary:     "Read an app from its PaaS and report what moves automatically, what needs you, and which secrets to supply",
		Description: "Reads only. Lists components, databases, domains, secret names (never values) and gotchas: what the platform was doing silently that a server won't do until someone sets it up.",
		Examples: []commands.Example{
			{Description: "Analyze an App Platform spec", CLI: "paasout analyze .do/app.yaml"},
			{Description: "Analyze a repo and check which secrets an env file is missing", CLI: "paasout analyze ~/code/shop --env-file shop.env"},
			{Description: "See what moves if the docs site stays on the platform", CLI: "paasout analyze .do/app.yaml --keep docs"},
		},
		Input: &analyzeIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*analyzeIn)
			app, err := migrate.Load(ctx, in.Source)
			if err != nil {
				return nil, commands.Errorf("SOURCE_UNREADABLE", commands.ExitUsage, "pass a spec file, a repo directory, or an API reference such as do:<app>, heroku:<app>, render:<service>; `paasout sources` lists every form", "%v", err)
			}
			keys, err := migrate.EnvKeys(in.EnvFile)
			if err != nil {
				return nil, commands.Errorf("ENV_FILE", commands.ExitUsage, "check the path and KEY=VALUE format", "cannot read the env file: %v", err)
			}
			values := map[string]string{}
			if in.EnvFile != "" {
				values, _ = secrets.ReadEnvFile(in.EnvFile) // only to tell a database's engine apart
			}
			dbenv.Infer(app, values)
			kept, err := migrate.Keep(app, in.Keep)
			if err != nil {
				return nil, err
			}
			runtime := in.Runtime
			if runtime == "" {
				runtime = "compose"
			}
			rt, ok := runtimes.Get(runtime)
			if !ok {
				return nil, commands.Errorf("UNKNOWN_RUNTIME", commands.ExitUsage, "see `paasout targets`", "runtime %q isn't available", runtime)
			}
			b, err := rt.Generate(kept.App, runtimes.Options{})
			if err != nil {
				return nil, err
			}
			r := migrate.Analyze(kept.App, b.App, runtime, in.Repo, keys, b.SecretKeys, nil)
			r.Place(kept)
			r.CurrentCost = pricing.Estimate(ctx, app, in.CurrentCost)
			text := r.Text()
			if in.Detail {
				text += "\n" + handledText(r.Gotchas)
			}
			src := quote(in.Source)
			next := []commands.Next{
				{Why: "Plan the move to a new server", CLI: "paasout plan " + src + " --new" + envFlag(in.EnvFile), Tool: "plan", Args: map[string]any{"source": in.Source, "new": true}},
			}
			if servers, _ := state.Servers(); len(servers) > 0 {
				next = append(next, commands.Next{Why: "Or put it next to an app you've moved, on " + servers[0].Name, CLI: "paasout plan " + src + " --server " + servers[0].Name + envFlag(in.EnvFile), Tool: "plan", Args: map[string]any{"source": in.Source, "server": servers[0].Name}})
			} else {
				next = append(next, commands.Next{Why: "Or move it to a server you already run", CLI: "paasout plan " + src + " --host root@<server-ip>" + envFlag(in.EnvFile), Tool: "plan", Args: map[string]any{"source": in.Source, "host": "root@<server-ip>"}})
			}
			next = append(next, commands.Next{Why: "See the generated files without touching a server", CLI: "paasout export " + src, Tool: "export", Args: map[string]any{"source": in.Source}})
			if names := migrate.KeepNames(in.Keep); len(names) > 0 {
				// The same parts stay in the plan and the export.
				for i := range next {
					next[i].CLI += keepFlags(names)
					next[i].Args["keep"] = names
				}
			}
			return &commands.Result{OK: true, Summary: text, Data: r, Next: next}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "plan", Effect: commands.EffectPlan,
		Summary: "Plan moving an app to a server (new or existing, alone or next to other apps) and write a reviewable plan file",
		Description: "Reads the app, then either inspects an existing server (read-only: Docker, free ports, RAM, apps already there) or prices a new server at the provider. " +
			"Writes a plan with every action, the monthly cost of anything new, capacity, clashes and gotchas, identified by a plan_id. Nothing on any server changes.",
		Examples: []commands.Example{
			{Description: "First app: create a new server for it", CLI: "paasout plan .do/app.yaml --new --server apps-1 --env-file shop.env"},
			{Description: "Next apps: put them next to it on the same server", CLI: "paasout plan ../blog/.do/app.yaml --server apps-1 --env-file blog.env"},
			{Description: "An existing server you already run", CLI: "paasout plan .do/app.yaml --host root@203.0.113.10 --env-file shop.env"},
			{Description: "Move every database except the cache, and leave the docs site on the platform", CLI: "paasout plan .do/app.yaml --new --databases move --keep cache --keep docs --env-file shop.env"},
		},
		Input: &planIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*planIn)
			built, err := migrate.BuildPlan(ctx, toInputs(in.Source, in.targetFlags), func(s string) { e.Progress("plan", "%s", s) })
			if err != nil {
				return nil, err
			}
			p := built.Plan
			out := in.Out
			if out == "" {
				out = "paasout-plan-" + p.App + ".json"
			}
			if err := migrate.SavePlan(p, out); err != nil {
				return nil, err
			}
			text := p.Text() + "\nPlan written to " + out + ". Nothing has changed anywhere yet."
			var next []commands.Next
			switch {
			case p.Blockers > 0:
				text += "\nIt has blockers: fix each one as it says, then plan again."
			case len(p.MissingSecrets) > 0:
				next = append(next, commands.Next{Why: "Add the missing secret values to your env file, then plan again", CLI: "paasout plan " + quote(in.Source) + " ... --env-file <file>"})
			default:
				next = append(next,
					commands.Next{Why: "A person approves the plan (agents can't)", CLI: "paasout approve " + quote(out), HumanOnly: true},
					commands.Next{Why: "Apply exactly this plan", CLI: "paasout apply " + quote(out), Tool: "apply", Args: map[string]any{"plan": out}},
				)
			}
			return &commands.Result{OK: true, Summary: text, Data: map[string]any{"plan_file": out, "plan": p}, Next: next}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "approve", Effect: commands.EffectApprove, CLIOnly: true,
		Summary:     "Approve a plan as a person, so an agent (or a later apply) may run it",
		Description: "Shows the plan and records your approval of its plan_id in ~/.paasout/approvals. Not offered over MCP: approval is the step a person keeps. If anything changes, the plan_id changes and needs a new approval. An approval is used up by a successful apply (or cutover, or remove). With --remove it approves taking an app off a server (paasout remove).",
		Examples: []commands.Example{
			{Description: "Approve a plan an agent prepared", CLI: "paasout approve paasout-plan-shop.json"},
			{Description: "Approve taking an app off a server (its data stays)", CLI: "paasout approve --remove shop --server apps-1"},
		},
		Input: &approveIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*approveIn)
			if in.Remove != "" || in.Plan == "" {
				return approveRemove(e, in)
			}
			p, err := migrate.ReadPlan(in.Plan)
			if err != nil {
				return nil, err
			}
			if in.PlanID != "" && in.PlanID != p.PlanID {
				return nil, commands.Errorf("PLAN_STALE", commands.ExitStalePlan, "review the plan in the file, then approve that one",
					"%s now holds plan %s, not %s, the one you reviewed: it was planned again since", in.Plan, p.PlanID, in.PlanID)
			}
			var binding migrate.CutoverBinding
			if in.Cutover {
				// The approval is bound to what the cutover would do now (server, data sources,
				// env file): cutover recomputes it and refuses if anything differs.
				if binding, err = migrate.BindCutover(ctx, p, func(s string) { e.Progress("cutover", "%s", s) }); err != nil {
					return nil, err
				}
			} else if _, err := migrate.Verify(ctx, p, func(s string) { e.Progress("verify", "%s", s) }); err != nil {
				return nil, err
			}
			id, question := p.PlanID, "Approve this plan?"
			if in.Cutover {
				id, question = p.PlanID+":"+migrate.CutoverStep, cutoverQuestion
			}
			if !in.Yes {
				if !e.Interactive || e.Confirm == nil {
					return nil, commands.Errorf("NEEDS_TERMINAL", commands.ExitNeedsApproval, "run it in your own terminal, or pass --yes if you are the person approving", "approve needs a person to confirm, in a terminal")
				}
				if in.Cutover {
					fmt.Fprintln(os.Stderr, binding.Summary)
				} else {
					fmt.Fprintln(os.Stderr, p.Text())
				}
				if !e.Confirm(question) {
					return nil, commands.Errorf("DECLINED", commands.ExitNeedsApproval, "run `paasout approve "+quote(in.Plan)+approveFlag(in.Cutover)+"` again when you're ready", "not approved: nothing changed")
				}
			}
			who := os.Getenv("USER")
			if in.Cutover {
				err = state.ApproveBound(id, who, binding.Digest)
			} else {
				err = state.Approve(id, who)
			}
			if err != nil {
				return nil, err
			}
			if in.Cutover {
				return &commands.Result{OK: true, Summary: fmt.Sprintf("Approved: %s (%s)", binding.Summary, p.PlanID),
					Next: []commands.Next{{Why: "Run it (you or your agent)", CLI: "paasout cutover " + quote(in.Plan), Tool: "cutover", Args: map[string]any{"plan": in.Plan}}}}, nil
			}
			return &commands.Result{OK: true, Summary: fmt.Sprintf("Approved %s (%s to %s).", p.PlanID, p.App, p.Target.Server),
				Data: map[string]any{"plan_id": p.PlanID},
				Next: []commands.Next{{Why: "Apply it (you or your agent)", CLI: "paasout apply " + quote(in.Plan), Tool: "apply", Args: map[string]any{"plan": in.Plan}}}}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "apply", Effect: commands.EffectCostsMoney,
		Summary: "Apply an approved plan: create or prepare the server, upload the app, build and start it",
		Description: "Recomputes the plan and refuses if anything changed (PLAN_STALE). Needs a person's approval: `paasout approve`, a terminal confirmation, or --yes on the CLI. " +
			"Safe to run again after a failure. An approval covers one successful apply: applying the same plan again afterwards needs a new approval. The old platform is never touched.",
		Examples: []commands.Example{
			{Description: "Apply, confirming in the terminal", CLI: "paasout apply paasout-plan-shop.json"},
			{Description: "Apply from CI (a person committed to it)", CLI: "paasout apply paasout-plan-shop.json --yes --events"},
		},
		Input: &applyIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*applyIn)
			p, err := migrate.ReadPlan(in.Plan)
			if err != nil {
				return nil, err
			}
			release, err := oneRun("apply", p.PlanID, p.Target.Server, "paasout apply "+quote(in.Plan))
			if err != nil {
				return nil, err
			}
			defer release()
			built, err := migrate.Verify(ctx, p, func(s string) { e.Progress("verify", "%s", s) })
			if err != nil {
				return nil, err
			}
			if err := approved(e, built.Plan, in.Yes && e.Via == commands.ViaCLI, in.Plan); err != nil {
				return nil, err
			}
			out, err := migrate.Apply(ctx, e, built)
			if err != nil {
				return nil, err
			}
			text := fmt.Sprintf("%s is running on %s (%s).", out.App, out.Server, out.Address)
			if out.PreviewURL != "" {
				text += " Preview: " + out.PreviewURL
			}
			if len(out.Domains) > 0 {
				verb := "points"
				if len(out.Domains) > 1 {
					verb = "point"
				}
				text += fmt.Sprintf("\nThe old app is untouched, and %s still %s at it. When the preview looks right, run the cutover: it copies the latest data and lists the DNS records to change.", strings.Join(out.Domains, ", "), verb)
			}
			for _, r := range out.Data {
				text += "\n" + r.Text()
				if !r.OK() {
					text += " (expected for a test copy while the old app is still writing)"
				}
			}
			return &commands.Result{OK: true, Summary: text, Data: out, Next: []commands.Next{
				{Why: "Check the app answers on the server, and whether DNS points there yet", CLI: "paasout verify " + out.App + " --server " + out.Server, Tool: "verify", Args: map[string]any{"app": out.App, "server": out.Server}},
				{Why: "When the preview looks right: stop the old app's writes, then switch (final data copy, DNS records)", CLI: "paasout cutover " + quote(in.Plan), Tool: "cutover", Args: map[string]any{"plan": in.Plan}},
				{Why: "Add another app to this server", CLI: "paasout plan <other-app> --server " + out.Server, Tool: "plan", Args: map[string]any{"server": out.Server}},
			}}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "cutover", Effect: commands.EffectDestructive,
		Summary: "Switch to the server: final data copy (old app stopped), check every table matches, restart the app, and list the DNS records to change",
		Description: "Run after apply, once the preview looks right and the old app has stopped writing (maintenance mode, or scaled to zero). " +
			"Replaces the server's test copy with a final copy and refuses to finish if any table's row count differs. Needs a person's approval " +
			"(`paasout approve <plan> --cutover`, a terminal confirmation, or --yes on the CLI); an approval covers the server, data sources and env file it was given for. DNS isn't changed for you: the result lists the records to set.",
		Examples: []commands.Example{{Description: "Cut over after stopping the old app", CLI: "paasout cutover paasout-plan-shop.json"}},
		Input:    &cutoverIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*cutoverIn)
			p, err := migrate.ReadPlan(in.Plan)
			if err != nil {
				return nil, err
			}
			release, err := oneRun("cutover", p.PlanID, p.Target.Server, "paasout cutover "+quote(in.Plan))
			if err != nil {
				return nil, err
			}
			defer release()
			approve := func(b migrate.CutoverBinding) error {
				return approvedStep(e, p.PlanID+":"+migrate.CutoverStep, b, cutoverQuestion, p, in.Yes && e.Via == commands.ViaCLI, "paasout approve "+quote(in.Plan)+" --cutover", "paasout cutover "+quote(in.Plan))
			}
			out, err := migrate.Cutover(ctx, e, p, in.Repeat, approve)
			if err != nil {
				return nil, err
			}
			// The approval was for this one cutover: a repeat needs a person again.
			_ = state.Unapprove(p.PlanID + ":" + migrate.CutoverStep)
			next := []commands.Next{}
			for _, r := range out.DNS {
				if !r.PointsHere {
					next = append(next, commands.Next{Why: "After changing DNS, check it points here and the site answers", CLI: "paasout verify " + out.App + " --server " + out.Server, Tool: "verify", Args: map[string]any{"app": out.App, "server": out.Server}})
					break
				}
			}
			next = append(next, commands.Next{Why: "If you need to go back: DNS, and copying newer data back to the old database", CLI: "paasout docs cutover", Tool: "docs", Args: map[string]any{"topic": "cutover"}})
			if out.Savings.Line(out.App) != "" {
				next = append(next, commands.Next{Why: "A short text to share what you saved", CLI: "paasout savings " + quote(in.Plan), Tool: "savings", Args: map[string]any{"plan": in.Plan}})
			}
			return &commands.Result{OK: true, Summary: out.Text(), Data: out, Next: next}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "export", Effect: commands.EffectLocal,
		Summary:     "Write the runtime files for an app to a local directory, without touching any server",
		Description: "The same files apply uploads: compose.yml, Caddyfile.tmpl, deploy.sh, secrets.env.example, paasout.json and a README. Use it to inspect, commit or deploy by hand.",
		Examples:    []commands.Example{{Description: "Export Compose files", CLI: "paasout export .do/app.yaml --out ./deploy"}},
		Input:       &exportIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*exportIn)
			app, err := migrate.Load(ctx, in.Source)
			if err != nil {
				return nil, commands.Errorf("SOURCE_UNREADABLE", commands.ExitUsage, "see `paasout sources`", "%v", err)
			}
			if len(in.Keep) > 0 {
				dbenv.Infer(app, nil) // so a database the app finds through its variables can be named
			}
			kept, err := migrate.Keep(app, in.Keep)
			if err != nil {
				return nil, err
			}
			runtime := in.Runtime
			if runtime == "" {
				runtime = "compose"
			}
			rt, ok := runtimes.Get(runtime)
			if !ok {
				return nil, commands.Errorf("UNKNOWN_RUNTIME", commands.ExitUsage, "see `paasout targets`", "runtime %q isn't available", runtime)
			}
			b, err := rt.Generate(kept.App, runtimes.Options{AppName: in.Name})
			if err != nil {
				return nil, err
			}
			dir := in.Out
			if dir == "" {
				dir = "paasout-" + b.App
			}
			if entries, _ := os.ReadDir(dir); len(entries) > 0 && !in.Force {
				return nil, commands.Errorf("DIR_NOT_EMPTY", commands.ExitUsage, "choose another --out, or pass --force to overwrite", "%s is not empty", dir)
			}
			var paths []string
			for _, f := range b.Files {
				p := filepath.Join(dir, f.Path)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(p, f.Content, os.FileMode(f.Mode)); err != nil {
					return nil, err
				}
				paths = append(paths, p)
			}
			return &commands.Result{OK: true,
				Summary: fmt.Sprintf("Wrote %d files for %s to %s: %s. Secrets needed: %s.", len(paths), b.App, dir, strings.Join(fileNames(b), ", "), orNone(b.SecretKeys)),
				Data:    map[string]any{"dir": dir, "files": paths, "secret_keys": b.SecretKeys, "manifest": b.Manifest},
				Next:    []commands.Next{{Why: "Plan deploying it to a server", CLI: "paasout plan " + quote(in.Source) + " --new", Tool: "plan", Args: map[string]any{"source": in.Source, "new": true}}},
			}, nil
		},
	})
}

const cutoverQuestion = "Has the old app stopped writing to its database (maintenance mode or scaled to zero), and do you want the final copy now?"

// approvedStep enforces approval for a later step of an applied plan (cutover). An approval
// counts only if it was given for the same binding (server, data sources, env file).
func approvedStep(e *commands.Env, id string, b migrate.CutoverBinding, question string, p *migrate.Plan, cliYes bool, approveCmd, retry string) error {
	return approvedOnce(e, oneShot{ID: id, Binding: b, Question: question,
		Need:    fmt.Sprintf("the cutover of %s needs a person's approval: it replaces the server's data with a final copy", p.App),
		Changed: fmt.Sprintf("the cutover of %s was approved for something else: the server, the data sources or the env file changed since (now: %s)", p.App, b.Summary),
		Hint:    "ask the person to stop the old app's writes and run `" + approveCmd + "` in their terminal, then run cutover again",
		Retry:   retry}, cliYes)
}

// oneShot is a step that needs a person's approval each time (cutover, remove), bound to what
// it acts on, and what to say when it has none (Need) or one for something else (Changed).
type oneShot struct {
	ID       string
	Binding  migrate.Binding
	Question string
	Need     string
	Changed  string
	Hint     string
	Retry    string
}

// approvedOnce enforces a one-shot step's approval: an approval counts only if it was given
// for the same binding. In a terminal, a person may confirm there instead.
func approvedOnce(e *commands.Env, s oneShot, cliYes bool) error {
	if e.Approve == commands.ApproveAuto || cliYes {
		return nil
	}
	exists, matches := state.ApprovedFor(s.ID, s.Binding.Digest)
	if matches {
		return nil
	}
	if e.Via == commands.ViaCLI && e.Interactive && e.Confirm != nil && e.Approve == commands.ApproveTerminal {
		fmt.Fprintln(os.Stderr, s.Binding.Summary)
		if e.Confirm(s.Question) {
			return state.ApproveBound(s.ID, os.Getenv("USER"), s.Binding.Digest)
		}
		return commands.Errorf("DECLINED", commands.ExitNeedsApproval, "run `"+s.Retry+"` again when you're ready", "not confirmed: nothing changed")
	}
	msg := s.Need
	if exists {
		msg = s.Changed
	}
	return &commands.Error{Code: "NEEDS_APPROVAL", Exit: commands.ExitNeedsApproval, Message: msg, Hint: s.Hint, RetryCommand: s.Retry}
}

// oneRun takes the locks that keep apply, cutover and remove to one run at a time per plan (two
// UI tabs, the UI and the CLI, two agents: with --new two applies could create two servers) and
// per server. planID may be empty (remove). A second run fails at once, saying what holds the
// lock, with retry as the command to run once it's done.
func oneRun(what, planID, server, retry string) (release func(), err error) {
	var keys []string
	if planID != "" {
		keys = append(keys, "plan-"+planID)
	}
	if server != "" {
		keys = append(keys, "server-"+server)
	}
	release, err = state.Hold(what, keys...)
	var held *state.HeldError
	if !errors.As(err, &held) {
		return release, err
	}
	msg := fmt.Sprintf("another %s of this plan (%s) is running, from another terminal, UI tab or agent", held.By, planID)
	if !strings.HasPrefix(held.Key, "plan-") {
		msg = fmt.Sprintf("another %s on server %s is running, from another terminal, UI tab or agent", held.By, server)
	}
	hint := "wait for it to finish, then run `" + retry + "` again"
	if held.Path != "" {
		hint += " (if no other PaaSOut is running, a crashed run left " + held.Path + ": delete it)"
	}
	return nil, &commands.Error{Code: "RUN_IN_PROGRESS", Exit: commands.ExitError, Message: msg, Hint: hint, RetryCommand: retry}
}

// approved enforces the approval rule for create/costs-money/destructive steps.
func approved(e *commands.Env, p *migrate.Plan, cliYes bool, planPath string) error {
	if e.Approve == commands.ApproveAuto || state.Approved(p.PlanID) || cliYes {
		return nil
	}
	if e.Via == commands.ViaCLI && e.Interactive && e.Confirm != nil && e.Approve == commands.ApproveTerminal {
		fmt.Fprintln(os.Stderr, p.Text())
		if e.Confirm("Apply this plan now?") {
			return state.Approve(p.PlanID, os.Getenv("USER"))
		}
		return commands.Errorf("DECLINED", commands.ExitNeedsApproval, "run `paasout apply "+quote(planPath)+"` again when you're ready", "not applied: nothing changed")
	}
	return &commands.Error{Code: "NEEDS_APPROVAL", Exit: commands.ExitNeedsApproval,
		Message:      fmt.Sprintf("plan %s needs a person's approval before it can change servers", p.PlanID),
		Hint:         "ask the person to run `paasout approve " + quote(planPath) + "` in their terminal (it shows the plan first), then run apply again",
		RetryCommand: "paasout apply " + quote(planPath)}
}

// toInputs builds plan inputs with absolute paths, so the plan works from any directory.
func toInputs(source string, f targetFlags) migrate.Inputs {
	return migrate.Inputs{Source: absRef(source), Runtime: f.Runtime, Name: f.Name, Server: f.Server, Host: f.Host, New: f.New,
		Provider: f.Provider, Region: f.Region, Size: f.Size, SSHKey: absPath(f.SSHKey), VPC: f.VPC, EnvFile: absPath(f.EnvFile), Repo: absPath(f.Repo), CurrentCost: f.CurrentCost,
		Databases: f.Databases, DBEngine: f.DBEngine, Keep: migrate.KeepNames(f.Keep), Skip: f.Skip}
}

func absPath(p string) string {
	if p == "" {
		return ""
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// absRef makes a file reference absolute but leaves API references (do:<id>, heroku:<app>) alone.
func absRef(ref string) string {
	if _, err := os.Stat(ref); err != nil {
		return ref
	}
	return absPath(ref)
}

func handledText(fs []gotchas.Finding) string {
	var b strings.Builder
	b.WriteString("Handled automatically:")
	for _, f := range fs {
		if f.Severity == gotchas.Info {
			fmt.Fprintf(&b, "\n  [%s] %s", f.Rule, f.Detail)
		}
	}
	return b.String()
}

func fileNames(b *runtimes.Bundle) []string {
	var out []string
	for _, f := range b.Files {
		out = append(out, f.Path)
	}
	return out
}

func approveFlag(cutover bool) string {
	if cutover {
		return " --cutover"
	}
	return ""
}

// countOf is "1 blocker" or "2 blockers".
func countOf(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

func keepFlags(names []string) string {
	out := ""
	for _, n := range names {
		out += " --keep " + quote(n)
	}
	return out
}

func envFlag(p string) string {
	if p == "" {
		return " --env-file <secrets.env>"
	}
	return " --env-file " + quote(p)
}

func quote(s string) string {
	if s == "" || strings.ContainsAny(s, " '\"$&;|<>()") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}
