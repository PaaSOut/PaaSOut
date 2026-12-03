// Package backup gives the databases PaaSOut runs on a server (Postgres and MySQL, dev or moved)
// the nightly backups their managed platform used to make: a cron job dumps each one in the
// engine's client image on the database's network (the same way datamove copies data), gzips it,
// keeps 7 days of dumps on the server and, when PAASOUT_BACKUP_S3_* is set, copies each dump to
// an S3-compatible bucket. Credentials live in 0600 env files handed to containers with
// --env-file: never on a command line, never in output.
package backup

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"hash/crc32"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/datamove"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// KeepDays is how many days of dumps stay on the server.
const KeepDays = 7

// S3Image uploads dumps to the bucket (pinned: a new aws-cli changed defaults S3-compatible
// stores reject before).
const S3Image = "amazon/aws-cli:2.43.2"

// Env-file settings for the off-server copy.
const (
	BucketKey    = "PAASOUT_BACKUP_S3_BUCKET"
	EndpointKey  = "PAASOUT_BACKUP_S3_ENDPOINT"
	AccessKeyKey = "PAASOUT_BACKUP_S3_ACCESS_KEY"
	SecretKeyKey = "PAASOUT_BACKUP_S3_SECRET_KEY"
	PrefixKey    = "PAASOUT_BACKUP_S3_PREFIX"
)

//go:embed backup.sh
var script string

// Dir is where an app's backup script, settings and dumps live on the server.
func Dir(app string) string { return runtimes.Root + "/backups/" + app }

// CronPath is the app's backup cron file. App names never contain "--", so it is never another
// app's file.
func CronPath(app string) string { return "/etc/cron.d/paasout-" + app + "--backup" }

// Backed reports whether PaaSOut backs up a database of this engine. Redis and Valkey hold
// caches and queues: they get none.
func Backed(e model.Engine) bool { return e == model.EnginePostgres || e == model.EngineMySQL }

// Databases lists the app's databases that run on the server and get backups, sorted.
func Databases(app *model.App) []string {
	var out []string
	for _, d := range app.Databases {
		if !d.Managed && Backed(d.Engine) {
			out = append(out, d.Name)
		}
	}
	sort.Strings(out)
	return out
}

// File is one file Install writes on the server.
type File struct {
	Path    string
	Content string
	Mode    uint32
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// Files returns what Install writes: the script, one env file per database, the bucket's env
// file when a bucket is set, and the cron file (last).
func Files(app string, eps map[string]runtimes.DBEndpoint, settings map[string]string) ([]File, error) {
	dir := Dir(app)
	files := []File{{Path: dir + "/backup.sh", Content: script, Mode: 0o700}}
	names := make([]string, 0, len(eps))
	for n := range eps {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		ep := eps[n]
		if !Backed(ep.Engine) {
			continue
		}
		env, err := envFile([][2]string{
			{"DB_ENGINE", string(ep.Engine)}, {"DB_IMAGE", datamove.ClientImage(ep)}, {"DB_NETWORK", ep.Network},
			{"DB_HOST", ep.Host}, {"DB_PORT", ep.Port}, {"DB_USER", ep.User}, {"DB_PASSWORD", ep.Password}, {"DB_NAME", ep.Database},
		})
		if err != nil {
			return nil, fmt.Errorf("database %s: %w", n, err)
		}
		files = append(files, File{Path: dir + "/db/" + unsafeName.ReplaceAllString(n, "-") + ".env", Content: env, Mode: 0o600})
	}
	if settings[BucketKey] != "" {
		endpoint := settings[EndpointKey]
		if endpoint != "" && !strings.Contains(endpoint, "://") {
			endpoint = "https://" + endpoint
		}
		prefix := strings.Trim(settings[PrefixKey], "/")
		if prefix != "" {
			prefix += "/"
		}
		env, err := envFile([][2]string{
			{"AWS_ACCESS_KEY_ID", settings[AccessKeyKey]}, {"AWS_SECRET_ACCESS_KEY", settings[SecretKeyKey]},
			{"AWS_ENDPOINT_URL", endpoint},
			// R2 and Spaces accept us-east-1; AWS redirects to the bucket's own region.
			{"AWS_DEFAULT_REGION", "us-east-1"},
			// Checksums only where S3 requires them: S3-compatible stores reject some others.
			{"AWS_REQUEST_CHECKSUM_CALCULATION", "when_required"}, {"AWS_RESPONSE_CHECKSUM_VALIDATION", "when_required"},
			{"BUCKET", settings[BucketKey]}, {"PREFIX", prefix + app + "/"},
		})
		if err != nil {
			return nil, err
		}
		files = append(files, File{Path: dir + "/s3.env", Content: env, Mode: 0o600})
	}
	files = append(files, File{Path: CronPath(app), Content: cron(app), Mode: 0o644})
	return files, nil
}

// envFile writes KEY=value lines as docker --env-file reads them (no quoting); empty values
// are left out.
func envFile(kv [][2]string) (string, error) {
	var b strings.Builder
	for _, p := range kv {
		if p[1] == "" {
			continue
		}
		if strings.ContainsAny(p[1], "\n\r") {
			return "", fmt.Errorf("the value of %s contains a line break", p[0])
		}
		fmt.Fprintf(&b, "%s=%s\n", p[0], p[1])
	}
	return b.String(), nil
}

// cron runs the backup once a night between 03:00 and 03:59 server time, at a minute of its own
// for each app so apps sharing a server don't all dump at once.
func cron(app string) string {
	dir := Dir(app)
	return fmt.Sprintf("# PaaSOut: nightly database backup of %s (paasout docs backups)\n"+
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n"+
		"%d 3 * * * root %s/backup.sh >>%s/backup.log 2>&1\n", app, crc32.ChecksumIEEE([]byte(app))%60, dir, dir)
}

// Install writes the backup files for the app's databases on the server, replacing any from an
// earlier apply (so a removed database or bucket leaves nothing behind). Dumps are kept.
func Install(ctx context.Context, srv runtimes.Server, app string, eps map[string]runtimes.DBEndpoint, settings map[string]string) error {
	files, err := Files(app, eps, settings)
	if err != nil {
		return err
	}
	if err := srv.Run(ctx, fmt.Sprintf("rm -rf %s/db %s/s3.env\n", Dir(app), Dir(app)), io.Discard); err != nil {
		return err
	}
	for _, f := range files {
		if err := srv.Upload(ctx, f.Path, []byte(f.Content), f.Mode); err != nil {
			return err
		}
	}
	return nil
}

// Remove stops the app's nightly backups and deletes their credentials; dumps and the log stay.
func Remove(ctx context.Context, srv runtimes.Server, app string) error {
	d := Dir(app)
	return srv.Run(ctx, fmt.Sprintf("rm -rf %s %s/backup.sh %s/db %s/s3.env\n", CronPath(app), d, d, d), io.Discard)
}

// Dump is one dump on the server.
type Dump struct {
	Database string `json:"database"`
	File     string `json:"file"` // relative to Dir(app)
	Bytes    int64  `json:"bytes"`
	Time     string `json:"time"` // server time, YYYY-MM-DD HH:MM
}

// ErrNotInstalled means the app has no backups on the server.
var ErrNotInstalled = fmt.Errorf("no backups installed")

// secretKeys are the env-file values that must never reach output: passwords and the bucket's
// settings. The rest (engine, host, database name) would only mangle ordinary output.
var secretKeys = map[string]bool{"DB_PASSWORD": true, "AWS_ACCESS_KEY_ID": true, "AWS_SECRET_ACCESS_KEY": true, "AWS_ENDPOINT_URL": true, "BUCKET": true}

// Secrets returns the secret values in the app's backup env files on the server (database
// passwords, the bucket's settings), for the caller to scrub from output. It returns
// ErrNotInstalled when the app has no backup script.
func Secrets(ctx context.Context, srv runtimes.Server, app string) ([]string, error) {
	var buf bytes.Buffer
	d := Dir(app)
	if err := srv.Run(ctx, fmt.Sprintf("[ -x %s/backup.sh ] || exit 0\necho PAASOUT_INSTALLED=1\ncat %s/db/*.env %s/s3.env 2>/dev/null || true\n", d, d, d), &buf); err != nil {
		return nil, err
	}
	var out []string
	installed := false
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if k == "PAASOUT_INSTALLED" {
			installed = true
		} else if ok && v != "" && secretKeys[k] {
			out = append(out, v)
		}
	}
	if !installed {
		return nil, ErrNotInstalled
	}
	return out, nil
}

// Run runs the app's backup now (the nightly job, also logged to backup.log); its output goes
// to out.
func Run(ctx context.Context, srv runtimes.Server, app string, out io.Writer) error {
	d := Dir(app)
	return srv.Run(ctx, fmt.Sprintf("set -o pipefail\n%s/backup.sh 2>&1 | tee -a %s/backup.log\n", d, d), out)
}

// List lists the app's dumps on the server, newest first.
func List(ctx context.Context, srv runtimes.Server, app string) ([]Dump, error) {
	var buf bytes.Buffer
	d := Dir(app)
	if err := srv.Run(ctx, fmt.Sprintf("[ -d %s/dumps ] || exit 0\ncd %s && for f in dumps/*/*.sql.gz; do [ -f \"$f\" ] && printf '%%s\\t%%s\\t%%s\\n' \"${f#dumps/}\" \"$(stat -c %%s \"$f\")\" \"$(stat -c %%Y \"$f\")\"; done; true\n", d, d), &buf); err != nil {
		return nil, err
	}
	var out []Dump
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 3 {
			continue
		}
		size, _ := strconv.ParseInt(f[1], 10, 64)
		when, _ := strconv.ParseInt(f[2], 10, 64)
		db, _, _ := strings.Cut(f[0], "/")
		out = append(out, Dump{Database: db, File: "dumps/" + f[0], Bytes: size, Time: time.Unix(when, 0).UTC().Format("2006-01-02 15:04") + " UTC"})
	}
	// Names end in a UTC timestamp: newest first within each database.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Database != out[j].Database {
			return out[i].Database < out[j].Database
		}
		return out[i].File > out[j].File
	})
	return out, nil
}
