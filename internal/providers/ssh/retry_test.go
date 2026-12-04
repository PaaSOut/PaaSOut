package ssh

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeSSH puts an "ssh" on PATH that fails the first `fails` connections with stderr msg and
// exit 255, then runs the script it's given on stdin locally.
func fakeSSH(t *testing.T, fails int, msg string) (count func() int) {
	t.Helper()
	dir := t.TempDir()
	n := filepath.Join(dir, "n")
	script := "#!/bin/sh\nc=$(cat " + n + " 2>/dev/null || echo 0); c=$((c+1)); echo $c > " + n + "\n" +
		"if [ $c -le " + strconv.Itoa(fails) + " ]; then echo '" + msg + "' >&2; exit 255; fi\nexec bash -s\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := connectRetryWait
	connectRetryWait = time.Millisecond
	t.Cleanup(func() { connectRetryWait = old })
	return func() int {
		b, _ := os.ReadFile(n)
		c, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return c
	}
}

// A connection refused while sshd restarts (e.g. an unattended openssh upgrade on a fresh server)
// is tried again: the command never started, so even a write is safe to repeat.
func TestRunRetriesRefusedConnection(t *testing.T) {
	count := fakeSSH(t, 2, "ssh: connect to host 203.0.113.7 port 22: Connection refused")
	var out bytes.Buffer
	if err := (Server{Target: "root@203.0.113.7"}).Run(context.Background(), "echo hello", &out); err != nil {
		t.Fatalf("%v (output %q)", err, out.String())
	}
	if !strings.Contains(out.String(), "hello") || count() != 3 {
		t.Errorf("out=%q calls=%d", out.String(), count())
	}
	if _, err := (Server{Target: "root@203.0.113.7"}).Output(context.Background(), "echo hi"); err != nil {
		t.Fatal(err)
	}
}

// A connection that drops mid-command is NOT repeated (the command may have run), and the error
// says what ssh said.
func TestRunDoesNotRepeatDroppedCommand(t *testing.T) {
	count := fakeSSH(t, 1, "Connection to 203.0.113.7 closed by remote host.")
	var out bytes.Buffer
	err := (Server{Target: "root@203.0.113.7"}).Run(context.Background(), "echo hello", &out)
	if err == nil || count() != 1 || !strings.Contains(err.Error(), "closed by remote host") {
		t.Fatalf("err=%v calls=%d", err, count())
	}
}
