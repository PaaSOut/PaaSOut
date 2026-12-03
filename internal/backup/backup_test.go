package backup

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

var eps = map[string]runtimes.DBEndpoint{
	"db":      {Engine: model.EnginePostgres, Version: "16", Network: "paasout-acme-shop_default", Host: "db", Port: "5432", User: "app", Password: "pg-secret-pw", Database: "shop"},
	"reports": {Engine: model.EngineMySQL, Version: "8.4", Network: "coolify", Host: "x1y2", Port: "3306", User: "root", Password: "my-secret-pw", Database: "reports"},
	"cache":   {Engine: model.EngineRedis, Network: "n", Host: "cache", Port: "6379", Password: "redis-secret-pw"},
}

var s3 = map[string]string{BucketKey: "acme-backups-bucket", EndpointKey: "nyc3.digitaloceanspaces.com", AccessKeyKey: "acme-access-key",
	SecretKeyKey: "acme-s3-secret-key", PrefixKey: "/nightly/"}

func files(t *testing.T, settings map[string]string) map[string]File {
	t.Helper()
	fs, err := Files("acme-shop", eps, settings)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]File{}
	for _, f := range fs {
		out[strings.TrimPrefix(f.Path, Dir("acme-shop")+"/")] = f
	}
	return out
}

func TestFiles(t *testing.T) {
	fs := files(t, s3)
	if _, ok := fs["db/cache.env"]; ok {
		t.Error("Redis must not be backed up")
	}
	db, my, bucket := fs["db/db.env"], fs["db/reports.env"], fs["s3.env"]
	for _, f := range []File{db, my, bucket} {
		if f.Mode != 0o600 {
			t.Errorf("%s: mode %o", f.Path, f.Mode)
		}
	}
	if db.Content != "DB_ENGINE=postgres\nDB_IMAGE=postgres:16\nDB_NETWORK=paasout-acme-shop_default\nDB_HOST=db\nDB_PORT=5432\nDB_USER=app\nDB_PASSWORD=pg-secret-pw\nDB_NAME=shop\n" {
		t.Errorf("db.env:\n%s", db.Content)
	}
	if !strings.Contains(my.Content, "DB_IMAGE=mysql:8.4\n") || !strings.Contains(my.Content, "DB_NETWORK=coolify\n") {
		t.Errorf("reports.env:\n%s", my.Content)
	}
	for _, want := range []string{"AWS_ENDPOINT_URL=https://nyc3.digitaloceanspaces.com\n", "AWS_ACCESS_KEY_ID=acme-access-key\n",
		"AWS_SECRET_ACCESS_KEY=acme-s3-secret-key\n", "BUCKET=acme-backups-bucket\n", "PREFIX=nightly/acme-shop/\n"} {
		if !strings.Contains(bucket.Content, want) {
			t.Errorf("s3.env lacks %q:\n%s", want, bucket.Content)
		}
	}
	sh, cronFile := fs["backup.sh"], fs[CronPath("acme-shop")]
	if sh.Mode != 0o700 || cronFile.Mode != 0o644 {
		t.Errorf("modes %o %o", sh.Mode, cronFile.Mode)
	}
	// The cron file is written last: no job runs before its settings are in place.
	all, _ := Files("acme-shop", eps, s3)
	if all[len(all)-1].Path != CronPath("acme-shop") {
		t.Error("the cron file must be written last")
	}
	if !strings.Contains(cronFile.Content, " 3 * * * root /opt/paasout/backups/acme-shop/backup.sh >>/opt/paasout/backups/acme-shop/backup.log 2>&1\n") {
		t.Errorf("cron:\n%s", cronFile.Content)
	}
	// The script and the cron file are the same for everyone: no value reaches them.
	for _, v := range []string{"pg-secret-pw", "my-secret-pw", "acme-s3-secret-key", "acme-access-key", "acme-backups-bucket"} {
		if strings.Contains(sh.Content+cronFile.Content, v) {
			t.Errorf("%s reaches the script or cron file", v)
		}
	}
	if !strings.Contains(script, S3Image) || !strings.Contains(script, fmt.Sprintf("-mtime +%d ", KeepDays-1)) {
		t.Error("the script must use S3Image and keep KeepDays days")
	}
	// No bucket, no s3.env.
	if _, ok := files(t, nil)["s3.env"]; ok {
		t.Error("s3.env without a bucket")
	}
	// A line break would smuggle another variable into the env file.
	bad := map[string]runtimes.DBEndpoint{"db": {Engine: model.EnginePostgres, Password: "a\nDB_HOST=evil"}}
	if _, err := Files("acme-shop", bad, nil); err == nil {
		t.Error("a line break in a value was accepted")
	}
}

// stubDocker records each docker call's arguments and the env file it was given, and prints a
// dump for a database client.
const stubDocker = `#!/usr/bin/env bash
echo "$*" >>"$STUB_LOG"
case "$*" in
  *aws-cli*) [ -z "${FAIL_UPLOAD:-}" ] ;;
  *bash\ -c*) [ -z "${FAIL_DUMP:-}" ] || exit 1; echo "-- dump via $*" | grep -o 'pg_dump\|mysqldump' ;;
esac
`

func runScript(t *testing.T, dir string, env ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	bin := t.TempDir()
	write(t, filepath.Join(bin, "docker"), stubDocker, 0o755)
	write(t, filepath.Join(bin, "flock"), "#!/bin/sh\nexit 0\n", 0o755)
	cmd := exec.Command("bash", filepath.Join(dir, "backup.sh"))
	cmd.Env = append(os.Environ(), append(env, "PATH="+bin+":"+os.Getenv("PATH"), "STUB_LOG="+filepath.Join(dir, "docker.log"))...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// install writes the files as Install would, into a local directory.
func install(t *testing.T, settings map[string]string) string {
	dir := t.TempDir()
	for rel, f := range files(t, settings) {
		if !strings.HasPrefix(rel, "/") {
			write(t, filepath.Join(dir, rel), f.Content, os.FileMode(f.Mode))
		}
	}
	return dir
}

func TestScriptDumpsKeepsAndUploads(t *testing.T) {
	dir := install(t, s3)
	old := filepath.Join(dir, "dumps/db/db-20000101-031700.sql.gz")
	recent := filepath.Join(dir, "dumps/db/db-20000102-031700.sql.gz")
	write(t, old, "old", 0o600)
	write(t, recent, "recent", 0o600)
	_ = os.Chtimes(old, time.Now().Add(-8*24*time.Hour), time.Now().Add(-8*24*time.Hour))
	_ = os.Chtimes(recent, time.Now().Add(-5*24*time.Hour), time.Now().Add(-5*24*time.Hour))

	out, err := runScript(t, dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"db: dumped dumps/db/db-", "reports: dumped dumps/reports/reports-", "db: copied to the bucket", "reports: copied to the bucket"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("a dump older than 7 days was kept")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Error("a 5-day-old dump was deleted")
	}
	for db, tool := range map[string]string{"db": "pg_dump", "reports": "mysqldump"} {
		got, _ := filepath.Glob(filepath.Join(dir, "dumps", db, db+"-2*.sql.gz"))
		var fresh []string
		for _, g := range got {
			if !strings.Contains(g, "-2000010") {
				fresh = append(fresh, g)
			}
		}
		if len(fresh) != 1 {
			t.Fatalf("%s: dumps %v", db, got)
		}
		if s := gunzip(t, fresh[0]); s != tool+"\n" {
			t.Errorf("%s: dump holds %q", db, s)
		}
		if fi, _ := os.Stat(filepath.Dir(fresh[0])); db == "reports" && fi.Mode().Perm() != 0o700 { // made by the script
			t.Errorf("%s: dump directory mode %o", db, fi.Mode().Perm())
		}
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "docker.log"))
	log := string(calls)
	// Passwords and bucket credentials reach containers through env files only, never argv.
	for _, v := range []string{"pg-secret-pw", "my-secret-pw", "acme-s3-secret-key", "acme-access-key", "acme-backups-bucket"} {
		if strings.Contains(log, v) {
			t.Errorf("%s is on a docker command line:\n%s", v, log)
		}
	}
	for _, want := range []string{"run --rm --network paasout-acme-shop_default --env-file db/db.env postgres:16 bash -c",
		"run --rm --network coolify --env-file db/reports.env mysql:8.4 bash -c", "--env-file s3.env -v " + dir, S3Image} {
		if !strings.Contains(log, want) {
			t.Errorf("no docker call with %q:\n%s", want, log)
		}
	}
}

func TestScriptFailures(t *testing.T) {
	dir := install(t, s3)
	keep := filepath.Join(dir, "dumps/db/db-20000101-031700.sql.gz")
	write(t, keep, "old", 0o600)
	_ = os.Chtimes(keep, time.Now().Add(-30*24*time.Hour), time.Now().Add(-30*24*time.Hour))
	out, err := runScript(t, dir, "FAIL_DUMP=1")
	if err == nil || !strings.Contains(out, "db: dump FAILED") {
		t.Errorf("a failed dump passed: %v\n%s", err, out)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("a failed dump deleted older dumps")
	}
	if parts, _ := filepath.Glob(filepath.Join(dir, "dumps/*/*.part")); len(parts) > 0 {
		t.Errorf("partial dumps left: %v", parts)
	}
	out, err = runScript(t, dir, "FAIL_UPLOAD=1")
	if err == nil || !strings.Contains(out, "db: copy to the bucket FAILED") {
		t.Errorf("a failed upload passed: %v\n%s", err, out)
	}
	// No bucket: dumps only.
	dir = install(t, nil)
	out, err = runScript(t, dir)
	if err != nil || strings.Contains(out, "bucket") {
		t.Errorf("%v\n%s", err, out)
	}
}

func gunzip(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	return string(b)
}

// fakeServer answers every Run with say and records scripts and uploads.
type fakeServer struct {
	say     string
	scripts []string
	uploads []string
}

func (f *fakeServer) Run(_ context.Context, script string, out io.Writer) error {
	f.scripts = append(f.scripts, script)
	_, err := io.WriteString(out, f.say)
	return err
}
func (f *fakeServer) Upload(_ context.Context, path string, _ []byte, _ uint32) error {
	f.uploads = append(f.uploads, path)
	return nil
}
func (f *fakeServer) Host() string { return "root@203.0.113.9" }

func TestInstallRemoveListSecrets(t *testing.T) {
	ctx := context.Background()
	srv := &fakeServer{}
	if err := Install(ctx, srv, "acme-shop", eps, nil); err != nil {
		t.Fatal(err)
	}
	// Stale settings (a removed database or bucket) go first; the cron file comes last.
	if len(srv.scripts) != 1 || !strings.Contains(srv.scripts[0], "rm -rf /opt/paasout/backups/acme-shop/db /opt/paasout/backups/acme-shop/s3.env") ||
		srv.uploads[len(srv.uploads)-1] != "/etc/cron.d/paasout-acme-shop--backup" {
		t.Errorf("%v %v", srv.scripts, srv.uploads)
	}
	srv = &fakeServer{}
	if err := Remove(ctx, srv, "acme-shop"); err != nil || !strings.Contains(srv.scripts[0], "/etc/cron.d/paasout-acme-shop--backup") || strings.Contains(srv.scripts[0], "dumps") {
		t.Errorf("remove: %v %v", err, srv.scripts)
	}
	srv = &fakeServer{say: "db/db-20261203-031700.sql.gz\t2048\t1796267820\ndb/db-20261202-031700.sql.gz\t1024\t1796181420\nnoise\n"}
	dumps, err := List(ctx, srv, "acme-shop")
	if err != nil || len(dumps) != 2 || dumps[0].File != "dumps/db/db-20261203-031700.sql.gz" || dumps[0].Bytes != 2048 || dumps[0].Database != "db" || dumps[0].Time != "2026-12-03 03:17 UTC" || strings.Contains(srv.scripts[0], "-printf") {
		t.Errorf("%+v %v", dumps, err)
	}
	if _, err := Secrets(ctx, &fakeServer{}, "acme-shop"); err != ErrNotInstalled {
		t.Errorf("not installed: %v", err)
	}
	vals, err := Secrets(ctx, &fakeServer{say: "PAASOUT_INSTALLED=1\nDB_PASSWORD=pg-secret-pw\nDB_NAME=reports\nBUCKET=acme-backups-bucket\n"}, "acme-shop")
	if err != nil || len(vals) != 2 || vals[0] != "pg-secret-pw" || vals[1] != "acme-backups-bucket" { // not the database name
		t.Errorf("%v %v", vals, err)
	}
}

func TestDatabases(t *testing.T) {
	app := &model.App{Databases: []model.Database{
		{Name: "managed", Engine: model.EnginePostgres, Managed: true},
		{Name: "moved", Engine: model.EngineMySQL, Moved: true},
		{Name: "dev", Engine: model.EnginePostgres},
		{Name: "cache", Engine: model.EngineRedis},
		{Name: "kv", Engine: model.EngineValkey},
	}}
	if got := strings.Join(Databases(app), ","); got != "dev,moved" {
		t.Errorf("%s", got)
	}
}
