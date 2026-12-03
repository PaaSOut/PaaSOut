package datamove

import (
	"context"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// The MySQL count must reach mysql with the table name in backticks; a shell that ran the
// backticks as a command once made every table's count empty, and the copy "matched".
func TestMySQLCountScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	env, script := countScript(dbenv.Conn{Engine: model.EngineMySQL, Host: "old", Port: "3306", User: "u", Password: "p", Database: "blog"},
		runtimes.DBEndpoint{Engine: model.EngineMySQL, Host: "new", Port: "3306", User: "root", Password: "r", Database: "app"})
	dump := "mysqldump() { printf 'CREATE TABLE `posts` (\\n  id int\\n);\\n'; }\n"
	stub := "mysql() { case \"$*\" in *information_schema*) printf 'posts\\n' ;; *'FROM `posts`'*) echo 3 ;; *) return 1 ;; esac; }\n"
	run := func(stubs string) (string, error) {
		cmd := exec.Command("bash", "-c", stubs+script)
		cmd.Env = os.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run(dump + stub)
	if err != nil || out != "DUMP 1\nSRC posts 3\nDST posts 3\n" {
		t.Fatalf("%v\n%s", err, out)
	}
	// A table listing that fails must fail the count, not come back as "no tables".
	failing := "mysql() { case \"$*\" in *information_schema*) echo 'ERROR 1045 (28000): Access denied' >&2; return 1 ;; *) echo 3 ;; esac; }\n"
	if out, err := run(dump + failing); err == nil {
		t.Errorf("a failed table listing passed:\n%s", out)
	}
	// So must a schema dump that fails.
	if out, err := run("mysqldump() { return 2; }\n" + stub); err == nil {
		t.Errorf("a failed schema dump passed:\n%s", out)
	}
}

// A source that lists no tables although its dump has some: the listing went wrong, and an
// empty copy must never pass as a match.
func TestVerifyRefusesNoSourceTablesWithADump(t *testing.T) {
	src := dbenv.Conn{Engine: model.EngineMySQL, Host: "old", Port: "3306", Database: "blog"}
	dst := runtimes.DBEndpoint{Engine: model.EngineMySQL, Network: "n", Host: "new", Port: "3306", Database: "app"}
	if r, err := Verify(context.Background(), countServer{"DUMP 2\n"}, "db", src, dst); err == nil {
		t.Errorf("no tables listed but the dump has 2: %+v", r)
	}
	// A database that's really empty is fine.
	if r, err := Verify(context.Background(), countServer{"DUMP 0\n"}, "db", src, dst); err != nil || !r.OK() || r.Tables != 0 {
		t.Errorf("empty database: %+v %v", r, err)
	}
}

// A restore that fails fails the copy (it once printed "copy complete" anyway), and the copy
// waits for a new database that isn't taking connections yet.
func TestCopyScriptFailsAndWaits(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	src := dbenv.Conn{Engine: model.EnginePostgres, Host: "old", Port: "5432", User: "u", Password: "p", Database: "shop"}
	dst := runtimes.DBEndpoint{Engine: model.EnginePostgres, Host: "new", Port: "5432", User: "app", Password: "r", Database: "app"}
	_, script := copyScript(src, dst)
	ready := "n=0; pg_isready() { n=$((n+1)); [ $n -ge 2 ]; }; sleep() { :; }; pg_dump() { echo dump; }; "
	for _, c := range []struct {
		psql, want string
		ok         bool
	}{
		{"psql() { cat >/dev/null; echo \"ready after $n\"; }", "ready after 2\ncopy complete\n", true},
		{"psql() { cat >/dev/null; return 2; }", "", false},
	} {
		out, err := exec.Command("bash", "-c", ready+c.psql+"\n"+script).CombinedOutput()
		if (err == nil) != c.ok || string(out) != c.want {
			t.Errorf("%s: %v %q", c.psql, err, out)
		}
	}
}

// countServer answers a count script with fixed output.
type countServer struct{ out string }

func (s countServer) Run(_ context.Context, _ string, out io.Writer) error {
	_, err := io.WriteString(out, s.out)
	return err
}
func (countServer) Upload(context.Context, string, []byte, uint32) error { return nil }
func (countServer) Host() string                                         { return "root@203.0.113.9" }

func TestVerifyRefusesMissingCounts(t *testing.T) {
	src := dbenv.Conn{Engine: model.EngineMySQL, Host: "old", Port: "3306", Database: "blog"}
	dst := runtimes.DBEndpoint{Engine: model.EngineMySQL, Network: "n", Host: "new", Port: "3306", Database: "app"}
	r, err := Verify(context.Background(), countServer{"SRC posts 3\nDST posts 3\n"}, "db", src, dst)
	if err != nil || !r.OK() || r.Tables != 1 || r.Rows != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Verify(context.Background(), countServer{"SRC posts \nDST posts \n"}, "db", src, dst); err == nil || !strings.Contains(err.Error(), "no count for table posts") {
		t.Errorf("an empty count passed: %v", err)
	}
}

func TestNoPasswordsOnCommandLines(t *testing.T) {
	src := dbenv.Conn{Engine: model.EnginePostgres, Host: "db.example.com", Port: "25060", User: "doadmin", Password: "src-secret-pw", Database: "d",
		Params: url.Values{"sslmode": {"require"}, "schema": {"public"}, "connection_limit": {"5"}}}
	dst := runtimes.DBEndpoint{Engine: model.EnginePostgres, Host: "db", Port: "5432", User: "app", Password: "dst-secret-pw", Database: "app"}
	for _, f := range []func(dbenv.Conn, runtimes.DBEndpoint) (map[string]string, string){copyScript, countScript} {
		env, script := f(src, dst)
		if strings.Contains(script, "secret-pw") || strings.Contains(script, "_URL") {
			t.Errorf("a password or URL reaches the script text:\n%s", script)
		}
		if env["SRC_SSLMODE"] != "require" || strings.Contains(strings.Join(mapValues(env), " "), "schema") {
			t.Errorf("only libpq's sslmode may pass through: %v", env)
		}
	}
	_, script := copyScript(src, dst)
	if !strings.Contains(script, "psql --single-transaction") {
		t.Error("the Postgres restore must be one transaction")
	}
	_, my := copyScript(dbenv.Conn{Engine: model.EngineMySQL, Host: "h", Port: "3306"}, runtimes.DBEndpoint{Engine: model.EngineMySQL})
	if !strings.Contains(my, "sed -E '/^(") {
		t.Error("DEFINER must only be stripped from DDL lines")
	}
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
