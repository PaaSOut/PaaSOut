// Package ssh reaches servers with the system's own ssh client, so the user's keys, agent and
// ~/.ssh/config apply and PaaSOut never handles a private key. Commands run as root, or through
// passwordless sudo for another user.
package ssh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/runtimes"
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

// connectRetryWait is the first pause before trying a refused connection again; it doubles.
var connectRetryWait = 2 * time.Second

// notConnected says ssh failed before the remote command started (refused, reset or timed out
// while connecting, e.g. while sshd restarts after an unattended openssh upgrade on a fresh
// server). Such a call is safe to repeat, even a write. A connection lost after the command
// started ("Connection to ... closed by remote host") is not.
func notConnected(err error, stderr string) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 255 {
		return false
	}
	for _, s := range []string{"Connection refused", "Connection reset by peer", "Connection timed out", "Operation timed out",
		"kex_exchange_identification", "No route to host", "Network is unreachable", "port 22: Connection closed"} {
		if strings.Contains(stderr, s) {
			return true
		}
	}
	return strings.Contains(stderr, "Connection closed by") && strings.Contains(stderr, " port ")
}

// ssh runs one ssh call, trying again (up to 4 times, waits doubling) while the connection
// can't be made. stdin is rebuilt for each try.
func (s Server) ssh(ctx context.Context, remote string, stdin func() io.Reader, stdout, stderr io.Writer) error {
	wait := connectRetryWait
	for try := 0; ; try++ {
		var errb bytes.Buffer
		cmd := exec.CommandContext(ctx, "ssh", append(baseArgs(s.Target), remote)...)
		cmd.Stdin = stdin()
		cmd.Stdout = stdout
		cmd.Stderr = io.MultiWriter(stderr, &errb)
		err := cmd.Run()
		if err == nil {
			return nil
		}
		msg := strings.TrimSpace(errb.String())
		if try >= 4 || !notConnected(err, msg) {
			return &Error{Target: s.Target, Err: err, Stderr: msg}
		}
		select {
		case <-ctx.Done():
			return &Error{Target: s.Target, Err: ctx.Err(), Stderr: msg}
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// Run runs a bash script on the server, streaming combined output to out.
func (s Server) Run(ctx context.Context, script string, out io.Writer) error {
	return s.ssh(ctx, asRoot, func() io.Reader { return strings.NewReader(script) }, out, out)
}

// Output runs a script and returns its stdout (stderr is returned in the error).
func (s Server) Output(ctx context.Context, script string) (string, error) {
	var stdout bytes.Buffer
	err := s.ssh(ctx, asRoot, func() io.Reader { return strings.NewReader(script) }, &stdout, io.Discard)
	return stdout.String(), err
}

// Upload writes content to path on the server with the given mode.
func (s Server) Upload(ctx context.Context, path string, content []byte, mode uint32) error {
	dir := path[:strings.LastIndex(path, "/")]
	// The file content travels on stdin after the script, separated by a marker line.
	script := fmt.Sprintf("set -e\nmkdir -p %q\numask 077\nhead -c %d > %q.paasout-tmp\nchmod %o %q.paasout-tmp\nmv %q.paasout-tmp %q\n",
		dir, len(content), path, mode, path, path, path)
	return s.ssh(ctx, asRootWithPayload(script), func() io.Reader { return bytes.NewReader(content) }, io.Discard, io.Discard)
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

func (e *Error) Unwrap() error { return e.Err }

// Transient says the connection itself failed (ssh exits 255: dropped, refused or timed out),
// as opposed to the remote command failing. A read can safely be tried again; a write can't.
func (e *Error) Transient() bool {
	var ee *exec.ExitError
	return errors.As(e.Err, &ee) && ee.ExitCode() == 255
}

// Hint suggests a fix.
func (e *Error) Hint() string {
	s := strings.ToLower(e.Stderr)
	switch {
	case strings.Contains(s, "permission denied"):
		return "the server refused your SSH key. Check that `ssh " + e.Target + " true` works without a password (ssh-add your key, or use the right user), then try again."
	case strings.Contains(s, "sudo"):
		return "the SSH user needs passwordless sudo, or connect as root."
	case strings.Contains(s, "could not resolve") || strings.Contains(s, "timed out") || strings.Contains(s, "refused"):
		return "the server isn't reachable on port 22: check the address, and that its firewall lets SSH in from this machine, then try again."
	}
	return "run `ssh " + e.Target + " true` to see what's wrong."
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// Facts is what a read-only probe learns about a server.
type Facts = runtimes.Facts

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
[ -f /opt/paasout/edge/compose.yml ] && echo "MARK_edge=1"
[ -d /data/coolify/source ] && echo "MARK_coolify=1"
[ -d /etc/dokploy ] && echo "MARK_dokploy=1"
command -v dokku >/dev/null && echo "MARK_dokku=1"
docker ps --format '{{.Names}}' 2>/dev/null | head -100 | sed 's/^/CONTAINER=/'
docker ps --format '{{.Names}}' 2>/dev/null | grep -qx kamal-proxy && echo "MARK_kamal-proxy=1"
p80=$(ss -ltnpH 'sport = :80' 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1)
p443=$(ss -ltnpH 'sport = :443' 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1)
echo "P80=$p80"; echo "P443=$p443"
echo "IP=$(curl -fsS4 --max-time 5 https://ifconfig.me 2>/dev/null || hostname -I 2>/dev/null | awk '{print $1}')"
if command -v apt-config >/dev/null; then u=0; dpkg-query -W -f='${Status}' unattended-upgrades 2>/dev/null | grep -q 'ok installed' && apt-config dump 2>/dev/null | grep -q '^APT::Periodic::Unattended-Upgrade "1"' && u=1; echo "AUTOUPDATES=$u"; fi
echo "SSHPASSWORD=$($(command -v sshd || echo /usr/sbin/sshd) -T 2>/dev/null | awk '$1 == "passwordauthentication" {print $2}')"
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
	f := &Facts{Tools: map[string]bool{}, Markers: map[string]bool{}}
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
		case strings.HasPrefix(k, "MARK_"):
			f.Markers[strings.TrimPrefix(k, "MARK_")] = true
		case k == "CONTAINER":
			f.Containers = append(f.Containers, v)
		case k == "P80":
			f.Port80 = v
		case k == "P443":
			f.Port443 = v
		case k == "IP":
			f.PublicIP = v
		case k == "AUTOUPDATES" && v != "":
			on := v == "1"
			f.AutoSecurityUpdates = &on
		case k == "SSHPASSWORD" && (v == "yes" || v == "no"):
			on := v == "yes"
			f.PasswordSSH = &on
		case k == "MANIFEST":
			var m runtimes.Manifest
			if json.Unmarshal([]byte(v), &m) == nil {
				f.Apps = append(f.Apps, m)
			}
		}
	}
	return f
}

// SecurityFindings says whether an existing server installs security updates on its own and
// whether its SSH accepts passwords, with the commands to fix each. PaaSOut never changes either
// on a server it didn't create (it sets both up on the ones it creates).
func SecurityFindings(f *Facts) []gotchas.Finding {
	var out []gotchas.Finding
	if f == nil {
		return nil
	}
	if f.AutoSecurityUpdates != nil && !*f.AutoSecurityUpdates {
		out = append(out, gotchas.Finding{Rule: "security-updates-off", Severity: gotchas.Info, Title: "The server doesn't install security updates on its own",
			Detail: "unattended-upgrades isn't installed or isn't turned on. PaaSOut doesn't change it on a server it didn't create.",
			Fix: `To turn it on (security updates only, no automatic reboots): sudo apt-get install -y unattended-upgrades && ` +
				`printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' | sudo tee /etc/apt/apt.conf.d/20auto-upgrades`})
	}
	if f.PasswordSSH != nil && *f.PasswordSSH {
		out = append(out, gotchas.Finding{Rule: "ssh-password-login", Severity: gotchas.Warning, Title: "SSH accepts password logins",
			Detail: "Bots try passwords on every public server; key-only login stops that. PaaSOut doesn't change it on a server it didn't create.",
			Fix: `First check you can log in with your key, then: printf 'PasswordAuthentication no\nKbdInteractiveAuthentication no\n' | sudo tee /etc/ssh/sshd_config.d/00-paasout.conf && ` +
				`sudo sshd -t && (sudo systemctl reload ssh || sudo systemctl reload sshd)`})
	}
	return out
}
