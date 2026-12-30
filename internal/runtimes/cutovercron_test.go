package runtimes_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/compose"
	"github.com/paasout/paasout/internal/runtimes/dokku"
	"github.com/paasout/paasout/internal/runtimes/kamal"
)

// shell runs the runtimes' scripts here, with stubs for the server's commands. Like ssh, it sends
// the script on stdin, and the stubs read stdin as bin/kamal does (docker run -i): a command that
// isn't given </dev/null swallows the rest of the script.
type shell struct{ bin string }

func (s shell) Run(_ context.Context, script string, out io.Writer) error {
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "PATH="+s.bin+":"+os.Getenv("PATH"), "STUB="+s.bin)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}
func (shell) Upload(context.Context, string, []byte, uint32) error { return nil }
func (shell) Host() string                                         { return "root@localhost" }

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

type lifecycle interface {
	Stop(context.Context, *runtimes.Deployment) error
	Restart(context.Context, *runtimes.Deployment) error
}

// Scheduled jobs run in new containers, so stopping the app didn't stop them: one that was due
// during a cutover's final copy wrote to the database being filled. Stop pauses them and stops a
// running one; Restart brings back only what Stop paused, even when the restart itself fails.
func TestCutoverPausesCronFiles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rt    lifecycle
		files []string // the app's cron files
		ps    string   // the filter that finds a running job
	}{
		{"compose", compose.Runtime{}, []string{"paasout-shop", "paasout-shop--autodeploy"}, "label=com.docker.compose.project=paasout-shop --filter label=com.docker.compose.oneoff=True"},
		{"kamal", kamal.Runtime{}, []string{"paasout-shop"}, "name=^/?shop-web-exec-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, dir, cron := t.TempDir(), t.TempDir(), t.TempDir()
			orig := runtimes.CronDir
			runtimes.CronDir = cron
			defer func() { runtimes.CronDir = orig }()
			write(t, bin+"/docker", `#!/bin/sh
echo "$*" >> "$STUB/calls"
case "$*" in *"config --services") echo web ;; "ps -q"*) echo job1 ;; *restart*) [ ! -f "$STUB/fail" ] ;; esac
`, 0o755)
			write(t, dir+"/bin/kamal", "#!/bin/sh\ncat >/dev/null\necho \"kamal $*\" >> \"$STUB/calls\"\ncase \"$*\" in *boot) [ ! -f \"$STUB/fail\" ] ;; esac\n", 0o755)
			write(t, dir+"/crontab", "0 3 * * * root cd /x && bin/kamal app exec --roles web 'tidy' >> /var/log/x.log 2>&1\n", 0o644)
			other := []string{"paasout-shop-two", "paasout-shop--backup"}
			for _, f := range append(other, tc.files...) {
				write(t, cron+"/"+f, "job "+f, 0o644)
			}
			var out bytes.Buffer
			d := &runtimes.Deployment{Server: shell{bin}, Bundle: &runtimes.Bundle{App: "shop", Dir: dir}, Output: &out}
			run := func(what string, f func(context.Context, *runtimes.Deployment) error, wantErr bool) {
				t.Helper()
				if err := f(context.Background(), d); (err != nil) != wantErr {
					t.Fatalf("%s: %v\n%s", what, err, out.String())
				}
			}
			on := func(what string, want bool) {
				t.Helper()
				for _, f := range tc.files {
					if exists(cron+"/"+f) != want {
						t.Errorf("%s: %s on = %v, want %v", what, f, !want, want)
					}
				}
				for _, f := range other {
					if !exists(cron + "/" + f) {
						t.Errorf("%s: %s isn't this cutover's to pause", what, f)
					}
				}
			}

			run("stop", tc.rt.Stop, false)
			on("stopped", false)
			calls, _ := os.ReadFile(bin + "/calls")
			if !strings.Contains(string(calls), tc.ps) || !strings.Contains(string(calls), "stop job1") {
				t.Errorf("the running job wasn't stopped:\n%s", calls)
			}
			run("stop again (a cutover that was cut off)", tc.rt.Stop, false)
			run("restart", tc.rt.Restart, false)
			on("restarted", true)

			run("stop", tc.rt.Stop, false)
			write(t, bin+"/fail", "", 0o644)
			run("a restart that fails", tc.rt.Restart, true)
			on("after a failed restart", true)
			_ = os.Remove(bin + "/fail")

			// Turned off by the person: stays off. Installed by a deploy meanwhile: the newer one stays.
			_ = os.Remove(cron + "/paasout-shop")
			run("stop", tc.rt.Stop, false)
			run("restart", tc.rt.Restart, false)
			if exists(cron + "/paasout-shop") {
				t.Error("restart turned on a job the person had turned off")
			}
			write(t, cron+"/paasout-shop", "old", 0o644)
			run("stop", tc.rt.Stop, false)
			write(t, cron+"/paasout-shop", "new", 0o644)
			run("restart", tc.rt.Restart, false)
			if got, _ := os.ReadFile(cron + "/paasout-shop"); string(got) != "new" || exists(dir+"/paasout-shop.paused") {
				t.Errorf("a deploy's newer cron file was replaced: %q", got)
			}
		})
	}
}

// Dokku keeps a stopped app's cron tasks in its crontab: Stop puts them in maintenance, unless a
// person already did.
func TestCutoverPausesDokkuCron(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	write(t, bin+"/docker", "#!/bin/sh\necho \"docker $*\" >> \"$STUB/calls\"\ncase \"$*\" in \"ps -q\"*) echo job1 ;; esac\n", 0o755)
	write(t, bin+"/dokku", `#!/bin/sh
cat >/dev/null
echo "$*" >> "$STUB/calls"
case "$1" in
cron:report) cat "$STUB/maintenance" 2>/dev/null; true ;;
cron:set) [ ! -f "$STUB/old" ] || exit 1; printf %s "$4" > "$STUB/maintenance" ;;
esac
`, 0o755)
	maintenance := func() string { b, _ := os.ReadFile(bin + "/maintenance"); return string(b) }
	var out bytes.Buffer
	d := &runtimes.Deployment{Server: shell{bin}, Bundle: &runtimes.Bundle{App: "shop", Dir: dir}, Output: &out}
	run := func(f func(context.Context, *runtimes.Deployment) error) {
		t.Helper()
		if err := f(context.Background(), d); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
	}
	rt := dokku.Runtime{}

	write(t, dir+"/app.json", `{"scripts": {}}`, 0o644)
	run(rt.Stop)
	if maintenance() != "" {
		t.Error("an app with no cron tasks was put in maintenance")
	}
	write(t, dir+"/app.json", `{"cron": [{"command": "tidy", "schedule": "0 3 * * *"}]}`, 0o644)
	run(rt.Stop)
	if maintenance() != "true" {
		t.Error("the cron tasks weren't paused")
	}
	calls, _ := os.ReadFile(bin + "/calls")
	if !strings.Contains(string(calls), "label=com.dokku.app-name=shop --filter label=com.dokku.container-type=cron") || !strings.Contains(string(calls), "docker stop job1") {
		t.Errorf("the running task wasn't stopped:\n%s", calls)
	}
	run(rt.Stop) // a cutover that was cut off, run again
	run(rt.Restart)
	if maintenance() != "" {
		t.Error("the cron tasks weren't resumed")
	}
	write(t, bin+"/maintenance", "true", 0o644)
	run(rt.Stop)
	run(rt.Restart)
	if maintenance() != "true" {
		t.Error("restart resumed tasks the person had paused")
	}
	// A Dokku without cron maintenance: say so, and go on.
	_ = os.Remove(bin + "/maintenance")
	write(t, bin+"/old", "", 0o644)
	run(rt.Stop)
	if !strings.Contains(out.String(), "can't pause cron tasks") || exists(dir+"/cron.paused") {
		t.Errorf("an old Dokku must be reported:\n%s", out.String())
	}
}
