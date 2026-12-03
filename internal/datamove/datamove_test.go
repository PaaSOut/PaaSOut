package datamove

import (
	"context"
	"io"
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
	stub := "mysql() { case \"$*\" in *information_schema*) printf 'posts\\n' ;; *'FROM `posts`'*) echo 3 ;; *) return 1 ;; esac; }\n"
	cmd := exec.Command("bash", "-c", stub+script)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "SRC posts 3\nDST posts 3\n" {
		t.Fatalf("%v\n%s", err, out)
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
