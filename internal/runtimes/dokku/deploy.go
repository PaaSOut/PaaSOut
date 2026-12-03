package dokku

import (
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/secrets"
)

// otherOwners own ports 80/443 with their own proxy; Dokku's nginx can't share a server with them.
var otherOwners = []struct{ marker, name, fix string }{
	{"edge", "PaaSOut's compose edge (Caddy)", "Deploy with --runtime compose to add the app next to the others, or use another server."},
	{"coolify", "Coolify", "Deploy with --runtime coolify, or use another server."},
	{"dokploy", "Dokploy", "Deploy with --runtime dokploy, or use another server."},
	{"kamal-proxy", "Kamal (kamal-proxy)", "Deploy with --runtime kamal, or use another server."},
}

// PlanServer installs Dokku when it's missing and checks nothing else owns ports 80/443.
func (Runtime) PlanServer(s runtimes.ServerState) runtimes.ServerPlan {
	var plan runtimes.ServerPlan
	f := s.Facts
	if !f.Has("dokku") {
		for _, o := range otherOwners {
			if f.Has(o.marker) {
				plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "other-platform", Severity: gotchas.Blocker,
					Title:  o.name + " already runs on this server",
					Detail: o.name + " owns ports 80/443 here, where Dokku's nginx must listen.",
					Fix:    o.fix})
			}
		}
		if f != nil && !f.Has("edge") {
			for _, p := range []struct{ port, proc string }{{"80", f.Port80}, {"443", f.Port443}} {
				if p.proc == "" {
					continue
				}
				what := p.proc
				if what == "docker-proxy" {
					what = "A Docker container (e.g. Traefik, Caddy or another platform)"
				}
				plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "port-in-use", Severity: gotchas.Blocker, Title: "Port " + p.port + " is taken",
					Detail: fmt.Sprintf("%s already listens on port %s, where Dokku's nginx must listen.", what, p.port),
					Fix:    "Stop it, or use another server."})
			}
		}
		if f != nil && f.OS != "" && !strings.Contains(f.OS, "Ubuntu") && !strings.Contains(f.OS, "Debian") {
			plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "dokku-os", Severity: gotchas.Blocker, Title: "Dokku needs Ubuntu or Debian",
				Detail: "The Dokku bootstrap script supports Ubuntu (22.04, 24.04) and Debian (11+); this server runs " + f.OS + ".",
				Fix:    "Use an Ubuntu server, or another runtime."})
		}
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "install-dokku", Effect: commands.EffectCreate,
			Title:  "Install Dokku " + Version + " with the official bootstrap script",
			Detail: "Once per server: Dokku, its nginx on ports 80/443, and its CLI. Every app added later shares it."})
	}
	b := s.Bundle
	for _, file := range b.Files {
		if file.Path == NotesFile {
			plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "dokku-not-migrated", Severity: gotchas.Warning,
				Title:  "Some parts of the app don't carry over to Dokku",
				Detail: strings.TrimSpace(strings.ReplaceAll(strings.SplitN(string(file.Content), "\n\n", 2)[1], "\n- ", " ")),
				Fix:    "Read " + NotesFile + " (`paasout export` writes it), or use --runtime compose."})
		}
	}
	plan.Actions = append(plan.Actions,
		runtimes.Action{ID: "upload", Effect: commands.EffectCreate, Title: fmt.Sprintf("Upload %d files to %s", len(b.Files), b.Dir),
			Detail: fmt.Sprintf("deploy.sh, app.json, Procfile, and secrets.env with %d values (never shown). Inspect them with `paasout export`.", len(b.SecretKeys))},
		runtimes.Action{ID: "deploy", Effect: commands.EffectCreate, Title: "Create and deploy the Dokku app " + b.App, Detail: b.Summary},
	)
	return plan
}

// Deploy uploads the app's files and runs deploy.sh, which installs Dokku if needed.
func (Runtime) Deploy(ctx context.Context, d *runtimes.Deployment) error {
	srv, b := d.Server, d.Bundle
	d.Progress("upload", fmt.Sprintf("uploading %d files to %s", len(b.Files), b.Dir))
	for _, f := range b.Files {
		if err := srv.Upload(ctx, b.Dir+"/"+f.Path, f.Content, f.Mode); err != nil {
			return err
		}
	}
	own := map[string]string{}
	for k, v := range d.Settings {
		if strings.HasPrefix(k, "PAASOUT_") || strings.HasPrefix(k, "DOKKU_") {
			own[k] = v
		}
	}
	if d.Address != "" {
		own["PAASOUT_SERVER_IP"] = d.Address
	}
	for _, f := range []struct {
		name string
		env  map[string]string
	}{{"secrets.env", d.AppEnv}, {"paasout.env", own}} {
		content, err := secrets.FormatEnvFile(f.env)
		if err != nil {
			return commands.Errorf("SECRET_FORMAT", commands.ExitUsage, "", "%v", err)
		}
		if err := srv.Upload(ctx, b.Dir+"/"+f.name, []byte(content), 0o600); err != nil {
			return err
		}
	}
	d.Progress("deploy", "deploying "+b.App+" with Dokku (installs Dokku first if needed; the first build takes a few minutes)")
	return srv.Run(ctx, b.Dir+"/deploy.sh\n", d.Output)
}
