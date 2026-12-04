// Package dokploy hands apps to Dokploy (https://dokploy.com), installing it first on a server
// that doesn't have it. Everything goes through Dokploy's API, called from the server itself
// (curl over ssh to http://127.0.0.1:3000/api with an x-api-key header), so no port has to be
// opened.
//
// API reference: https://docs.dokploy.com/docs/api (OpenAPI:
// https://github.com/Dokploy/dokploy/blob/canary/openapi.json; endpoints and fields checked
// against v0.31.7). Installer: https://docs.dokploy.com/docs/core/installation (Docker Swarm,
// Traefik on ports 80/443, the dashboard on port 3000). API keys:
// https://docs.dokploy.com/docs/api (Settings > Profile > API keys).
//
// One PaaS app becomes one Dokploy project (its default "production" environment): an
// application per service, worker and static site (git provider "git" with the clone URL and
// branch, or a Docker image; built with the Dockerfile or Nixpacks), a Dokploy database per dev
// database (its internal URL wired into the app's variables), a schedule per cron job and, for
// pre/post-deploy jobs, a command PaaSOut runs in the new container after each deploy it starts.
package dokploy

import (
	"fmt"
	"strings"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
)

func init() { runtimes.Register(Runtime{}) }

// Runtime is the Dokploy runtime.
type Runtime struct{}

const (
	// RecordFile is the readable record of the deploy in the bundle.
	RecordFile = "dokploy.json"
	// Dir is where PaaSOut keeps Dokploy's admin login and API key on the server (0700).
	Dir = runtimes.Root + "/dokploy"
	// KeyPath holds the API key PaaSOut created (0600).
	KeyPath = Dir + "/api-key"
	// AdminPath holds the admin login PaaSOut created on a fresh Dokploy (0600).
	AdminPath = Dir + "/admin.env"
	// InstallURL is Dokploy's official install script.
	InstallURL = "https://dokploy.com/install.sh"
	// Network is the attachable overlay network Dokploy runs services and databases on.
	Network = "dokploy-network"
)

var engines = map[model.Engine]bool{model.EnginePostgres: true, model.EngineMySQL: true, model.EngineRedis: true, model.EngineMongo: true}

func (Runtime) Info() runtimes.Info {
	return runtimes.Info{
		Name: "dokploy", Title: "Dokploy", DataMove: true,
		Notes: "Hands the app to Dokploy through its API: one project, an application per service and worker, Dokploy databases, schedules. Installs Dokploy (Docker Swarm + Traefik; admin login and API key kept in " + Dir + ") if the server doesn't have it. Manage it afterwards in Dokploy's dashboard on port 3000.",
		Needs: []string{"DOKPLOY_API_KEY (optional on a fresh install: PaaSOut creates the admin and a key)", "DOKPLOY_URL (optional, default http://127.0.0.1:3000 as seen from the server)",
			"DOKPLOY_ADMIN_EMAIL (optional: the admin login PaaSOut creates on install)",
			"PAASOUT_GIT_TOKEN (private GitHub repos: PaaSOut adds a read-only deploy key, so the token needs Administration: Read and write)", "PAASOUT_REGISTRY_USER / PAASOUT_REGISTRY_PASSWORD (private images)"},
	}
}

// Generate describes the app for Dokploy: the record of what Deploy asks of the API.
func (Runtime) Generate(app *model.App, opts runtimes.Options) (*runtimes.Bundle, error) {
	spec, err := selfhosted.Build(app, opts, selfhosted.Options{Platform: "dokploy", Title: "Dokploy", Engines: engines})
	if err != nil {
		return nil, err
	}
	dokployProblems(spec)
	b := &runtimes.Bundle{Runtime: "dokploy", App: spec.App, Dir: runtimes.AppDir(spec.App), SecretKeys: spec.SecretKeys()}
	b.Manifest = selfhosted.Manifest(app, spec, "dokploy")
	rec := &selfhosted.Record{
		Note: "What PaaSOut asks of Dokploy's API (base http://127.0.0.1:3000/api, called from the server). {placeholders} are filled at deploy time; secret values never appear here.",
		Spec: spec, Calls: plannedCalls(spec)}
	b.Files = []runtimes.File{
		{Path: RecordFile, Content: selfhosted.JSON(rec), Mode: 0o644},
		{Path: "paasout.json", Content: selfhosted.JSON(b.Manifest), Mode: 0o644},
		{Path: "README.md", Content: []byte(selfhosted.Readme(spec, "Dokploy", RecordFile, readmeExtra)), Mode: 0o644},
	}
	b.Summary = spec.Summary("Dokploy")
	return b, nil
}

const readmeExtra = `Dokploy's dashboard is on port 3000 of the server (or reach it with
` + "`ssh -L 3000:127.0.0.1:3000 <server>`" + ` and open http://localhost:3000). If PaaSOut installed
Dokploy, the admin login is in ` + AdminPath + ` on the server (root-only).`

func dokployProblems(s *selfhosted.Spec) {
	add := func(sev gotchas.Severity, title, detail, fix string, comps ...string) {
		s.Problems = append(s.Problems, selfhosted.Problem{Severity: sev, Title: title, Detail: detail, Fix: fix, Components: comps})
	}
	var push, health, mem []string
	for _, a := range s.Applications {
		if a.DeployOnPush {
			push = append(push, a.Component)
		}
		if a.Health != nil {
			health = append(health, a.Component)
		}
		if a.MemoryMB > 0 {
			mem = append(mem, a.Component)
		}
	}
	if len(push) > 0 {
		add(gotchas.Warning, "Dokploy deploys on push once GitHub tells it",
			"PaaSOut turns on Dokploy's auto-deploy, but the repo is connected as plain git, so GitHub has to call Dokploy's deploy webhook.",
			"In Dokploy, copy each application's webhook URL (Deployments tab) into the repo's webhooks, or connect a GitHub provider in Dokploy.", push...)
	}
	if len(health) > 0 {
		add(gotchas.Info, "Health checks aren't copied",
			"Dokploy's health checks are Docker Swarm commands run inside the container; PaaSOut leaves them off rather than assume curl is in the image. Traefik still only routes to running containers.",
			"Add one in Dokploy (Advanced > Swarm settings) if you want it.", health...)
	}
	if len(mem) > 0 {
		add(gotchas.Info, "Memory limits aren't copied", "PaaSOut doesn't set Dokploy resource limits; the containers share the server's memory.", "Set them in Dokploy (Advanced > Resources) if needed.", mem...)
	}
	for _, h := range s.Hooks {
		add(gotchas.Warning, "Job "+h.Component+" runs after the new version starts",
			"Dokploy has no deploy hooks. PaaSOut runs the job in "+h.RunsIn+"'s new container right after each deploy it starts, and fails the apply if the job fails; deploys started from Dokploy or a push don't run it.",
			"Keep migrations backward compatible, and run the job by hand (Dokploy's terminal) after deploys you start elsewhere.", h.Component)
	}
}

// PlanServer says what Dokploy needs on the server.
func (Runtime) PlanServer(s runtimes.ServerState) runtimes.ServerPlan {
	var plan runtimes.ServerPlan
	f := s.Facts
	installed := f.Has("dokploy")
	block := func(rule, title, detail, fix string) {
		plan.Findings = append(plan.Findings, gotchas.Finding{Rule: rule, Severity: gotchas.Blocker, Title: title, Detail: detail, Fix: fix})
	}
	if f.Has("edge") && !installed {
		block("other-platform", "PaaSOut's Compose edge runs on this server", "Its Caddy owns ports 80/443, where Dokploy's Traefik must listen.",
			"Deploy with --runtime compose to add the app next to the others, or use another server.")
	}
	for marker, name := range map[string]string{"coolify": "Coolify", "dokku": "Dokku", "kamal-proxy": "Kamal"} {
		if f.Has(marker) {
			block("other-platform", name+" already runs on this server", name+" owns ports 80/443, where Dokploy's Traefik must listen.",
				"Deploy with --runtime "+strings.TrimSuffix(marker, "-proxy")+" to add the app to "+name+", or use another server.")
		}
	}
	if !installed && f != nil && !f.Has("edge") {
		for port, proc := range map[string]string{"80": f.Port80, "443": f.Port443} {
			if proc != "" {
				block("port-in-use", "Port "+port+" is taken", fmt.Sprintf("%s listens on port %s, where Dokploy's Traefik must listen.", proc, port), "Stop it, or use another server.")
			}
		}
	}
	if !installed && f != nil && f.MemoryMB > 0 && f.MemoryMB < 2000 {
		plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "dokploy-memory", Severity: gotchas.Warning, Title: "Dokploy wants 2 GB of memory",
			Detail: fmt.Sprintf("The server has %d MB; Dokploy itself uses about 1 GB and builds need more.", f.MemoryMB), Fix: "Use a server with at least 2 GB."})
	}
	if !installed {
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "install-dokploy", Effect: commands.EffectCreate,
			Title:  "Install Dokploy with its official script (Docker Swarm, Traefik on ports 80/443, dashboard on port 3000)",
			Detail: "Runs " + InstallURL + ". It turns the server's Docker into a single-node Swarm manager. Port 3000 must be free."})
	}
	if !s.Settings["DOKPLOY_API_KEY"] {
		detail := "On a fresh Dokploy, PaaSOut registers the admin user straight away (so nobody can claim the dashboard first; login kept in " + AdminPath + ", root-only), creates an API key with it and keeps it in " + KeyPath + " (root-only)."
		if installed {
			detail = "PaaSOut uses the key it kept in " + KeyPath + " from an earlier deploy, or registers the admin if Dokploy has none yet. Otherwise create one once (Settings > Profile > API keys) and put DOKPLOY_API_KEY=<key> in the env file."
		}
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "dokploy-key", Effect: commands.EffectCreate, Title: "Get a Dokploy API key for PaaSOut", Detail: detail})
		if installed {
			plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "dokploy-api-key", Severity: gotchas.Info, Title: "Dokploy may need an API key from you",
				Detail: "An existing Dokploy with an admin user only gives PaaSOut a key if PaaSOut created that admin.",
				Fix:    "If the apply stops asking for one: Dokploy > Settings > Profile > API keys > create, then put DOKPLOY_API_KEY=<key> in the env file and plan again."})
		}
	}
	b := s.Bundle
	if rec := selfhosted.ReadRecord(b, RecordFile); rec != nil {
		plan.Findings = append(plan.Findings, rec.Spec.Findings()...)
	}
	plan.Actions = append(plan.Actions,
		runtimes.Action{ID: "upload", Effect: commands.EffectCreate, Title: fmt.Sprintf("Upload %d files to %s", len(b.Files), b.Dir),
			Detail: "The deploy record (" + RecordFile + "), paasout.json and a README; inspect them with `paasout export`."},
		runtimes.Action{ID: "deploy", Effect: commands.EffectCreate, Title: "Create or update " + b.App + " in Dokploy and deploy it",
			Detail: b.Summary + fmt.Sprintf(" %d secret value(s) are set as Dokploy variables (never shown).", len(b.SecretKeys))},
	)
	return plan
}
