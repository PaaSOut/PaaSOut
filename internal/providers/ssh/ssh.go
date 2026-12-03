// Package ssh reaches servers with the system's own ssh client, so the user's keys, agent and
// ~/.ssh/config apply and PaaSOut never handles a private key. Commands run as root, or through
// passwordless sudo for another user.
package ssh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Server is a host reachable over ssh.
type Server struct {
	Target string // user@host, or a ~/.ssh/config alias
}

var _ runtimes.Server = Server{}

func (s Server) Host() string { return s.Target }

// baseArgs are the ssh flags for every call. PAASOUT_SSH_OPTIONS adds flags before the target
// (e.g. "-p 2222 -i ~/.ssh/deploy_key"), for non-standard ports, CI keys and tests.
func baseArgs(target string) []string {
	args := strings.Fields(os.Getenv("PAASOUT_SSH_OPTIONS"))
	return append(args, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=30", target)
}

// asRoot runs the stdin script as root: directly when the user is root, else with sudo -n.
const asRoot = `if [ "$(id -u)" = 0 ]; then exec bash -s; else exec sudo -n bash -s; fi`

// Run runs a bash script on the server, streaming combined output to out.
func (s Server) Run(ctx context.Context, script string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, "ssh", append(baseArgs(s.Target), asRoot)...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		return &Error{Target: s.Target, Err: err}
	}
	return nil
}

// Output runs a script and returns its stdout (stderr is returned in the error).
func (s Server) Output(ctx context.Context, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "ssh", append(baseArgs(s.Target), asRoot)...)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &Error{Target: s.Target, Err: err, Stderr: strings.TrimSpace(stderr.String())}
	}
	return stdout.String(), nil
}

// Upload writes content to path on the server with the given mode.
func (s Server) Upload(ctx context.Context, path string, content []byte, mode uint32) error {
	dir := path[:strings.LastIndex(path, "/")]
	// The file content travels on stdin after the script, separated by a marker line.
	script := fmt.Sprintf("set -e\nmkdir -p %q\numask 077\nhead -c %d > %q.paasout-tmp\nchmod %o %q.paasout-tmp\nmv %q.paasout-tmp %q\n",
		dir, len(content), path, mode, path, path, path)
	cmd := exec.CommandContext(ctx, "ssh", append(baseArgs(s.Target), asRootWithPayload(script))...)
	cmd.Stdin = bytes.NewReader(content)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return &Error{Target: s.Target, Err: err, Stderr: strings.TrimSpace(stderr.String())}
	}
	return nil
}

// asRootWithPayload passes a script as an argument so stdin is free for file content.
func asRootWithPayload(script string) string {
	q := "'" + strings.ReplaceAll(script, "'", `'\''`) + "'"
	return `if [ "$(id -u)" = 0 ]; then bash -c ` + q + `; else sudo -n bash -c ` + q + `; fi`
}

// WaitReachable retries until ssh connects or the context ends.
func (s Server) WaitReachable(ctx context.Context, every time.Duration) error {
	for {
		if _, err := s.Output(ctx, "true"); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not accept ssh in time", s.Target)
		case <-time.After(every):
		}
	}
}

// Error is an ssh failure, with a hint for the common causes.
type Error struct {
	Target string
	Err    error
	Stderr string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("ssh %s: %v", e.Target, e.Err)
	if e.Stderr != "" {
		msg += ": " + lastLine(e.Stderr)
	}
	return msg
}

// Hint suggests a fix.
func (e *Error) Hint() string {
	s := strings.ToLower(e.Stderr)
	switch {
	case strings.Contains(s, "permission denied"):
		return "ssh refused the key. Check `ssh " + e.Target + " true` works without a password (ssh-add your key, or use the right user)."
	case strings.Contains(s, "sudo"):
		return "the ssh user needs passwordless sudo (or connect as root)."
	case strings.Contains(s, "could not resolve") || strings.Contains(s, "timed out") || strings.Contains(s, "refused"):
		return "the server isn't reachable on port 22; check the address and firewall."
	}
	return "run `ssh " + e.Target + " true` to see what's wrong."
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// Facts is what a read-only probe learns about a server.
type Facts struct {
	OS           string              `json:"os"`
	Arch         string              `json:"arch"`
	MemoryMB     int                 `json:"memory_mb"`
	MemoryFreeMB int                 `json:"memory_available_mb"`
	DiskFreeGB   int                 `json:"disk_free_gb"`
	Docker       string              `json:"docker,omitempty"` // version, "" if missing
	Compose      string              `json:"compose,omitempty"`
	Tools        map[string]bool     `json:"tools"` // git, curl, openssl
	Edge         bool                `json:"paasout_edge"`
	Port80       string              `json:"port_80,omitempty"` // the process listening, if any
	Port443      string              `json:"port_443,omitempty"`
	Apps         []runtimes.Manifest `json:"apps,omitempty"` // apps PaaSOut already deployed here
	PublicIP     string              `json:"public_ip,omitempty"`
}

// probeScript only reads. Its output is KEY=VALUE lines plus one MANIFEST= line per app.
const probeScript = `
echo "OS=$(. /etc/os-release 2>/dev/null && echo "$PRETTY_NAME")"
echo "ARCH=$(uname -m)"
echo "MEM=$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)"
echo "MEMFREE=$(awk '/MemAvailable/ {print int($2/1024)}' /proc/meminfo)"
echo "DISK=$(df -BG --output=avail / 2>/dev/null | tail -1 | tr -dc 0-9)"
echo "DOCKER=$(docker version --format '{{.Server.Version}}' 2>/dev/null)"
echo "COMPOSE=$(docker compose version --short 2>/dev/null)"
for t in git curl openssl; do command -v $t >/dev/null && echo "TOOL_$t=1"; done
[ -f /opt/paasout/edge/compose.yml ] && echo "EDGE=1"
p80=$(ss -ltnpH 'sport = :80' 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1)
p443=$(ss -ltnpH 'sport = :443' 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1)
echo "P80=$p80"; echo "P443=$p443"
echo "IP=$(curl -fsS4 --max-time 5 https://ifconfig.me 2>/dev/null || hostname -I 2>/dev/null | awk '{print $1}')"
for f in /opt/paasout/apps/*/paasout.json; do [ -f "$f" ] && echo "MANIFEST=$(tr -d '\n' < "$f")"; done
true
`

// Probe inspects a server without changing anything.
func (s Server) Probe(ctx context.Context) (*Facts, error) {
	out, err := s.Output(ctx, probeScript)
	if err != nil {
		return nil, err
	}
	return ParseProbe(out), nil
}

// ParseProbe parses probeScript's output.
func ParseProbe(out string) *Facts {
	f := &Facts{Tools: map[string]bool{}}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch {
		case k == "OS":
			f.OS = v
		case k == "ARCH":
			f.Arch = v
		case k == "MEM":
			f.MemoryMB, _ = strconv.Atoi(v)
		case k == "MEMFREE":
			f.MemoryFreeMB, _ = strconv.Atoi(v)
		case k == "DISK":
			f.DiskFreeGB, _ = strconv.Atoi(v)
		case k == "DOCKER":
			f.Docker = v
		case k == "COMPOSE":
			f.Compose = v
		case strings.HasPrefix(k, "TOOL_"):
			f.Tools[strings.TrimPrefix(k, "TOOL_")] = true
		case k == "EDGE":
			f.Edge = true
		case k == "P80":
			f.Port80 = v
		case k == "P443":
			f.Port443 = v
		case k == "IP":
			f.PublicIP = v
		case k == "MANIFEST":
			var m runtimes.Manifest
			if json.Unmarshal([]byte(v), &m) == nil {
				f.Apps = append(f.Apps, m)
			}
		}
	}
	return f
}
