//go:build unix

package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain runs the real main when the test binary is started as paasout by a test below.
func TestMain(m *testing.M) {
	if os.Getenv("PAASOUT_TEST_RUN_MAIN") == "1" {
		os.Args = append([]string{"paasout"}, strings.Fields(os.Getenv("PAASOUT_TEST_ARGS"))...)
		main()
		return
	}
	os.Exit(m.Run())
}

// `paasout ui --demo` keeps its example files in a temporary folder: stopping it with SIGTERM
// (kill, a service manager) or SIGHUP (the terminal closing) removes the folder, as Ctrl-C does.
func TestUIDemoCleansUpOnSignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			tmp := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), "PAASOUT_TEST_RUN_MAIN=1", "PAASOUT_TEST_ARGS=ui --demo --no-open",
				"TMPDIR="+tmp, "PAASOUT_HOME="+filepath.Join(tmp, "home"))
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			started := make(chan bool, 1)
			go func() {
				sc := bufio.NewScanner(stderr)
				for sc.Scan() {
					if strings.HasPrefix(sc.Text(), "PaaSOut UI:") {
						started <- true
					}
				}
			}()
			select {
			case <-started:
			case <-time.After(20 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatal("the UI didn't start")
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "paasout-ui-demo-*")); len(left) != 1 {
				t.Fatalf("want the demo's folder while it runs: %v", left)
			}
			_ = cmd.Process.Signal(sig)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatal("the UI didn't stop")
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "paasout-ui-demo-*")); len(left) != 0 {
				t.Errorf("%s left the demo's folder behind: %v", sig, left)
			}
		})
	}
}
