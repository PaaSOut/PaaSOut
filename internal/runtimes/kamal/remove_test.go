package kamal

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
			if strings.Contains(script, "docker inspect") {
				fmt.Fprintln(out, "PAASOUT_DATA=/root/shop-db/data\nPAASOUT_VOLUME=/opt/paasout/volumes/shop/uploads")
			}
			return nil
		}
		d := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{App: "shop", Dir: runtimes.AppDir("shop")}, Output: io.Discard}
		kept, err := Runtime{}.Remove(context.Background(), d, deleteData)
		if err != nil {
			t.Fatal(err)
		}
		if len(srv.Scripts) != 2 {
			t.Fatalf("scripts %q", srv.Scripts)
		}
		// The accessories' data is found before anything is removed.
		if !strings.Contains(srv.Scripts[0], "docker inspect") || strings.Contains(srv.Scripts[0], "rm") {
			t.Errorf("first script %s", srv.Scripts[0])
		}
		script := srv.Scripts[1]
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s", err, out)
		}
		// Kamal works on this app's config only; kamal-proxy, the registry and other apps stay.
		if !strings.Contains(script, "cd '/opt/paasout/apps/shop'\nbin/kamal app remove\n") || strings.Contains(script, "kamal remove") ||
			strings.Contains(script, "proxy") || strings.Contains(script, "paasout-registry") {
			t.Errorf("script %s", script)
		}
		if got := strings.Contains(script, "bin/kamal accessory remove all -y"); got != deleteData {
			t.Errorf("deleteData %v: accessories' data removed %v", deleteData, got)
		}
		// The app's own volume directory, by its exact name.
		if got := strings.Contains(script, "rm -rf '/opt/paasout/volumes/shop'\n"); got != deleteData || strings.Contains(script, "volumes/shop*") {
			t.Errorf("deleteData %v: volumes removed %v", deleteData, got)
		}
		if !strings.Contains(srv.Scripts[0], "'/opt/paasout/volumes/shop'/*") {
			t.Errorf("volumes not listed: %s", srv.Scripts[0])
		}
		if deleteData {
			if kept != nil {
				t.Errorf("kept %v", kept)
			}
			continue
		}
		if !strings.Contains(script, `for c in $(cat accessories); do docker rm -f "$c"`) {
			t.Errorf("accessory containers stay: %s", script)
		}
		if len(kept) != 2 || !strings.HasPrefix(kept[0], "Database files in /root/shop-db/data ") || !strings.HasPrefix(kept[1], "Persistent volume /opt/paasout/volumes/shop/uploads ") {
			t.Errorf("kept %q", kept)
		}
	}
}
