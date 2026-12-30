package compose

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/secrets"
)

// otherPlatforms own ports 80/443 with their own proxy; the compose edge can't share a server
// with them.
var otherPlatforms = map[string]string{"coolify": "Coolify", "dokploy": "Dokploy", "dokku": "Dokku", "kamal-proxy": "Kamal"}

// PlanServer adds the shared edge (once per server) and checks nothing else owns 80/443.
func (Runtime) PlanServer(s runtimes.ServerState) runtimes.ServerPlan {
	var plan runtimes.ServerPlan
	f := s.Facts
	if !f.Has("edge") {
		for marker, name := range otherPlatforms {
			if f.Has(marker) {
				plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "other-platform", Severity: gotchas.Blocker,
					Title:  name + " already runs on this server",
					Detail: name + " owns ports 80/443 here, where the compose runtime's Caddy must listen.",
					Fix:    "Deploy with --runtime " + strings.ReplaceAll(marker, "-proxy", "") + " to add the app to " + name + ", or use another server."})
			}
		}
		if f != nil {
			for port, proc := range map[string]string{"80": f.Port80, "443": f.Port443} {
				if proc == "" {
					continue
				}
				what := proc
				if proc == "docker-proxy" {
					what = "A Docker container (e.g. Traefik, nginx-proxy or another platform)"
				}
				plan.Findings = append(plan.Findings, gotchas.Finding{Rule: "port-in-use", Severity: gotchas.Blocker, Title: "Port " + port + " is taken",
					Detail: fmt.Sprintf("%s already listens on port %s, where the server's edge (Caddy) must listen.", what, port),
					Fix:    "Stop it (and move its sites behind PaaSOut's Caddy), or use another server."})
			}
		}
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "edge", Effect: commands.EffectCreate,
			Title: "Set up the server's shared edge: Caddy on ports 80/443 with automatic HTTPS", Detail: "Once per server; every app added later shares it."})
	}
	b := s.Bundle
	plan.Actions = append(plan.Actions,
		runtimes.Action{ID: "upload", Effect: commands.EffectCreate, Title: fmt.Sprintf("Upload %d files to %s", len(b.Files), b.Dir),
			Detail: fmt.Sprintf("compose.yml, Caddyfile, deploy.sh, and secrets.env with %d values (never shown). Inspect them with `paasout export`.", len(b.SecretKeys))},
		runtimes.Action{ID: "deploy", Effect: commands.EffectCreate, Title: "Build and start " + b.App, Detail: b.Summary},
	)
	if b.AutoDeploy != "" {
		plan.Actions = append(plan.Actions, runtimes.Action{ID: "deploy-on-push", Effect: commands.EffectCreate, Title: b.AutoDeploy,
			Detail: "A cron job (" + AutodeployCronFile(b.App) + ") asks the git host for the branch's head every minute and runs deploy.sh when it moves: no webhook, open port or new key. A commit whose deploy fails isn't retried until the next push. Log: " + b.Dir + "/autodeploy.log. Leave it out with --skip deploy-on-push."})
	}
	return plan
}

// Deploy uploads the edge and the app's files and runs deploy.sh.
func (Runtime) Deploy(ctx context.Context, d *runtimes.Deployment) error {
	srv, b := d.Server, d.Bundle
	d.Progress("edge", "setting up the shared edge (Caddy)")
	for _, f := range EdgeFiles() {
		if err := srv.Upload(ctx, Root+"/edge/"+f.Path, f.Content, f.Mode); err != nil {
			return err
		}
	}
	d.Progress("upload", fmt.Sprintf("uploading %d files to %s", len(b.Files), b.Dir))
	for _, f := range b.Files {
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
	for name, m := range map[string]map[string]string{"secrets.env": d.AppEnv, "paasout.env": own} {
		content, err := secrets.FormatEnvFile(m)
		if err != nil {
			return commands.Errorf("SECRET_FORMAT", commands.ExitUsage, "", "%v", err)
		}
		if err := srv.Upload(ctx, b.Dir+"/"+name, []byte(content), 0o600); err != nil {
			return err
		}
	}
	d.Progress("deploy", "building and starting "+b.App+" (this takes a few minutes the first time)")
	if err := srv.Run(ctx, b.Dir+"/deploy.sh\n", d.Output); err != nil {
		return err
	}
	return reportDatabases(ctx, d)
}

// reportDatabases tells PaaSOut how to reach the app's databases on the server (for --databases
// move), reading their generated passwords from generated.env.
func reportDatabases(ctx context.Context, d *runtimes.Deployment) error {
	b := d.Bundle
	if len(b.DBEndpoints) == 0 {
		return nil
	}
	capture, ok := d.Server.(interface {
		Output(ctx context.Context, script string) (string, error)
	})
	if !ok {
		return fmt.Errorf("can't read the databases' passwords from this server")
	}
	out, err := capture.Output(ctx, "cat "+b.Dir+"/generated.env\n")
	if err != nil {
		return err
	}
	values, err := secrets.ParseEnv(out)
	if err != nil {
		return err
	}
	if d.DBEndpoints == nil {
		d.DBEndpoints = map[string]runtimes.DBEndpoint{}
	}
	for name, ep := range b.DBEndpoints {
		if v := b.DBPasswordVars[name]; v != "" {
			ep.Password = values[v]
			if d.AddSecret != nil {
				d.AddSecret(ep.Password)
			}
		}
		d.DBEndpoints[name] = ep
	}
	return nil
}

func (g *gen) summary() string {
	var long, pre []string
	for _, c := range g.app.Components {
		switch {
		case c.Kind == model.KindService || c.Kind == model.KindWorker:
			long = append(long, c.Name)
		case c.Kind == model.KindJob && c.Trigger == model.TriggerPreDeploy:
			pre = append(pre, c.Name)
		}
	}
	s := "Builds images on the server"
	if len(pre) > 0 {
		s += ", runs " + strings.Join(pre, ", ") + " first"
	}
	if len(long) > 0 {
		s += ", then starts " + strings.Join(long, ", ")
	}
	return s + "; the old platform keeps running untouched."
}

// FindDatabases reports the deployed app's databases (runtimes.DataRuntime).
func (Runtime) FindDatabases(ctx context.Context, d *runtimes.Deployment) error {
	return reportDatabases(ctx, d)
}

// Restart restarts the app's containers (runtimes.DataRuntime).
func (Runtime) Restart(ctx context.Context, d *runtimes.Deployment) error {
	// The app's own services only: the databases keep running (they hold the copied data).
	// What Stop paused comes back even if the restart fails.
	return d.Server.Run(ctx, appServices(d, "restart")+"rc=$?\n"+runtimes.ResumeCron(d.Bundle.Dir, cronFiles(d.Bundle.App)...)+"exit $rc\n", d.Output)
}

// Stop stops the app's own services, leaving its databases running (runtimes.AppStopper). Its
// scheduled jobs run in new containers, which stopping the services doesn't prevent, and a push
// would deploy (and start) the app: their cron files are paused until Restart, and a job that's
// running is stopped.
func (Runtime) Stop(ctx context.Context, d *runtimes.Deployment) error {
	oneOff := "docker ps -q --filter label=com.docker.compose.project=" + shq(project(d.Bundle.App)) + " --filter label=com.docker.compose.oneoff=True | xargs -r docker stop\n"
	return d.Server.Run(ctx, runtimes.PauseCron(d.Bundle.Dir, cronFiles(d.Bundle.App)...)+appServices(d, "stop")+"rc=$?\n"+oneOff+"[ $rc = 0 ] || exit $rc\n", d.Output)
}

// cronFiles are the cron files that start the app's containers: scheduled jobs, deploy on push.
func cronFiles(app string) []string {
	return []string{"paasout-" + app, path.Base(AutodeployCronFile(app))}
}

// appServices runs `docker compose <cmd>` on the app's services, every database (whatever its
// engine) left out. With no services left it runs nothing: `docker compose stop` without
// names would stop them all.
func appServices(d *runtimes.Deployment, cmd string) string {
	list := "docker compose config --services"
	if len(d.Bundle.DBServices) > 0 {
		skip := append([]string(nil), d.Bundle.DBServices...)
		sort.Strings(skip)
		for i, s := range skip {
			skip[i] = "-e " + shq(s)
		}
		list += " | grep -vx " + strings.Join(skip, " ") + " || true"
	}
	return "cd " + d.Bundle.Dir + " && svcs=$(" + list + ") && if [ -n \"$svcs\" ]; then docker compose " + cmd + " $svcs; fi\n"
}
