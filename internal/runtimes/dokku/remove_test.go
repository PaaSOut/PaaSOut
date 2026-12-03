package dokku

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted/fake"
)

func TestRemove(t *testing.T) {
	for _, deleteData := range []bool{false, true} {
		srv := fake.New()
		srv.Handle = func(script string, out io.Writer) error {
			if strings.HasPrefix(script, "cat ") {
				// What this app created; a line that isn't "<plugin> <service>" is ignored.
				fmt.Fprintln(out, "postgres shop-db\nredis shop-cache\n$(reboot) x")
			}
			return nil
		}
		d := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{App: "shop", Dir: runtimes.AppDir("shop")}, Output: io.Discard}
		kept, err := Runtime{}.Remove(context.Background(), d, deleteData)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(srv.Scripts[0], "/opt/paasout/apps/shop/dokku-services") {
			t.Errorf("first script %s", srv.Scripts[0])
		}
		script := srv.Scripts[1]
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s", err, out)
		}
		unlink, destroy := strings.Index(script, "dokku postgres:unlink 'shop-db' 'shop'"), strings.Index(script, "dokku apps:destroy 'shop' --force")
		if unlink < 0 || destroy < unlink || !strings.Contains(script, "dokku redis:unlink 'shop-cache' 'shop'") || strings.Contains(script, "reboot") {
			t.Errorf("script %s", script)
		}
		if got := strings.Contains(script, "dokku postgres:destroy 'shop-db' --force"); got != deleteData {
			t.Errorf("deleteData %v: service destroyed %v", deleteData, got)
		}
		if strings.Count(script, ":destroy") != map[bool]int{false: 1, true: 3}[deleteData] {
			t.Errorf("destroys something else: %s", script)
		}
		if deleteData {
			if kept != nil {
				t.Errorf("kept %v", kept)
			}
			continue
		}
		if len(kept) != 2 || !strings.Contains(kept[0], "/var/lib/dokku/services/postgres/shop-db") {
			t.Errorf("kept %q", kept)
		}
	}
}
