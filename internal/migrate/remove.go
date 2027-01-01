package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/paasout/paasout/internal/backup"
	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/compose"
	"github.com/paasout/paasout/internal/state"
)

// Binding is what a one-shot approval (cutover, remove) is for: a digest of what decides what
// the step does, and a summary for the person approving.
type Binding = CutoverBinding

// RemoveKey is the approval key for taking an app off a server.
func RemoveKey(server, app string) string { return "remove:" + server + ":" + app }

// BindRemove returns what approving the removal of app from s approves: that server (its host
// and address), that app, and whether its data goes too.
func BindRemove(s *state.Server, app string, deleteData bool) Binding {
	data, _ := json.Marshal(struct {
		Server, Host, Address, App string
		DeleteData                 bool
	}{s.Name, s.Host, s.Address, app, deleteData})
	sum := sha256.Sum256(data)
	what := "keeping its data (databases, volumes, backup dumps)"
	if deleteData {
		what = "deleting its data too (databases, volumes, backup dumps)"
	}
	return Binding{Digest: hex.EncodeToString(sum[:]), Summary: fmt.Sprintf("Remove %s from %s (%s), %s.", app, s.Name, s.Host, what)}
}

// RemoveOutcome is what `paasout remove` did.
type RemoveOutcome struct {
	App         string `json:"app"`
	Server      string `json:"server"`
	Runtime     string `json:"runtime"`
	DataDeleted bool   `json:"data_deleted"`
	// Kept says where each piece of data that stayed is, and how to delete it.
	Kept []string `json:"kept,omitempty"`
	// DirKept: the app's directory stays, holding only what a later deploy of the app needs to use
	// the kept databases: generated.env (their passwords), dokku-services (which ones are its own).
	DirKept bool `json:"dir_kept,omitempty"`
}

// Remove takes an app PaaSOut deployed off a server from the inventory: its cron files go first
// (scheduled jobs, deploy on push, the nightly backup job), and a deploy in progress is waited
// for, so nothing brings the app back; then the runtime removes its containers, routes and
// platform resources, its directory goes and the inventory forgets it. Its data stays unless
// deleteData. approve is called once the app is known to be there, before anything changes; an
// error stops it. settings are PaaSOut's and the runtime's settings (COOLIFY_API_TOKEN, ...).
func Remove(ctx context.Context, e *commands.Env, server, app string, deleteData bool, settings map[string]string, approve func(Binding) error) (*RemoveOutcome, error) {
	if app == "" || strings.ContainsAny(app, "/. ") {
		return nil, commands.Errorf("BAD_APP", commands.ExitUsage, "", "%q isn't an app name", app)
	}
	if !model.ValidAppName(app) {
		// It can't be an app PaaSOut deployed, and its cron files could be another app's
		// (paasout-shop--backup is shop's).
		return nil, commands.Errorf("BAD_APP", commands.ExitUsage, "`paasout servers inspect <server>` lists the apps PaaSOut deployed there",
			"%q isn't an app name PaaSOut deploys: app names are lowercase letters, digits and single hyphens", app)
	}
	s, err := state.FindServer(server)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, commands.Errorf("UNKNOWN_SERVER", commands.ExitUsage, "`paasout servers list` shows your servers", "no server named %q", server)
	}
	srv := connect(s.Host)
	path := runtimes.ManifestPath(app)
	out, err := srv.Output(ctx, fmt.Sprintf("if [ -f %s ]; then cat %s; else echo PAASOUT_NO_APP; fi\n", path, path))
	if err != nil {
		return nil, err
	}
	var m runtimes.Manifest
	if strings.TrimSpace(out) == "PAASOUT_NO_APP" || json.Unmarshal([]byte(out), &m) != nil || m.App != app {
		msg := fmt.Sprintf("PaaSOut didn't deploy an app named %s on %s (no %s there)", app, s.Name, path)
		if forgot, _ := state.RemoveApp(s.Name, app); forgot {
			msg += "; paasout servers list still showed it there, and now doesn't"
		}
		return nil, commands.Errorf("APP_NOT_FOUND", commands.ExitUsage, "`paasout servers inspect "+s.Name+"` lists the apps PaaSOut deployed there", "%s", msg)
	}
	rt, ok := runtimes.Get(m.Runtime)
	remover, _ := rt.(runtimes.Remover)
	if !ok || remover == nil {
		return nil, commands.Errorf("CANT_REMOVE", commands.ExitUsage, "", "%s runs on the %s runtime, which PaaSOut can't remove apps from", app, m.Runtime)
	}
	if err := approve(BindRemove(s, app, deleteData)); err != nil {
		return nil, err
	}
	for _, v := range settings {
		e.Redactor.Add(v)
	}
	// What PaaSOut itself set up beside the runtime that runs on its own: cron files (scheduled
	// jobs, deploy on push, the nightly backup). Exact names only: never another app's. Then no
	// new deploy starts (autodeploy.sh checks its cron file once it holds deploy.lock), and one in
	// progress is waited for.
	if err := backup.Remove(ctx, srv, app); err != nil {
		return nil, err
	}
	dir := runtimes.AppDir(app)
	if _, err := srv.Output(ctx, fmt.Sprintf("set -e\nrm -f /etc/cron.d/paasout-%s %s\n", app, compose.AutodeployCronFile(app))); err != nil {
		return nil, commands.Errorf("REMOVE_FAILED", commands.ExitRemote, "run remove again (it's safe to repeat)", "removing %s's cron jobs on %s failed: %v", app, s.Name, err)
	}
	e.Progress("remove", "waiting for any deploy of %s in progress (up to %d minutes)", app, deployWait/60)
	busy, err := srv.Output(ctx, waitForDeploy(dir))
	if err != nil {
		return nil, commands.Errorf("REMOVE_FAILED", commands.ExitRemote, "run remove again (it's safe to repeat)", "checking for a deploy of %s in progress on %s failed: %v", app, s.Name, err)
	}
	if strings.Contains(busy, "PAASOUT_DEPLOY_BUSY") {
		return nil, commands.Errorf("DEPLOY_IN_PROGRESS", commands.ExitRemote,
			fmt.Sprintf("let it finish (its log: %s/autodeploy.log, or the terminal running deploy.sh), then run remove again: the approval holds until it succeeds", dir),
			"a deploy of %s on %s is still running after %d minutes, so its containers weren't removed; its cron jobs are already off, so no new deploy starts", app, s.Name, deployWait/60)
	}
	tail := &tailWriter{max: 30, emit: func(l string) { e.Output("remove", l) }}
	dep := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{Runtime: m.Runtime, App: app, Dir: runtimes.AppDir(app)},
		Settings: settings, Address: s.Address, Output: tail, AddSecret: e.Redactor.Add,
		Progress: func(step, msg string) { e.Progress(step, "%s", msg) }}
	e.Progress("remove", "removing %s from %s (%s)", app, s.Name, m.Runtime)
	kept, err := remover.Remove(ctx, dep, deleteData)
	if err != nil {
		return nil, commands.Errorf("REMOVE_FAILED", commands.ExitRemote,
			"fix the cause, then run remove again: it's safe to repeat, and the approval holds until it succeeds",
			"removing %s from %s failed: %v\n%s", app, s.Name, err, strings.Join(tail.lines(e.Redactor), "\n"))
	}
	res := &RemoveOutcome{App: app, Server: s.Name, Runtime: m.Runtime, DataDeleted: deleteData, Kept: kept}

	// The app's directory.
	script := "set -e\n"
	if deleteData {
		script += fmt.Sprintf("rm -rf %s %s\n", dir, backup.Dir(app))
	} else {
		script += keepDatabaseFiles(dir)
	}
	left, err := srv.Output(ctx, script)
	if err != nil {
		return nil, commands.Errorf("REMOVE_FAILED", commands.ExitRemote, "run remove again (it's safe to repeat)", "removing %s's files on %s failed: %v", app, s.Name, err)
	}
	if !deleteData {
		if strings.Contains(left, "PAASOUT_KEPT generated.env") {
			res.DirKept = true
			res.Kept = append(res.Kept, fmt.Sprintf("Generated database passwords in %s/generated.env, which a later deploy of %s reuses (delete them with: rm -rf %s)", dir, app, dir))
		}
		if strings.Contains(left, "PAASOUT_KEPT dokku-services") {
			res.DirKept = true
			res.Kept = append(res.Kept, fmt.Sprintf("The list of its database services in %s/dokku-services, which lets a later deploy of %s use them again (once they're destroyed, delete it with: rm -rf %s)", dir, app, dir))
		}
		if dumps, err := backup.List(ctx, srv, app); err == nil && len(dumps) > 0 {
			res.Kept = append(res.Kept, fmt.Sprintf("%s in %s/dumps (delete them with: rm -rf %s)", countOf(len(dumps), "backup dump"), backup.Dir(app), backup.Dir(app)))
		}
	}
	if _, err := state.RemoveApp(s.Name, app); err != nil {
		return nil, err
	}
	// The approval was for this one removal.
	_ = state.Unapprove(RemoveKey(s.Name, app))
	if deleteData {
		// The server's data is gone: a later apply copies data onto the server again.
		_ = state.Unmark(CutoverKey(s.Name, app))
	}
	return res, nil
}

// Text says what went and where the kept data is.
func (o *RemoveOutcome) Text() string {
	var b strings.Builder
	files := runtimes.AppDir(o.App)
	if o.DirKept {
		files = "its files in " + files + " (except what's listed below)"
	}
	fmt.Fprintf(&b, "Removed %s from %s (%s): its containers, routes, cron jobs and %s.", o.App, o.Server, o.Runtime, files)
	switch {
	case o.DataDeleted:
		b.WriteString(" Its data was deleted too.")
	case len(o.Kept) == 0:
		b.WriteString(" It had no data on the server.")
	default:
		b.WriteString(" Its data was kept:")
		for _, k := range o.Kept {
			b.WriteString("\n  " + k)
		}
	}
	return b.String()
}

// deployWait is how long remove waits for a deploy in progress, in seconds (a var for tests).
var deployWait = 15 * 60

// waitForDeploy waits until no deploy of the app holds its deploy.lock (deploy.sh and deploy on
// push take it), printing PAASOUT_DEPLOY_BUSY when one still does after deployWait. It polls
// with flock -n, which util-linux and BusyBox flock both have.
func waitForDeploy(dir string) string {
	return fmt.Sprintf("cd %s 2>/dev/null || exit 0\ncommand -v flock >/dev/null 2>&1 || exit 0\nexec 9>>deploy.lock\nn=0\n", dir) +
		fmt.Sprintf("until flock -n 9; do\n  [ \"$n\" -lt %d ] || { echo PAASOUT_DEPLOY_BUSY; exit 0; }\n  sleep 1; n=$((n + 1))\ndone\n", deployWait)
}

// keepDatabaseFiles empties an app's directory except what a later deploy of the app needs to use
// the databases remove keeps: generated.env (the passwords they were created with) and
// dokku-services (the Dokku services the app created: deploy.sh links no others, as they could be
// another app's). It prints "PAASOUT_KEPT <file>" for each that stays. An empty one goes (every
// deploy creates generated.env, empty for an app without databases), and with none left so does
// the directory.
func keepDatabaseFiles(dir string) string {
	return fmt.Sprintf("cd %s && find . -mindepth 1 -maxdepth 1 ! -name generated.env ! -name dokku-services -exec rm -rf {} +\n", dir) +
		"kept=\nfor f in generated.env dokku-services; do if [ -s $f ]; then echo \"PAASOUT_KEPT $f\"; kept=1; else rm -f $f; fi; done\n" +
		"if [ -z \"$kept\" ]; then cd / && rm -rf " + dir + "; fi\n"
}
