// Package datamove copies a database's data onto the server and checks the copy. Everything runs
// on the server, in the database's official client image, so data never passes through the
// machine running PaaSOut. Credentials travel in a 0600 env file that's removed afterwards, never
// on a command line.
package datamove

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Server is what datamove needs from a server.
type Server interface {
	runtimes.Server
}

// Result is what a copy did.
type Result struct {
	Database string           `json:"database"`
	Engine   model.Engine     `json:"engine"`
	From     string           `json:"from"` // redacted source
	Tables   int              `json:"tables"`
	Rows     int64            `json:"rows"`
	Source   map[string]int64 `json:"source_counts"`
	Target   map[string]int64 `json:"target_counts"`
	// Differences lists tables whose row counts differ (expected for a test copy of a live
	// database; a failure for the final copy).
	Differences []string `json:"differences,omitempty"`
}

// OK reports whether every table matches.
func (r *Result) OK() bool { return len(r.Differences) == 0 }

// Text summarises a result.
func (r *Result) Text() string {
	s := fmt.Sprintf("%s: copied %d tables, %d rows from %s", r.Database, r.Tables, r.Rows, r.From)
	if r.OK() {
		return s + "; every table's row count matches."
	}
	return s + fmt.Sprintf("; %d table(s) differ: %s", len(r.Differences), strings.Join(r.Differences, ", "))
}

// Copy replaces the target database's contents with the source's, then counts rows on both sides.
func Copy(ctx context.Context, srv Server, name string, src dbenv.Conn, dst runtimes.DBEndpoint, out io.Writer) (*Result, error) {
	if src.Engine != dst.Engine {
		return nil, fmt.Errorf("the old database is %s but the new one is %s", src.Engine, dst.Engine)
	}
	if !dbenv.Copyable(src.Engine) {
		return nil, fmt.Errorf("copying %s data isn't supported", src.Engine)
	}
	env, script := copyScript(src, dst)
	if err := runWithEnv(ctx, srv, dst, env, script, out); err != nil {
		return nil, fmt.Errorf("copying %s failed: %w", name, err)
	}
	return Verify(ctx, srv, name, src, dst)
}

// Verify counts every table's rows on both sides.
func Verify(ctx context.Context, srv Server, name string, src dbenv.Conn, dst runtimes.DBEndpoint) (*Result, error) {
	env, script := countScript(src, dst)
	var buf bytes.Buffer
	if err := runWithEnv(ctx, srv, dst, env, script, &buf); err != nil {
		return nil, fmt.Errorf("counting rows in %s failed: %w\n%s", name, err, lastLines(buf.String(), 10))
	}
	r := &Result{Database: name, Engine: src.Engine, From: src.Redacted(), Source: map[string]int64{}, Target: map[string]int64{}}
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		side, rest, ok := strings.Cut(sc.Text(), " ")
		if !ok || (side != "SRC" && side != "DST") {
			continue
		}
		table, n, ok := strings.Cut(rest, " ")
		count, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if !ok || err != nil {
			// A table whose count came back empty: the query failed. Never let that pass as a match.
			return nil, fmt.Errorf("counting rows in %s failed: no count for table %s", name, table)
		}
		if side == "SRC" {
			r.Source[table] = count
		} else {
			r.Target[table] = count
		}
	}
	tables := map[string]bool{}
	for t := range r.Source {
		tables[t] = true
	}
	for t := range r.Target {
		tables[t] = true
	}
	for t := range tables {
		s, okS := r.Source[t]
		d, okD := r.Target[t]
		if !okS || !okD || s != d {
			r.Differences = append(r.Differences, fmt.Sprintf("%s (old %s, new %s)", t, count(s, okS), count(d, okD)))
		}
		r.Rows += d
	}
	sort.Strings(r.Differences)
	r.Tables = len(r.Target)
	return r, nil
}

func count(n int64, ok bool) string {
	if !ok {
		return "missing"
	}
	return strconv.FormatInt(n, 10)
}

func pgURL(user, pw, host, port, db string, params url.Values) string {
	u := url.URL{Scheme: "postgresql", User: url.UserPassword(user, pw), Host: host + ":" + port, Path: "/" + db}
	if len(params) > 0 {
		u.RawQuery = params.Encode()
	}
	return u.String()
}

// copyScript returns the env (secret) and the shell script (not secret) for a copy.
func copyScript(src dbenv.Conn, dst runtimes.DBEndpoint) (map[string]string, string) {
	switch src.Engine {
	case model.EnginePostgres:
		params := url.Values{}
		for k, v := range src.Params {
			params[k] = v
		}
		if params.Get("sslmode") == "" && !isLocal(src.Host) {
			params.Set("sslmode", "prefer")
		}
		env := map[string]string{
			"SRC_URL": pgURL(src.User, src.Password, src.Host, src.Port, src.Database, params),
			"DST_URL": pgURL(dst.User, dst.Password, dst.Host, dst.Port, dst.Database, nil),
		}
		// Plain SQL with DROP ... IF EXISTS first, so a re-run (the final copy) replaces the test
		// copy; ownership and grants are left out, since the users differ.
		// set -e: a failed restore must fail the copy, not print "copy complete". A database
		// the runtime just created may still be initialising: wait until it takes connections.
		return env, `set -eo pipefail
for i in $(seq 1 90); do pg_isready -q -d "$DST_URL" && break; sleep 2; done
pg_dump --no-owner --no-privileges --clean --if-exists "$SRC_URL" | psql -v ON_ERROR_STOP=1 -q -o /dev/null "$DST_URL"
echo "copy complete"`
	default: // mysql
		env := map[string]string{"SH": src.Host, "SP": src.Port, "SU": src.User, "SPW": src.Password, "SDB": src.Database,
			"DH": dst.Host, "DP": dst.Port, "DU": dst.User, "DPW": dst.Password, "DDB": dst.Database}
		// DEFINER clauses name the old platform's users, which don't exist here; GTID purges are
		// for replicas. mysqldump drops each table before recreating it.
		return env, `set -eo pipefail
for i in $(seq 1 90); do mysqladmin ping -h"$DH" -P"$DP" --silent >/dev/null 2>&1 && break; sleep 2; done
MYSQL_PWD="$SPW" mysqldump -h"$SH" -P"$SP" -u"$SU" --single-transaction --routines --triggers --events --set-gtid-purged=OFF --no-tablespaces "$SDB" \
  | sed -E 's/DEFINER=` + "`[^`]+`@`[^`]+`" + `//g' \
  | MYSQL_PWD="$DPW" mysql -h"$DH" -P"$DP" -u"$DU" "$DDB"
echo "copy complete"`
	}
}

func countScript(src dbenv.Conn, dst runtimes.DBEndpoint) (map[string]string, string) {
	env, _ := copyScript(src, dst)
	switch src.Engine {
	case model.EnginePostgres:
		return env, `count() { # side url
  psql -At "$2" -c "SELECT format('%I.%I', schemaname, relname) FROM pg_stat_user_tables ORDER BY 1" | while read -r t; do
    echo "$1 $t $(psql -At "$2" -c "SELECT count(*) FROM $t")"
  done
}
count SRC "$SRC_URL"; count DST "$DST_URL"`
	default:
		// The backticks quoting the table name are escaped: inside double quotes the shell would
		// run them as a command substitution.
		return env, `count() { # side host port user pw db
  MYSQL_PWD="$5" mysql -N -B -h"$2" -P"$3" -u"$4" -e "SELECT table_name FROM information_schema.tables WHERE table_schema='$6' AND table_type='BASE TABLE' ORDER BY 1" | while read -r t; do
    echo "$1 $t $(MYSQL_PWD="$5" mysql -N -B -h"$2" -P"$3" -u"$4" "$6" -e "SELECT COUNT(*) FROM \` + "`" + `$t\` + "`" + `")"
  done
}
count SRC "$SH" "$SP" "$SU" "$SPW" "$SDB"; count DST "$DH" "$DP" "$DU" "$DPW" "$DDB"`
	}
}

// runWithEnv runs script in the engine's client image on the database's network, with env in a
// 0600 file that's removed when the run ends.
func runWithEnv(ctx context.Context, srv Server, dst runtimes.DBEndpoint, env map[string]string, script string, out io.Writer) error {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	file := runtimes.Root + "/data/" + hex.EncodeToString(id) + ".env"
	var b strings.Builder
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.ContainsAny(env[k], "\n\r") {
			return fmt.Errorf("a connection value contains a line break")
		}
		fmt.Fprintf(&b, "%s=%s\n", k, env[k])
	}
	if err := srv.Upload(ctx, file, []byte(b.String()), 0o600); err != nil {
		return err
	}
	image := clientImage(dst)
	q := "'" + strings.ReplaceAll(script, "'", `'\''`) + "'"
	run := fmt.Sprintf("trap 'rm -f %s' EXIT\nset -e\ndocker run --rm --network %s --env-file %s %s bash -c %s\n", file, dst.Network, file, image, q)
	return srv.Run(ctx, run, out)
}

func clientImage(dst runtimes.DBEndpoint) string {
	switch dst.Engine {
	case model.EnginePostgres:
		return "postgres:" + orDefault(dst.Version, "17")
	default:
		return "mysql:" + orDefault(dst.Version, "8.4")
	}
}

func isLocal(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || !strings.Contains(host, ".")
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
