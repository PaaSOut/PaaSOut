package compose

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted/fake"
)

func TestRemove(t *testing.T) {
	if rt, _ := runtimes.Get("compose"); rt == nil {
		t.Fatal("compose isn't registered")
	} else if _, ok := rt.(runtimes.Remover); !ok {
		t.Fatal("compose isn't a Remover")
	}
	for _, deleteData := range []bool{false, true} {
		srv := fake.New()
		srv.Handle = func(script string, out io.Writer) error {
			if strings.HasPrefix(script, "docker volume ls") {
				fmt.Fprintln(out, "paasout-shop_db_data\nshop--uploads")
			}
			return nil
		}
		d := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{App: "shop", Dir: AppDir("shop")}, Output: io.Discard}
		kept, err := Runtime{}.Remove(context.Background(), d, deleteData)
		if err != nil {
			t.Fatal(err)
		}
		script := srv.Scripts[0]
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s", err, out)
		}
		// The routes go first, checked by Caddy with the other apps' routes before the reload.
		validate, reload, down := strings.Index(script, "caddy validate"), strings.Index(script, "caddy reload"), strings.Index(script, "docker compose -p 'paasout-shop' down --remove-orphans")
		if !strings.Contains(script, "cd '/opt/paasout/apps/shop'") || validate < 0 || reload < validate || down < reload {
			t.Errorf("order: %s", script)
		}
		// Only this app's names: no glob over other apps, nothing of the edge but a reload.
		if strings.Contains(script, "apps/*") || strings.Contains(script, "edge/compose.yml down") || regexp.MustCompile(`paasout-shop[^'_]`).MatchString(script) {
			t.Errorf("touches more than shop: %s", script)
		}
		if got := strings.Contains(script, "down --remove-orphans -v"); got != deleteData {
			t.Errorf("deleteData %v: -v %v", deleteData, got)
		}
		if got := strings.Contains(script, "xargs -r docker volume rm"); got != deleteData {
			t.Errorf("deleteData %v: volumes removed %v", deleteData, got)
		}
		if deleteData {
			if kept != nil || len(srv.Scripts) != 1 {
				t.Errorf("kept %v", kept)
			}
			continue
		}
		// The database's volume and a persistent volume (model.VolumeName), both of the project.
		if len(kept) != 2 || kept[0] != "Docker volume paasout-shop_db_data (delete it with: docker volume rm paasout-shop_db_data)" || !strings.HasPrefix(kept[1], "Docker volume shop--uploads ") {
			t.Errorf("kept %q", kept)
		}
		if !strings.Contains(srv.Scripts[1], "label=com.docker.compose.project='paasout-shop'") {
			t.Errorf("volume list: %s", srv.Scripts[1])
		}
	}
}
