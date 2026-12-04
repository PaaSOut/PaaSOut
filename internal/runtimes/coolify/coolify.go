// Package coolify hands apps to Coolify v4 (https://coolify.io), installing it first on a
// server that doesn't have it. Everything goes through Coolify's REST API, called from the
// server itself (curl over ssh to http://127.0.0.1:8000/api/v1), so no port has to be opened.
//
// API reference: https://coolify.io/docs/api-reference/api/ (OpenAPI:
// https://github.com/coollabsio/coolify/blob/v4.x/openapi.yaml; field names checked against
// v4.7.10). Installer: https://coolify.io/docs/get-started/installation (ROOT_USERNAME,
// ROOT_USER_EMAIL and ROOT_USER_PASSWORD create the first user, so nobody can claim a fresh
// instance first). API tokens: https://coolify.io/docs/api-reference/authorization.
//
// One PaaS app becomes one Coolify project (environment "production"): an application per
// service, worker and static site (built by Coolify from the repo with the Dockerfile or
// Nixpacks, or pulled as an image), a Coolify database per dev database (its internal URL is
// wired into the app's variables in place of the ${db.*} bindings), a scheduled task per cron
// job (run inside the container of the application built from the same code) and a
// post-deployment command per pre/post-deploy job.
package coolify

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

// Runtime is the Coolify runtime.
type Runtime struct{}

const (
	// RecordFile is the readable record of the deploy in the bundle.
	RecordFile = "coolify.json"
	// Dir is where PaaSOut keeps Coolify's admin login and API token on the server (0700).
	Dir = runtimes.Root + "/coolify"
	// TokenPath holds the API token PaaSOut created (0600).
	TokenPath = Dir + "/api-token"
	// AdminPath holds the first user's login when PaaSOut installed Coolify (0600).
	AdminPath = Dir + "/admin.env"
	// InstallURL is Coolify's official install script.
	InstallURL = "https://cdn.coollabs.io/coolify/install.sh"
)

var engines = map[model.Engine]bool{model.EnginePostgres: true, model.EngineMySQL: true, model.EngineRedis: true, model.EngineMongo: true}

func (Runtime) Info() runtimes.Info {
	return runtimes.Info{
		Name: "coolify", Title: "Coolify", DataMove: true,
		Notes: "Hands the app to Coolify v4 through its API: one project, an application per service and worker, Coolify databases, scheduled tasks. Installs Coolify (with an admin login and API token PaaSOut keeps in " + Dir + ") if the server doesn't have it. Manage it afterwards in Coolify's dashboard on port 8000.",
		Needs: []string{"COOLIFY_API_TOKEN (optional: PaaSOut creates one when it can)", "COOLIFY_URL (optional, default http://127.0.0.1:8000 as seen from the server)",
			"COOLIFY_ROOT_EMAIL (optional: the admin login PaaSOut creates on install)", "COOLIFY_SERVER_UUID (optional: which Coolify server to deploy to; default its localhost)",
			"PAASOUT_GIT_TOKEN (private repos: on GitHub PaaSOut adds a read-only deploy key, so the token needs Administration: Read and write; HTTPS credentials elsewhere)", "PAASOUT_REGISTRY_USER / PAASOUT_REGISTRY_PASSWORD (private images)"},
	}
}

// Generate describes the app for Coolify: the record of what Deploy asks of the API.
func (Runtime) Generate(app *model.App, opts runtimes.Options) (*runtimes.Bundle, error) {
	spec, err := selfhosted.Build(app, opts, selfhosted.Options{Platform: "coolify", Title: "Coolify", Engines: engines})
	if err != nil {
		return nil, err
	}
	coolifyProblems(spec)
	b := &runtimes.Bundle{Runtime: "coolify", App: spec.App, Dir: runtimes.AppDir(spec.App), SecretKeys: spec.SecretKeys()}
	b.Manifest = selfhosted.Manifest(app, spec, "coolify")
	rec := &selfhosted.Record{
		Note: "What PaaSOut asks of Coolify's API (base http://127.0.0.1:8000/api/v1, called from the server). {placeholders} are filled at deploy time; secret values never appear here.",
		Spec: spec, Calls: plannedCalls(spec)}
	b.Files = []runtimes.File{
		{Path: RecordFile, Content: selfhosted.JSON(rec), Mode: 0o644},
		{Path: "paasout.json", Content: selfhosted.JSON(b.Manifest), Mode: 0o644},
		{Path: "README.md", Content: []byte(selfhosted.Readme(spec, "Coolify", RecordFile, readmeExtra)), Mode: 0o644},
	}
	b.Summary = spec.Summary("Coolify")
	return b, nil
}

const readmeExtra = `Coolify's dashboard is on port 8000 of the server (or reach it with
` + "`ssh -L 8000:127.0.0.1:8000 <server>`" + ` and open http://localhost:8000). If PaaSOut installed
Coolify, the admin login is in ` + AdminPath + ` on the server (root-only).`

// coolifyProblems adds what Coolify itself does differently.
func coolifyProblems(s *selfhosted.Spec) {
	add := func(sev gotchas.Severity, title, detail, fix string, comps ...string) {
		s.Problems = append(s.Problems, selfhosted.Problem{Severity: sev, Title: title, Detail: detail, Fix: fix, Components: comps})
	}
	var push []string
	for _, a := range s.Applications {
		// Coolify's API has no per-variable build-only flag (v4.7 envs take key, value,
		// is_preview, is_literal, is_multiline, is_shown_once): every variable reaches both the
		// build and the running container.
		var buildOnly []string
		for _, e := range a.Env {
			if e.Build && !e.Runtime && e.Secret {
				buildOnly = append(buildOnly, e.Key)
			}
		}
		if len(buildOnly) > 0 {
			add(gotchas.Warning, "Build-only secrets are visible at run time on Coolify",
				fmt.Sprintf("%s were available only while building on the PaaS. Coolify has no build-only variables, so they'll also be in %s's running container.", strings.Join(buildOnly, ", "), a.Component),
				"Use short-lived or read-only tokens for builds, or choose the dokploy or compose runtime, which keep build arguments out of the running app.", a.Component)
		}
		if a.Replicas > 1 {
			add(gotchas.Warning, a.Component+" runs one container", fmt.Sprintf("It ran %d instances on the PaaS; Coolify runs one container per application on a single server.", a.Replicas),
				"Give the server enough capacity for one instance, or use a Coolify Swarm server.", a.Component)
		}
		if a.Health != nil {
			add(gotchas.Info, "Coolify checks "+a.Component+"'s health from inside its container",
				"Coolify runs the health check with curl or wget inside the container; an image without either fails it.", "", a.Component)
		}
		if a.Dockerfile != "" && a.SourceDir != "" && !strings.HasPrefix(a.Dockerfile, a.SourceDir+"/") {
			add(gotchas.Blocker, a.Component+"'s Dockerfile is outside its source directory",
				fmt.Sprintf("Coolify looks for the Dockerfile inside the build context (%s), but it is %s.", a.SourceDir, a.Dockerfile),
				"Move the Dockerfile into the source directory, or build from the repo root.", a.Component)
		}
		if a.DeployOnPush {
			push = append(push, a.Component)
		}
	}
	if len(push) > 0 {
		add(gotchas.Warning, "Coolify deploys on push once GitHub tells it",
			"PaaSOut turns on Coolify's auto-deploy, but GitHub has to notify Coolify: through a GitHub App connected to Coolify, or a webhook.",
			"In Coolify, open each application's Webhooks page and add its GitHub webhook (URL and secret) to the repo, or connect a GitHub App in Sources.", push...)
	}
	for _, h := range s.Hooks {
		if h.Trigger == model.TriggerPreDeploy {
			add(gotchas.Warning, "Job "+h.Component+" runs after the new version starts",
				"Coolify's pre-deployment command runs in the container of the release being replaced (and is skipped on the first deploy), so it can't run a new release's migrations. PaaSOut uses Coolify's post-deployment command instead: it runs in the new container right after it starts, on every deploy (including pushes). A failure is logged in Coolify but doesn't roll back.",
				"Keep migrations backward compatible, or run them by hand before deploying breaking ones.", h.Component)
		}
	}
	for _, t := range s.Tasks {
		if t.TimeZone != "" && t.TimeZone != "UTC" {
			add(gotchas.Warning, "Scheduled job "+t.Component+" uses Coolify's time zone",
				fmt.Sprintf("It ran on %s time; Coolify runs scheduled tasks in the instance's time zone (Settings).", t.TimeZone), "Set Coolify's instance time zone, or adjust the cron expression.", t.Component)
		}
	}
}

// PlanServer says what Coolify needs on the server.
func (Runtime) PlanServer(s runtimes.ServerState) runtimes.ServerPlan {
	var plan runtimes.ServerPlan
	f := s.Facts
	installed := f.Has("coolify")
	block := func(rule, title, detail, fix string) {
		plan.Findings = append(plan.Findings, gotchas.Finding{Rule: rule, Severity: gotchas.Blocker, Title: title, Detail: detail, Fix: fix})
	}
	if f.Has("edge") && !installed {
		block("other-platform", "PaaSOut's Compose edge runs on this server", "Its Caddy owns ports 80/443, where Coolify's proxy must listen.",
			"Deploy with --runtime compose to add the app next to the others, or use another server.")
	}
	for marker, name := range map[string]string{"dokploy": "Dokploy", "dokku": "Dokku", "kamal-proxy": "Kamal"} {
		if f.Has(marker) {
			block("other-platform", name+" already runs on this server", name+" owns ports 80/443, where Coolify's proxy must listen.",
				"Deploy with --runtime "+strings.TrimSuffix(marker, "-proxy")+" to add the app to "+name+", or use another server.")
		}
	}
	if !installed && f != nil && !f.Has("edge") {
		for port, proc := range map[string]string{"80": f.Port80, "443": f.Port443} {
			if proc != "" {
				block("port-in-use", "Port "+port+" is taken", fmt.Sprintf("%s listens on port %s, where Coolify's proxy must listen.", proc, port), "Stop it, or use another server.")
			}
		}
	}
	if !installed && f != nil && f.MemoryMB > 0 && f.MemoryMB < 2000 {
		plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "coolify-memory", Severity: gotchas.Warning, Title: "Coolify wants 2 GB of memory",
			Detail: fmt.Sprintf("The server has %d MB; Coolify itself uses about 1 GB and builds need more.", f.MemoryMB), Fix: "Use a server with at least 2 GB (4 GB is comfortable)."})
	}
	if !installed {
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "install-coolify", Effect: commands.EffectCreate,
			Title:  "Install Coolify with its official script (Docker, Traefik proxy on ports 80/443, dashboard on port 8000)",
			Detail: "Runs " + InstallURL + " with a first admin user (so nobody can claim the dashboard first): its login is kept in " + AdminPath + " (root-only) on the server. Then validates Coolify's localhost server and starts its proxy."})
	}
	if !s.Settings["COOLIFY_API_TOKEN"] {
		detail := "PaaSOut creates a token for Coolify's root user in its own team (php artisan tinker in the coolify container), turns API access on, and keeps the token in " + TokenPath + " (root-only) for later deploys."
		if installed {
			detail += " To use a token of your own instead (Keys & Tokens > API tokens, with root or write+deploy+read:sensitive), put COOLIFY_API_TOKEN in the env file."
		}
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "coolify-token", Effect: commands.EffectCreate, Title: "Get a Coolify API token for PaaSOut", Detail: detail})
	}
	b := s.Bundle
	if rec := selfhosted.ReadRecord(b, RecordFile); rec != nil {
		plan.Findings = append(plan.Findings, rec.Spec.Findings()...)
	}
	plan.Actions = append(plan.Actions,
		runtimes.Action{ID: "upload", Effect: commands.EffectCreate, Title: fmt.Sprintf("Upload %d files to %s", len(b.Files), b.Dir),
			Detail: "The deploy record (" + RecordFile + "), paasout.json and a README; inspect them with `paasout export`."},
		runtimes.Action{ID: "deploy", Effect: commands.EffectCreate, Title: "Create or update " + b.App + " in Coolify and deploy it",
			Detail: b.Summary + fmt.Sprintf(" %d secret value(s) are set as Coolify variables (never shown).", len(b.SecretKeys))},
	)
	return plan
}
