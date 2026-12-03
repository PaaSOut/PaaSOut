package migrate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/state"
)

func backupAction(p *Plan) *Action {
	for i := range p.Actions {
		if p.Actions[i].ID == "backups" {
			return &p.Actions[i]
		}
	}
	return nil
}

func TestPlanBackups(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	plan := func(in Inputs) *Plan {
		t.Helper()
		in.Host = "root@203.0.113.5"
		b, err := BuildPlan(context.Background(), in, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b.Plan
	}
	// A dev Postgres: a nightly backup, and a warning that it stays on the server.
	p := plan(Inputs{Source: node})
	a := backupAction(p)
	if a == nil || a.Title != "Nightly backup of db, keeps 7 days on the server" || a.Effect != commands.EffectCreate {
		t.Fatalf("action %+v", a)
	}
	if f := finding(p.Gotchas, "backups-same-server"); f == nil || f.Severity != gotchas.Warning || strings.Contains(f.Fix, "already keeps files") {
		t.Errorf("warning %+v", f)
	}
	// Managed databases left attached have their platform's backups: nothing to add.
	if p := plan(Inputs{Source: parts}); backupAction(p) != nil || finding(p.Gotchas, "backups-same-server") != nil {
		t.Error("backups planned for attached databases")
	}
	// Moved: Postgres and MySQL get backups, Redis doesn't; the app's own bucket is suggested.
	p = plan(Inputs{Source: parts, Databases: "move"})
	if a := backupAction(p); a == nil || a.Title != "Nightly backup of db, reports, keeps 7 days on the server" {
		t.Errorf("action %+v", a)
	}
	if f := finding(p.Gotchas, "backups-same-server"); f == nil || !strings.Contains(f.Fix, "already keeps files") {
		t.Errorf("the app's bucket isn't suggested: %+v", f)
	}
	// With a bucket: no warning, and the plan names the setting, never its value.
	bucket := "PAASOUT_BACKUP_S3_BUCKET=acme-backups-bucket\nPAASOUT_BACKUP_S3_ENDPOINT=nyc3.digitaloceanspaces.com\nPAASOUT_BACKUP_S3_ACCESS_KEY=acme-access-key\nPAASOUT_BACKUP_S3_SECRET_KEY=acme-s3-secret-key\n"
	withBucket := plan(Inputs{Source: node, EnvFile: envFile(t, bucket)})
	if a := backupAction(withBucket); a == nil || !strings.HasSuffix(a.Title, "on the server and in your PAASOUT_BACKUP_S3_BUCKET bucket") {
		t.Errorf("action %+v", a)
	}
	if finding(withBucket.Gotchas, "backups-same-server") != nil || withBucket.Blockers != 0 {
		t.Errorf("findings %+v", withBucket.Gotchas)
	}
	data, _ := json.Marshal(withBucket)
	for _, v := range []string{"acme-backups-bucket", "acme-access-key", "acme-s3-secret-key", "nyc3.digitaloceanspaces"} {
		if strings.Contains(string(data)+withBucket.Text(), v) {
			t.Errorf("%s reaches the plan", v)
		}
	}
	// The bucket's settings are part of the plan id.
	other := plan(Inputs{Source: node, EnvFile: envFile(t, strings.Replace(bucket, "acme-backups-bucket", "acme-other", 1))})
	if other.PlanID == withBucket.PlanID {
		t.Error("another bucket, same plan id")
	}
	// A bucket without credentials can't work.
	if p := plan(Inputs{Source: node, EnvFile: envFile(t, "PAASOUT_BACKUP_S3_BUCKET=acme-backups-bucket\n")}); finding(p.Gotchas, "backup-bucket-keys") == nil || p.Blockers != 1 {
		t.Errorf("no blocker for a bucket without keys: %+v", p.Gotchas)
	}
	// --skip backups: no action, a warning, another plan id.
	skipped := plan(Inputs{Source: node, Skip: []string{"backups"}})
	if backupAction(skipped) != nil {
		t.Error("backups planned with --skip backups")
	}
	if f := finding(skipped.Gotchas, "no-backups"); f == nil || f.Severity != gotchas.Warning || finding(skipped.Gotchas, "backups-same-server") != nil {
		t.Errorf("skip warning %+v", skipped.Gotchas)
	}
	if skipped.PlanID == p.PlanID || skipped.PlanID == plan(Inputs{Source: node}).PlanID {
		t.Error("--skip backups must change the plan id")
	}
}

func TestApplyInstallsBackups(t *testing.T) {
	servers, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	env := envFile(t, "MYSTERY=acme-mystery-value\nPAASOUT_BACKUP_S3_BUCKET=acme-backups-bucket\nPAASOUT_BACKUP_S3_ACCESS_KEY=acme-access-key\nPAASOUT_BACKUP_S3_SECRET_KEY=acme-s3-secret-key\n")
	b, err := BuildPlan(context.Background(), Inputs{Source: node, Host: "root@203.0.113.5", Server: "apps-1", EnvFile: env}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, evs := testEnv()
	if _, err := Apply(context.Background(), e, b); err != nil {
		t.Fatal(err)
	}
	f := servers["root@203.0.113.5"]
	dir := "/opt/paasout/backups/notes"
	if f.files[dir+"/backup.sh"] == "" || !strings.Contains(f.files[dir+"/db/db.env"], "DB_ENGINE=postgres\n") ||
		!strings.Contains(f.files[dir+"/s3.env"], "AWS_SECRET_ACCESS_KEY=acme-s3-secret-key\n") || f.files["/etc/cron.d/paasout-notes--backup"] == "" {
		t.Errorf("backup files: %v", keysOf(f.files))
	}
	for _, ev := range *evs {
		if strings.Contains(ev.Message, "acme-s3-secret-key") || strings.Contains(ev.Message, "acme-backups-bucket") {
			t.Errorf("a setting's value in an event: %q", ev.Message)
		}
	}

	// --skip backups: apply removes the job an earlier apply installed.
	b, err = BuildPlan(context.Background(), Inputs{Source: node, Host: "root@203.0.113.5", Server: "apps-1", EnvFile: envFile(t, "MYSTERY=acme-mystery-value\n"), Skip: []string{"backups"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), e, b); err != nil {
		t.Fatal(err)
	}
	if last := f.scripts[len(f.scripts)-1]; !strings.Contains(last, "rm -rf /etc/cron.d/paasout-notes--backup") || strings.Contains(last, "dumps") {
		t.Errorf("last script %q", last)
	}
}

func TestBackupNow(t *testing.T) {
	servers, _ := setup(t)
	_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Provider: "ssh"})
	e, evs := testEnv()
	srv := connect("root@203.0.113.5").(*fakeServer)
	// Not installed: the server says nothing.
	if _, err := Backup(context.Background(), e, "apps-1", "notes"); commands.AsError(err).Code != "NO_BACKUPS" {
		t.Fatalf("%v", err)
	}
	// Every Run answers with this: the installed marker and env values (the secrets check), a
	// line of backup output that repeats a password, and a dump listing.
	srv.say = "PAASOUT_INSTALLED=1\nDB_PASSWORD=pg-secret-pw\n2026-12-03 10:00:00 db: dumped with pg-secret-pw\ndb/db-20261203-100000.sql.gz\t2097152\t1796292000"
	out, err := Backup(context.Background(), e, "apps-1", "notes")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Dumps) != 1 || !strings.Contains(out.Text(), "2026-12-03 10:00 UTC     2.0 MB  dumps/db/db-20261203-100000.sql.gz") {
		t.Errorf("%s", out.Text())
	}
	if !strings.Contains(servers["root@203.0.113.5"].scripts[2], "/opt/paasout/backups/notes/backup.sh 2>&1 | tee -a /opt/paasout/backups/notes/backup.log") {
		t.Errorf("scripts %v", servers["root@203.0.113.5"].scripts)
	}
	for _, ev := range *evs {
		if strings.Contains(ev.Message, "pg-secret-pw") {
			t.Errorf("a password in an event: %q", ev.Message)
		}
	}
	if _, err := Backup(context.Background(), e, "nope", "notes"); commands.AsError(err).Code != "UNKNOWN_SERVER" {
		t.Errorf("%v", err)
	}
}

func keysOf(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// An app that no longer runs a database on the server (its dev database was dropped from the
// spec) gets no backup action: apply must remove the nightly job an earlier apply installed,
// which would otherwise dump a database that's gone, and fail, every night.
func TestApplyRemovesBackupsNoLongerPlanned(t *testing.T) {
	servers, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	env := envFile(t, "MYSTERY=acme-mystery-value\n")
	b, err := BuildPlan(context.Background(), Inputs{Source: node, Host: "root@203.0.113.5", Server: "apps-1", EnvFile: env}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := testEnv()
	if _, err := Apply(context.Background(), e, b); err != nil {
		t.Fatal(err)
	}
	f := servers["root@203.0.113.5"]
	if f.files["/etc/cron.d/paasout-notes--backup"] == "" {
		t.Fatal("no backup installed")
	}
	spec, _ := os.ReadFile(node)
	noDB := filepath.Join(t.TempDir(), "notes.yaml")
	os.WriteFile(noDB, []byte(strings.Replace(strings.Replace(string(spec), "databases:\n  - { name: db, engine: PG, version: '16', production: false }\n", "", 1),
		"      - { key: DATABASE_URL, scope: RUN_TIME, value: '${db.DATABASE_URL}' }\n", "", 1)), 0o644)
	b, err = BuildPlan(context.Background(), Inputs{Source: noDB, Host: "root@203.0.113.5", Server: "apps-1", EnvFile: env}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Plan.App != "notes" || backupAction(b.Plan) != nil {
		t.Fatalf("app %s, backup action %+v", b.Plan.App, backupAction(b.Plan))
	}
	if _, err := Apply(context.Background(), e, b); err != nil {
		t.Fatal(err)
	}
	if last := f.scripts[len(f.scripts)-1]; !strings.Contains(last, "rm -rf /etc/cron.d/paasout-notes--backup") || strings.Contains(last, "dumps") {
		t.Errorf("the stale nightly backup stays; last script %q", last)
	}
}
