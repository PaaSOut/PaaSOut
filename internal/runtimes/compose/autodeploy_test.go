package compose

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

// autodeploy.sh, run with stub git, flock and deploy.sh: it deploys a new commit once, leaves a
// deployed or failed commit alone, skips while a deploy runs, and keeps the token off argv.
func TestAutodeployScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	b := generate(t, "laravel-multi.yaml") // github acme/shop, branch main, deploy_on_push
	dir, bin := t.TempDir(), t.TempDir()
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	// Its cron file, somewhere the test can delete it.
	cronFile := filepath.Join(t.TempDir(), "paasout-cron")
	write(cronFile, "* * * * * root autodeploy.sh\n", 0o644)
	write(filepath.Join(dir, "autodeploy.sh"), strings.ReplaceAll(file(t, b, "autodeploy.sh"), AutodeployCronFile(b.App), cronFile), 0o755)
	write(filepath.Join(dir, "paasout.env"), "PAASOUT_GIT_TOKEN=tok-123-secret\n", 0o600)
	write(filepath.Join(dir, "release", "commits"), "aaaa https://github.com/acme/shop.git main\n", 0o644)
	// deploy.sh records the commit it deployed, as the real one does, unless FAIL is set.
	write(filepath.Join(dir, "deploy.sh"), `#!/bin/sh
echo "deploy locked=$PAASOUT_DEPLOY_LOCKED" >> calls
[ -z "$FAIL" ] || exit 3
echo "$HEAD https://github.com/acme/shop.git main" > release/commits
`, 0o755)
	write(filepath.Join(bin, "git"), `#!/bin/sh
echo "ARGV $*" >> "$CALLS"
env | grep '^GIT_CONFIG' >> "$CALLS"
[ "$1 $3" = "ls-remote refs/heads/main" ] && printf '%s\trefs/heads/main\n' "$HEAD"
`, 0o755)
	write(filepath.Join(bin, "flock"), `#!/bin/sh
code=1
while :; do case "$1" in -n) shift;; -E) code=$2; shift 2;; *) break;; esac; done
shift
[ -z "$BUSY" ] || exit $code
exec "$@"
`, 0o755)
	gitCalls := filepath.Join(t.TempDir(), "git-calls")
	run := func(env ...string) {
		t.Helper()
		cmd := exec.Command("bash", filepath.Join(dir, "autodeploy.sh"))
		cmd.Env = append(os.Environ(), append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "CALLS=" + gitCalls, "FAIL=", "BUSY="}, env...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	deploys := func() int {
		data, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return strings.Count(string(data), "deploy locked=1")
	}

	run("HEAD=bbbb")
	if deploys() != 1 {
		t.Fatalf("a new commit must deploy once, under the lock: %d", deploys())
	}
	run("HEAD=bbbb")
	if deploys() != 1 {
		t.Error("the deployed commit must not deploy again")
	}
	run("HEAD=cccc", "FAIL=1")
	run("HEAD=cccc", "FAIL=1")
	if deploys() != 2 {
		t.Errorf("a commit whose deploy failed must not be retried: %d deploys", deploys())
	}
	run("HEAD=dddd", "BUSY=1")
	if deploys() != 2 {
		t.Error("a deploy in progress must be left alone")
	}
	run("HEAD=dddd")
	if deploys() != 3 {
		t.Error("the next push after a failure must deploy")
	}
	if _, err := os.Stat(filepath.Join(dir, "autodeploy.failed")); err == nil {
		t.Error("a successful deploy must clear the failed commit")
	}
	log, _ := os.ReadFile(filepath.Join(dir, "autodeploy.log"))
	if !strings.Contains(string(log), "main@dddd; deploying") || !strings.Contains(string(log), "the deploy failed (exit 3)") {
		t.Errorf("log:\n%s", log)
	}

	calls, _ := os.ReadFile(gitCalls)
	b64 := base64.StdEncoding.EncodeToString([]byte("x-access-token:tok-123-secret"))
	for _, l := range strings.Split(string(calls), "\n") {
		if strings.HasPrefix(l, "ARGV") && (strings.Contains(l, "tok-123") || strings.Contains(l, b64) || strings.Contains(l, "Authorization")) {
			t.Errorf("the token is on git's command line: %s", l)
		}
	}
	if !strings.Contains(string(calls), "GIT_CONFIG_KEY_0="+runtimes.GitHubHeaderKey) || !strings.Contains(string(calls), "GIT_CONFIG_VALUE_0=Authorization: Basic "+b64) {
		t.Errorf("the token must reach git through its environment, for github.com only:\n%s", calls)
	}

	// Once its cron file is gone (remove, or --skip deploy-on-push), a check already running
	// doesn't deploy, even when a branch moved.
	if err := os.Remove(cronFile); err != nil {
		t.Fatal(err)
	}
	run("HEAD=eeee")
	if deploys() != 3 {
		t.Error("a check that outlived its cron file deployed")
	}

	// The log can't grow forever.
	write(filepath.Join(dir, "autodeploy.log"), strings.Repeat("x", 2<<20), 0o644)
	run("HEAD=dddd")
	if fi, _ := os.Stat(filepath.Join(dir, "autodeploy.log")); fi.Size() > 1<<20 {
		t.Errorf("the log wasn't cut: %d bytes", fi.Size())
	}
}

// deploy.sh records its commits and installs the cron file; with --skip deploy-on-push there's no
// poller and deploy.sh removes the cron file an earlier apply installed.
func TestAutodeployFiles(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	d := file(t, b, "deploy.sh")
	for _, want := range []string{
		`"$(git -C src/web rev-parse HEAD)" 'https://github.com/acme/shop.git' 'main'`,
		"} > release/commits",
		"$SUDO install -m 644 autodeploy.cron /etc/cron.d/paasout-$APP--autodeploy",
		`exec flock deploy.lock "$PWD/deploy.sh"`,
	} {
		if !strings.Contains(d, want) {
			t.Errorf("deploy.sh lacks %q", want)
		}
	}
	if c := file(t, b, "autodeploy.cron"); !strings.Contains(c, "* * * * * root /opt/paasout/apps/"+b.App+"/autodeploy.sh") {
		t.Errorf("cron:\n%s", c)
	}
	if AutodeployCronFile("acme") != "/etc/cron.d/paasout-acme--autodeploy" || b.AutoDeploy != "Redeploy on push to main, checked every minute" {
		t.Errorf("%q", b.AutoDeploy)
	}

	p := filepath.Join("..", "..", "..", "testdata", "digitalocean", "laravel-multi.yaml")
	data, _ := os.ReadFile(p)
	app, err := digitalocean.ParseSpec(data, p)
	if err != nil {
		t.Fatal(err)
	}
	skipped, err := Runtime{}.Generate(app, runtimes.Options{Skip: []string{runtimes.FeatureDeployOnPush}})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range skipped.Files {
		if strings.HasPrefix(f.Path, "autodeploy") {
			t.Errorf("--skip deploy-on-push still writes %s", f.Path)
		}
	}
	if skipped.AutoDeploy != "" || !strings.Contains(file(t, skipped, "deploy.sh"), "$SUDO rm -f /etc/cron.d/paasout-$APP--autodeploy") {
		t.Error("--skip deploy-on-push must remove the cron file")
	}
}
