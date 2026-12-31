package kamal

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted/fake"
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
		if !strings.Contains(script, "cd '/opt/paasout/apps/shop'\nbin/kamal app remove </dev/null\n") || strings.Contains(script, "kamal remove") ||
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

// The script reaches the server on stdin, which bin/kamal reads too (docker run -i): it swallowed
// every line after `app remove`, so the databases kept running and --delete-data deleted nothing,
// yet remove reported success. Here the script runs as it does over ssh, with a bin/kamal that
// reads stdin and stubs that only log (rm included).
func TestRemoveRunsEveryLine(t *testing.T) {
	for _, deleteData := range []bool{false, true} {
		bin, dir := t.TempDir(), t.TempDir()
		for path, content := range map[string]string{
			bin + "/docker":      "#!/bin/sh\necho \"docker $*\" >> \"$STUB/calls\"\n",
			bin + "/rm":          "#!/bin/sh\necho \"rm $*\" >> \"$STUB/calls\"\n",
			dir + "/bin/kamal":   "#!/bin/sh\ncat >/dev/null\necho \"kamal $*\" >> \"$STUB/calls\"\n",
			dir + "/accessories": "shop-db\nshop-cache\n",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		srv := fake.New()
		srv.Handle = func(script string, out io.Writer) error {
			cmd := exec.Command("bash", "-s")
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STUB="+bin)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(script), out, out
			return cmd.Run()
		}
		d := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{App: "shop", Dir: dir}, Output: io.Discard}
		if _, err := (Runtime{}).Remove(context.Background(), d, deleteData); err != nil {
			t.Fatal(err)
		}
		want := "kamal app remove\ndocker rm -f shop-db\ndocker rm -f shop-cache\n"
		if deleteData {
			want = "kamal app remove\nkamal accessory remove all -y\nrm -rf /opt/paasout/volumes/shop\n"
		}
		calls, _ := os.ReadFile(bin + "/calls")
		var got string // without the first script's docker inspect
		for _, l := range strings.SplitAfter(string(calls), "\n") {
			if !strings.HasPrefix(l, "docker inspect") {
				got += l
			}
		}
		if got != want {
			t.Errorf("deleteData %v: ran\n%swant\n%s", deleteData, got, want)
		}
	}
}
