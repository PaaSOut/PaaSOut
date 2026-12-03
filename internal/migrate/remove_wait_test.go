package migrate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The wait for a deploy in progress, run by bash with stub flock and sleep: it returns once
// deploy.lock is free, and says PAASOUT_DEPLOY_BUSY when a deploy holds it past the wait.
func TestWaitForDeploy(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	defer func(w int) { deployWait = w }(deployWait)
	deployWait = 20
	dir, bin := t.TempDir(), t.TempDir()
	// flock -n 9 fails while the counter file says the lock is held for that many more tries.
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "flock"), "#!/bin/sh\nn=$(cat \"$HELD\")\n[ \"$n\" -gt 0 ] || exit 0\necho $((n - 1)) > \"$HELD\"\nexit 1\n")
	write(filepath.Join(bin, "sleep"), "#!/bin/sh\necho slept >> \"$HELD.sleeps\"\n")
	run := func(held int) (string, int) {
		t.Helper()
		counter := filepath.Join(t.TempDir(), "held")
		write(counter, fmt.Sprint(held))
		cmd := exec.Command("bash", "-c", waitForDeploy(dir))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "HELD="+counter)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		sleeps, _ := os.ReadFile(counter + ".sleeps")
		return string(out), strings.Count(string(sleeps), "slept")
	}
	if out, sleeps := run(0); out != "" || sleeps != 0 {
		t.Errorf("free lock: %q, %d sleeps", out, sleeps)
	}
	if out, sleeps := run(3); out != "" || sleeps != 3 {
		t.Errorf("a deploy that ends: %q, %d sleeps", out, sleeps)
	}
	if out, sleeps := run(deployWait + 5); !strings.Contains(out, "PAASOUT_DEPLOY_BUSY") || sleeps != deployWait {
		t.Errorf("a deploy past the wait: %q, %d sleeps", out, sleeps)
	}
	if _, err := os.Stat(filepath.Join(dir, "deploy.lock")); err != nil {
		t.Errorf("the lock file is deploy.sh's, in the app's directory: %v", err)
	}
}
