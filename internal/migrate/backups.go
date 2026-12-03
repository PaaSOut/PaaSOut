package migrate

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/backup"
	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/state"
)

func init() {
	Features["backups"] = "nightly database dumps on the server (and to a bucket if PAASOUT_BACKUP_S3_* is set)"
}

// planBackups adds the nightly backup of the databases the app runs on the server (a managed
// platform backed them up; the server doesn't) and says where the dumps live. settings are the
// env file's keys.
func planBackups(p *Plan, app *model.App, rt runtimes.Runtime, settings map[string]bool) {
	dbs := backup.Databases(app)
	if len(dbs) == 0 || !rt.Info().DataMove {
		return
	}
	list := strings.Join(dbs, ", ")
	if p.Inputs.Skipped("backups") {
		p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "no-backups", Severity: gotchas.Warning, Title: "No database backups",
			Detail: fmt.Sprintf("%s run on the server with --skip backups: nothing backs them up (apply removes a nightly backup an earlier apply installed; its dumps stay).", list),
			Fix:    "Plan without --skip backups, or back them up yourself."})
		return
	}
	where := "on the server"
	if settings[backup.BucketKey] {
		where += " and in your " + backup.BucketKey + " bucket"
		var missing []string
		for _, k := range []string{backup.AccessKeyKey, backup.SecretKeyKey} {
			if !settings[k] {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "backup-bucket-keys", Severity: gotchas.Blocker, Title: "The backup bucket has no credentials",
				Detail: backup.BucketKey + " is set but " + strings.Join(missing, " and ") + " isn't.",
				Fix:    "Add them to the env file (an access key that can write to the bucket), or remove " + backup.BucketKey + "."})
		}
	} else {
		fix := "Set " + backup.BucketKey + ", " + backup.EndpointKey + ", " + backup.AccessKeyKey + " and " + backup.SecretKeyKey + " (optionally " + backup.PrefixKey + ") in the env file, then plan again: any S3-compatible bucket works (Spaces, S3, R2)."
		for _, g := range p.Gotchas {
			if g.Rule == "object-storage" {
				fix += " The app already keeps files in one: a bucket there (or a prefix in the same one) is the simplest choice."
				break
			}
		}
		p.Gotchas = append(p.Gotchas, gotchas.Finding{Rule: "backups-same-server", Severity: gotchas.Warning, Title: "Database backups stay on the same server",
			Detail: fmt.Sprintf("The nightly dumps of %s are kept on the server itself: if it's lost, so are they.", list),
			Fix:    fix})
	}
	p.Actions = append(p.Actions, Action{ID: "backups", Effect: commands.EffectCreate,
		Title: fmt.Sprintf("Nightly backup of %s, keeps %d days %s", list, backup.KeepDays, where),
		Detail: "A cron job dumps each database in its client image (" + backup.Dir(p.App) + ", logged to backup.log) and keeps " +
			fmt.Sprintf("%d days of gzipped dumps. `paasout backup %s --server <name>` runs it now; `paasout docs backups` shows how to restore. Opt out with --skip backups.", backup.KeepDays, p.App)})
}

// applyBackups installs the nightly backup the plan lists, or removes one an earlier apply
// installed when the plan skips backups or lists none. eps are the databases the runtime reported.
func applyBackups(ctx context.Context, e *commands.Env, srv runtimes.Server, built *Built, eps map[string]runtimes.DBEndpoint, settings map[string]string) error {
	p := built.Plan
	if p.Inputs.Skipped("backups") {
		e.Progress("backups", "--skip backups: removing any nightly backup of %s (its dumps stay)", p.App)
		return backup.Remove(ctx, srv, p.App)
	}
	var planned bool
	for _, a := range p.Actions {
		planned = planned || a.ID == "backups"
	}
	if !planned {
		// No database of the app's on the server any more: a job an earlier apply installed
		// would dump one that's gone. It goes; its dumps stay.
		return backup.Remove(ctx, srv, p.App)
	}
	dbs := map[string]runtimes.DBEndpoint{}
	for _, name := range backup.Databases(built.App) {
		ep, ok := eps[name]
		if !ok {
			return commands.Errorf("BACKUP_FAILED", commands.ExitRemote, "", "the %s runtime didn't report where database %s is on the server", p.Runtime, name)
		}
		dbs[name] = ep
	}
	e.Progress("backups", "installing the nightly backup of %s", p.App)
	if err := backup.Install(ctx, srv, p.App, dbs, settings); err != nil {
		return commands.Errorf("BACKUP_FAILED", commands.ExitRemote, "run `paasout apply` again (it's safe to repeat)", "installing the nightly backup failed: %v", err)
	}
	return nil
}

// BackupOutcome is what `paasout backup` did.
type BackupOutcome struct {
	App    string        `json:"app"`
	Server string        `json:"server"`
	Dir    string        `json:"dir"`
	Dumps  []backup.Dump `json:"dumps"`
}

// Backup runs an app's nightly backup on a server from the inventory now, then lists its dumps.
// Every value in the backup's env files on the server is scrubbed from the output.
func Backup(ctx context.Context, e *commands.Env, server, app string) (*BackupOutcome, error) {
	s, err := state.FindServer(server)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, commands.Errorf("UNKNOWN_SERVER", commands.ExitUsage, "`paasout servers list` shows known servers", "no server named %q", server)
	}
	srv := connect(s.Host)
	values, err := backup.Secrets(ctx, srv, app)
	if errors.Is(err, backup.ErrNotInstalled) {
		return nil, commands.Errorf("NO_BACKUPS", commands.ExitUsage,
			"backups come with apply, for Postgres and MySQL the app runs on the server (unless the plan has --skip backups); `paasout servers inspect "+s.Name+"` lists the server's apps",
			"%s has no backups on %s", app, s.Name)
	}
	if err != nil {
		return nil, err
	}
	e.Redactor.Add(values...)
	e.Progress("backup", "backing up %s on %s", app, s.Name)
	tail := &tailWriter{max: 30, emit: func(l string) { e.Output("backup", l) }}
	if err := backup.Run(ctx, srv, app, tail); err != nil {
		return nil, commands.Errorf("BACKUP_FAILED", commands.ExitRemote,
			"fix the cause above (the same lines are in "+backup.Dir(app)+"/backup.log on the server), then run backup again; older dumps are kept",
			"the backup of %s on %s failed:\n%s", app, s.Name, strings.Join(tail.lines(e.Redactor), "\n"))
	}
	dumps, err := backup.List(ctx, srv, app)
	if err != nil {
		return nil, err
	}
	return &BackupOutcome{App: app, Server: s.Name, Dir: backup.Dir(app), Dumps: dumps}, nil
}

// Text lists the dumps.
func (o *BackupOutcome) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Backed up %s on %s. Dumps in %s:", o.App, o.Server, o.Dir)
	for _, d := range o.Dumps {
		fmt.Fprintf(&b, "\n  %s  %9s  %s", d.Time, sizeText(d.Bytes), d.File)
	}
	return b.String()
}

func sizeText(n int64) string {
	for _, u := range []struct {
		size int64
		unit string
	}{{1 << 30, "GB"}, {1 << 20, "MB"}, {1 << 10, "KB"}} {
		if n >= u.size {
			return fmt.Sprintf("%.1f %s", float64(n)/float64(u.size), u.unit)
		}
	}
	return fmt.Sprintf("%d B", n)
}
