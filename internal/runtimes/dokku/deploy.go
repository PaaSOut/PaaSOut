package dokku

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
	"github.com/paasout/paasout/internal/secrets"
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
	if err := srv.Run(ctx, b.Dir+"/deploy.sh\n", d.Output); err != nil {
		return err
	}
	return findDatabases(ctx, d)
}

// FindDatabases reports the deployed app's plugin databases (runtimes.DataRuntime).
func (Runtime) FindDatabases(ctx context.Context, d *runtimes.Deployment) error {
	return findDatabases(ctx, d)
}

// Restart restarts the app's processes; the plugin databases keep running (runtimes.DataRuntime).
func (Runtime) Restart(ctx context.Context, d *runtimes.Deployment) error {
	// ps:start first: after Stop the app isn't running, and starting a running app is a no-op.
	// The scheduled jobs Stop paused come back even if the restart fails.
	app := shq(d.Bundle.App)
	return d.Server.Run(ctx, "dokku ps:start "+app+" </dev/null && dokku ps:restart "+app+" </dev/null\nrc=$?\n"+resumeCron(app, d.Bundle.Dir+"/")+"exit $rc\n", d.Output)
}

// Stop stops the app's processes; its databases (plugin services) keep running. `ps:stop` leaves
// the app's cron tasks in Dokku's crontab, and each runs in a new container: they're put in
// maintenance until Restart (unless a person already did), and a task that's running is stopped.
func (Runtime) Stop(ctx context.Context, d *runtimes.Deployment) error {
	app, dir := shq(d.Bundle.App), d.Bundle.Dir
	pause := "if grep -q '\"cron\"' " + shq(dir+"/app.json") + " 2>/dev/null && [ \"$(dokku cron:report " + app + " --cron-maintenance </dev/null 2>/dev/null)\" != true ]; then\n" +
		"  touch " + shq(dir+"/cron.paused") + " || exit 1\n" +
		"  if dokku cron:set " + app + " maintenance true </dev/null >/dev/null; then echo 'paused the cron tasks'; else\n" +
		"    rm -f " + shq(dir+"/cron.paused") + "; echo \"warning: this Dokku can't pause cron tasks: one that's due during the copy will run\"; fi\nfi\n"
	running := "docker ps -q --filter label=com.dokku.app-name=" + app + " --filter label=com.dokku.container-type=cron | xargs -r docker stop\n"
	return d.Server.Run(ctx, pause+"dokku ps:stop "+app+" </dev/null\nrc=$?\n"+running+"[ $rc = 0 ] || exit $rc\n", d.Output)
}

// resumeCron takes the app's cron tasks out of the maintenance Stop put them in (dir ends in a
// slash, or is empty in deploy.sh, which runs in the app's directory). Dokku keeps that setting
// across deploys, so deploy.sh does this too, for a cutover that was cut off.
func resumeCron(app, dir string) string {
	f := dir + "cron.paused"
	return "if [ -f " + f + " ]; then dokku cron:set " + app + " maintenance </dev/null >/dev/null && rm -f " + f + " && echo 'resumed the cron tasks'; fi\n"
}

// findDatabases asks the datastore plugins where each Postgres and MySQL service is. A copy
// joins the service container's own network namespace and connects to 127.0.0.1, naming the
// container dokku.<plugin>.<service> rather than by id (an upgrade recreates it with a new id,
// and the nightly backup keeps using the name). That works whatever networks the plugin links apps over (a docker link in the
// 1.x plugins, a network per link in 2.x). Postgres connects as the DSN's user, the image's
// superuser (postgres); MySQL as root, whose password the plugin keeps in ROOTPASSWORD in the
// service's directory (`info` only shows its fingerprint).
func findDatabases(ctx context.Context, d *runtimes.Deployment) error {
	b := d.Bundle
	if len(b.DBEndpoints) == 0 {
		return nil
	}
	names := make([]string, 0, len(b.DBEndpoints))
	for n := range b.DBEndpoints {
		names = append(names, n)
	}
	sort.Strings(names)
	var s strings.Builder
	for i, n := range names {
		ep := b.DBEndpoints[n]
		plugin, svc := pluginFor(ep.Engine), shq(ep.Host)
		for _, f := range []struct{ key, flag string }{{"ID", "--id"}, {"DSN", "--dsn"}, {"VERSION", "--version"}} {
			fmt.Fprintf(&s, "echo \"PAASOUT_DB%d_%s=$(dokku %s:info %s %s 2>/dev/null)\"\n", i, f.key, plugin, svc, f.flag)
		}
		if ep.Engine == model.EngineMySQL {
			fmt.Fprintf(&s, "root=$(dokku mysql:info %s --service-root 2>/dev/null); [ -n \"$root\" ] || root=/var/lib/dokku/services/mysql/%s\n", svc, svc)
			fmt.Fprintf(&s, "echo \"PAASOUT_DB%d_ROOT=$(cat \"$root/ROOTPASSWORD\" 2>/dev/null)\"\n", i)
		}
	}
	s.WriteString("true\n")
	var buf bytes.Buffer
	if err := d.Server.Run(ctx, s.String(), &buf); err != nil {
		return fmt.Errorf("asking Dokku's plugins about %s's databases failed: %w", b.App, err) // the output holds passwords
	}
	out := buf.String()
	field := func(i int, k string) string { return selfhosted.Field(out, fmt.Sprintf("PAASOUT_DB%d_%s", i, k)) }
	if d.DBEndpoints == nil {
		d.DBEndpoints = map[string]runtimes.DBEndpoint{}
	}
	for i, n := range names {
		ep := b.DBEndpoints[n]
		id, dsn := field(i, "ID"), field(i, "DSN")
		u, err := url.Parse(dsn)
		if id == "" || err != nil || u.User == nil {
			return fmt.Errorf("Dokku's %s plugin has no service %s (run `dokku %s:info %s` on the server)", pluginFor(ep.Engine), ep.Host, pluginFor(ep.Engine), ep.Host)
		}
		pw, _ := u.User.Password()
		found := runtimes.DBEndpoint{Engine: ep.Engine, Version: selfhosted.ImageVersion(ep.Engine, field(i, "VERSION")),
			Network: "container:dokku." + pluginFor(ep.Engine) + "." + ep.Host, Host: "127.0.0.1", Port: u.Port(), User: u.User.Username(), Password: pw,
			Database: strings.TrimPrefix(u.Path, "/")}
		if ep.Engine == model.EngineMySQL {
			found.User, found.Password = "root", field(i, "ROOT")
			if found.Password == "" {
				return fmt.Errorf("can't read the root password of Dokku's mysql service %s (ROOTPASSWORD in its service directory)", ep.Host)
			}
		}
		if found.Port == "" {
			found.Port = map[model.Engine]string{model.EnginePostgres: "5432", model.EngineMySQL: "3306"}[ep.Engine]
		}
		if d.AddSecret != nil {
			d.AddSecret(pw, found.Password, dsn)
		}
		d.DBEndpoints[n] = found
	}
	return nil
}

func pluginFor(e model.Engine) string {
	if e == model.EngineMySQL {
		return "mysql"
	}
	return "postgres"
}
