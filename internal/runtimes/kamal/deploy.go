package kamal

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/secrets"
)

// otherOwners own ports 80/443 with their own proxy; kamal-proxy can't share a server with them.
var otherOwners = []struct{ marker, name, fix string }{
	{"edge", "PaaSOut's compose edge (Caddy)", "Deploy with --runtime compose to add the app next to the others, or use another server."},
	{"coolify", "Coolify", "Deploy with --runtime coolify, or use another server."},
	{"dokploy", "Dokploy", "Deploy with --runtime dokploy, or use another server."},
	{"dokku", "Dokku", "Deploy with --runtime dokku, or use another server."},
}

// PlanServer checks Kamal's needs: Docker (installed by apply when missing), amd64 or arm64,
// and ports 80/443 free for kamal-proxy unless kamal-proxy already runs there.
func (Runtime) PlanServer(s runtimes.ServerState) runtimes.ServerPlan {
	var plan runtimes.ServerPlan
	f := s.Facts
	if !f.Has("kamal-proxy") {
		for _, o := range otherOwners {
			if f.Has(o.marker) {
				plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "other-platform", Severity: gotchas.Blocker,
					Title:  o.name + " already runs on this server",
					Detail: o.name + " owns ports 80/443 here, where kamal-proxy must listen.",
					Fix:    o.fix})
			}
		}
		if f != nil && !f.Has("edge") && !f.Has("coolify") && !f.Has("dokploy") && !f.Has("dokku") {
			for _, p := range []struct{ port, proc string }{{"80", f.Port80}, {"443", f.Port443}} {
				if p.proc == "" {
					continue
				}
				what := p.proc
				if what == "docker-proxy" {
					what = "A Docker container (e.g. Traefik, Caddy or another platform)"
				}
				plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "port-in-use", Severity: gotchas.Blocker, Title: "Port " + p.port + " is taken",
					Detail: fmt.Sprintf("%s already listens on port %s, where kamal-proxy must listen.", what, p.port),
					Fix:    "Stop it, or use another server."})
			}
		}
	}
	if f != nil && f.Arch != "" && f.Arch != "x86_64" && f.Arch != "aarch64" && f.Arch != "amd64" && f.Arch != "arm64" {
		plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "kamal-arch", Severity: gotchas.Blocker, Title: "Kamal builds for amd64 or arm64",
			Detail: "This server's CPU is " + f.Arch + ".", Fix: "Use an amd64 or arm64 server."})
	}
	b := s.Bundle
	for _, file := range b.Files {
		if file.Path == NotesFile {
			parts := strings.SplitN(string(file.Content), "\n\n", 2)
			plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "kamal-not-migrated", Severity: gotchas.Warning,
				Title:  "Some parts of the app don't carry over to Kamal",
				Detail: strings.TrimSpace(strings.ReplaceAll(parts[len(parts)-1], "\n- ", " ")),
				Fix:    "Read " + NotesFile + " (`paasout export` writes it), or use --runtime compose."})
		}
	}
	plan.Actions = append(plan.Actions,
		runtimes.Action{ID: "kamal-host", Effect: commands.EffectCreate,
			Title:  "Prepare the server to run Kamal on itself",
			Detail: "Once per server: a registry:3 container on 127.0.0.1:5555 and an ssh key in " + KeyDir + " that root's authorized_keys accepts. Kamal itself runs from " + Image + "; nothing is installed on your machine."},
		runtimes.Action{ID: "upload", Effect: commands.EffectCreate, Title: fmt.Sprintf("Upload %d files to %s", len(b.Files), b.Dir),
			Detail: fmt.Sprintf("config/deploy.yml, .kamal/hooks, deploy.sh, and secrets.env with %d values (never shown). Inspect them with `paasout export`.", len(b.SecretKeys))},
		runtimes.Action{ID: "deploy", Effect: commands.EffectCreate, Title: "Deploy " + b.App + " with `kamal setup`", Detail: b.Summary},
	)
	return plan
}

// Deploy uploads the app's files and runs deploy.sh, which runs Kamal on the server.
func (Runtime) Deploy(ctx context.Context, d *runtimes.Deployment) error {
	srv, b := d.Server, d.Bundle
	d.Progress("upload", fmt.Sprintf("uploading %d files to %s", len(b.Files), b.Dir))
	for _, f := range b.Files {
		if f.Path == ".kamal/secrets" {
			continue // the names-only form is for repos; deploy.sh writes the real one (0600)
		}
		if err := srv.Upload(ctx, b.Dir+"/"+f.Path, f.Content, f.Mode); err != nil {
			return err
		}
	}
	own := map[string]string{}
	for k, v := range d.Settings {
		if strings.HasPrefix(k, "PAASOUT_") {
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
	d.Progress("deploy", "deploying "+b.App+" with Kamal on the server (the first build takes a few minutes)")
	if err := srv.Run(ctx, b.Dir+"/deploy.sh\n", d.Output); err != nil {
		return err
	}
	return reportDatabases(ctx, d)
}

// reportDatabases tells PaaSOut how to reach the app's database accessories (for --databases
// move), reading their passwords from generated.env, where deploy.sh made them.
func reportDatabases(ctx context.Context, d *runtimes.Deployment) error {
	b := d.Bundle
	if len(b.DBEndpoints) == 0 {
		return nil
	}
	var out bytes.Buffer
	if err := d.Server.Run(ctx, "cat "+shq(b.Dir+"/generated.env")+"\n", &out); err != nil {
		return fmt.Errorf("reading the databases' passwords on the server failed (was %s deployed?): %w", b.App, err)
	}
	values, err := secrets.ParseEnv(out.String())
	if err != nil {
		return err
	}
	if d.DBEndpoints == nil {
		d.DBEndpoints = map[string]runtimes.DBEndpoint{}
	}
	for name, ep := range b.DBEndpoints {
		ep.Password = values[b.DBPasswordVars[name]]
		if ep.Password == "" {
			return fmt.Errorf("no password for database %s in %s/generated.env", name, b.Dir)
		}
		if d.AddSecret != nil {
			d.AddSecret(ep.Password)
		}
		d.DBEndpoints[name] = ep
	}
	return nil
}

// FindDatabases reports the deployed app's database accessories (runtimes.DataRuntime).
func (Runtime) FindDatabases(ctx context.Context, d *runtimes.Deployment) error {
	return reportDatabases(ctx, d)
}

// Restart reboots the app's roles with the running version (`kamal app boot`), leaving the
// accessories (its databases) alone (runtimes.DataRuntime).
func (Runtime) Restart(ctx context.Context, d *runtimes.Deployment) error {
	// The scheduled jobs Stop paused come back even if the boot fails. The script arrives on stdin
	// and bin/kamal reads stdin (docker run -i): without </dev/null it swallows the lines after it.
	return d.Server.Run(ctx, "cd "+shq(d.Bundle.Dir)+" && bin/kamal app boot </dev/null\nrc=$?\n"+runtimes.ResumeCron(d.Bundle.Dir, "paasout-"+d.Bundle.App)+"exit $rc\n", d.Output)
}

// Stop stops the app's containers; accessories (its databases) keep running. Its scheduled jobs
// run in new containers (`kamal app exec`), which stopping the app doesn't prevent: their cron
// file is paused until Restart, and a job that's running is stopped. Kamal names those containers
// <app>-<role>-exec-<version>-<random>; the role comes from the crontab.
func (Runtime) Stop(ctx context.Context, d *runtimes.Deployment) error {
	jobs := "[ ! -f crontab ] || for r in $(sed -n 's/.* app exec --roles \\([^ ]*\\) .*/\\1/p' crontab | sort -u); do\n" +
		"  docker ps -q --filter \"name=^/?" + d.Bundle.App + "-$r-exec-\" | xargs -r docker stop\ndone\n"
	return d.Server.Run(ctx, runtimes.PauseCron(d.Bundle.Dir, "paasout-"+d.Bundle.App)+
		"cd "+shq(d.Bundle.Dir)+" && bin/kamal app stop </dev/null\nrc=$?\n"+jobs+"[ $rc = 0 ] || exit $rc\n", d.Output)
}
