package migrate

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/providers/digitalocean"
	"github.com/hillelcoren/paasout/internal/providers/ssh"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/state"
)

// Outcome is what apply did.
type Outcome struct {
	App        string   `json:"app"`
	Server     string   `json:"server"`
	Host       string   `json:"host"`
	Address    string   `json:"address"`
	PreviewURL string   `json:"preview_url"`
	Domains    []string `json:"domains,omitempty"`
	AppDir     string   `json:"app_dir"`
	// LogTail is the last lines of the deploy output (redacted).
	LogTail []string `json:"log_tail,omitempty"`
}

// Verify recomputes the plan from its inputs and checks it still matches.
func Verify(ctx context.Context, p *Plan, progress func(string)) (*Built, error) {
	built, err := BuildPlan(ctx, p.Inputs, progress)
	if err != nil {
		return nil, err
	}
	if built.Plan.PlanID != p.PlanID {
		return nil, commands.Errorf("PLAN_STALE", commands.ExitStalePlan,
			"something changed since the plan was made (the source, the env file's keys, or the server); review a fresh plan",
			"plan %s is out of date: it now computes as %s", p.PlanID, built.Plan.PlanID)
	}
	return built, nil
}

// server hook (overridable in tests).
var connect = func(host string) interface {
	runtimes.Server
	Output(ctx context.Context, script string) (string, error)
	WaitReachable(ctx context.Context, every time.Duration) error
} {
	return ssh.Server{Target: host}
}

// Apply executes a verified plan.
func Apply(ctx context.Context, e *commands.Env, built *Built) (*Outcome, error) {
	p := built.Plan
	if p.Blockers > 0 {
		return nil, commands.Errorf("BLOCKED", commands.ExitBlocked, "resolve the blockers listed in the plan, then plan again", "the plan has %d blocker(s)", p.Blockers)
	}
	values := map[string]string{}
	if p.Inputs.EnvFile != "" {
		var err error
		if values, err = secrets.ReadEnvFile(p.Inputs.EnvFile); err != nil {
			return nil, err
		}
	}
	var missing []string
	for _, k := range p.SecretKeys {
		if _, ok := values[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, commands.Errorf("MISSING_SECRETS", commands.ExitBlocked,
			"add them to an env file and plan again with --env-file (values are never shown); `paasout export` writes secrets.env.example with every key",
			"%d secret value(s) missing: %s", len(missing), strings.Join(missing, ", "))
	}
	for _, v := range values {
		e.Redactor.Add(v)
	}

	t := p.Target
	if t.New {
		host, addr, err := createServer(ctx, e, p)
		if err != nil {
			return nil, err
		}
		t.Host, t.Address = host, addr
	}
	srv := connect(t.Host)
	if !t.New {
		if err := state.SaveServer(mergeServer(t)); err != nil {
			return nil, err
		}
	}
	for _, a := range p.Actions {
		if a.ID == "install-docker" || a.ID == "install-tools" {
			e.Progress(a.ID, "installing Docker and tools")
			if err := run(ctx, e, srv, a.ID, installScript); err != nil {
				return nil, err
			}
		}
	}

	e.Progress("edge", "setting up the shared edge (Caddy)")
	for _, f := range compose.EdgeFiles() {
		if err := srv.Upload(ctx, compose.Root+"/edge/"+f.Path, f.Content, f.Mode); err != nil {
			return nil, err
		}
	}
	b := built.Bundle
	e.Progress("upload", "uploading %d files to %s", len(b.Files), b.Dir)
	for _, f := range b.Files {
		if err := srv.Upload(ctx, b.Dir+"/"+f.Path, f.Content, f.Mode); err != nil {
			return nil, err
		}
	}
	appEnv, ownEnv := map[string]string{}, map[string]string{}
	for _, k := range p.SecretKeys {
		appEnv[k] = values[k]
	}
	for k, v := range values {
		if strings.HasPrefix(k, "PAASOUT_") {
			ownEnv[k] = v
		}
	}
	if t.Address != "" {
		ownEnv["PAASOUT_SERVER_IP"] = t.Address
	}
	for name, m := range map[string]map[string]string{"secrets.env": appEnv, "paasout.env": ownEnv} {
		content, err := secrets.FormatEnvFile(m)
		if err != nil {
			return nil, commands.Errorf("SECRET_FORMAT", commands.ExitUsage, "", "%v", err)
		}
		if err := srv.Upload(ctx, b.Dir+"/"+name, []byte(content), 0o600); err != nil {
			return nil, err
		}
	}

	e.Progress("deploy", "building and starting %s (this takes a few minutes the first time)", p.App)
	tail := &tailWriter{max: 40, emit: func(l string) { e.Output("deploy", l) }}
	if err := srv.Run(ctx, b.Dir+"/deploy.sh\n", tail); err != nil {
		ce := commands.Errorf("DEPLOY_FAILED", commands.ExitRemote,
			"read the log tail; fix and run `paasout apply` again (it's safe to repeat), or run "+b.Dir+"/deploy.sh on the server",
			"the deploy failed on %s: %v\n%s", t.Server, err, strings.Join(tail.lines(e.Redactor), "\n"))
		return nil, ce
	}
	_ = state.AddApp(t.Server, p.App)
	out := &Outcome{App: p.App, Server: t.Server, Host: t.Host, Address: t.Address, AppDir: b.Dir,
		Domains: b.Manifest.Domains, LogTail: tail.lines(e.Redactor)}
	if t.Address != "" {
		out.PreviewURL = "https://" + p.App + "." + t.Address + ".sslip.io"
	}
	return out, nil
}

func mergeServer(t Target) state.Server {
	s := state.Server{Name: t.Server, Host: t.Host, Address: t.Address, Provider: t.Provider, Region: t.Region, Size: t.Size, MemoryMB: t.MemoryMB}
	if old, _ := state.FindServer(t.Server); old != nil {
		s.ID, s.CreatedBy, s.AddedAt, s.Apps = old.ID, old.CreatedBy, old.AddedAt, old.Apps
		if s.Provider == "ssh" && old.Provider != "" {
			s.Provider = old.Provider
		}
	}
	return s
}

func createServer(ctx context.Context, e *commands.Env, p *Plan) (host, addr string, err error) {
	t := p.Target
	c, err := doClient()
	if err != nil {
		return "", "", err
	}
	_, pub, err := digitalocean.LocalPublicKey(p.Inputs.SSHKey)
	if err != nil {
		return "", "", err
	}
	e.Progress("ssh-key", "checking your SSH key on DigitalOcean")
	hn, _ := os.Hostname()
	keyID, err := c.EnsureKey(ctx, "paasout-"+hn, pub)
	if err != nil {
		return "", "", err
	}
	d, err := c.FindDroplet(ctx, t.Server)
	if err != nil {
		return "", "", err
	}
	if d != nil {
		e.Progress("create-server", "reusing droplet %s (%d)", d.Name, d.ID)
	} else {
		e.Progress("create-server", "creating droplet %s (%s, %s)", t.Server, t.Size, t.Region)
		d, err = c.CreateDroplet(ctx, digitalocean.CreateRequest{
			Name: t.Server, Region: t.Region, Size: t.Size, Image: "ubuntu-24-04-x64",
			SSHKeys: []int{keyID}, UserData: digitalocean.CloudInit, Tags: []string{"paasout"}, Monitoring: true, VPCUUID: t.VPC,
		})
		if err != nil {
			return "", "", err
		}
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	d, err = c.WaitActive(wctx, d.ID, 5*time.Second)
	if err != nil {
		return "", "", err
	}
	addr = d.PublicIP()
	host = "root@" + addr
	if err := state.SaveServer(state.Server{Name: t.Server, Host: host, Address: addr, Provider: "digitalocean",
		ID: fmt.Sprint(d.ID), Region: t.Region, Size: t.Size, MemoryMB: t.MemoryMB, CreatedBy: "paasout"}); err != nil {
		return "", "", err
	}
	e.Progress("create-server", "droplet is up at %s; waiting for ssh and first-boot setup", addr)
	srv := connect(host)
	sctx, cancel2 := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel2()
	if err := srv.WaitReachable(sctx, 5*time.Second); err != nil {
		return "", "", err
	}
	if err := run(ctx, e, srv, "create-server", "cloud-init status --wait >/dev/null 2>&1 || true\ndocker version --format 'Docker {{.Server.Version}} ready'\n"); err != nil {
		return "", "", err
	}
	return host, addr, nil
}

const installScript = `set -e
export DEBIAN_FRONTEND=noninteractive
if command -v apt-get >/dev/null; then apt-get update -qq && apt-get install -y -qq git curl openssl >/dev/null; fi
command -v docker >/dev/null || curl -fsSL https://get.docker.com | sh
docker compose version >/dev/null
mkdir -p /opt/paasout/apps /opt/paasout/edge
docker network inspect paasout >/dev/null 2>&1 || docker network create paasout >/dev/null
echo "Docker $(docker version --format '{{.Server.Version}}') ready"
`

func run(ctx context.Context, e *commands.Env, srv runtimes.Server, step, script string) error {
	tail := &tailWriter{max: 30, emit: func(l string) { e.Output(step, l) }}
	if err := srv.Run(ctx, script, tail); err != nil {
		return commands.Errorf("REMOTE_FAILED", commands.ExitRemote, "", "%s failed on %s: %v\n%s", step, srv.Host(), err, strings.Join(tail.lines(e.Redactor), "\n"))
	}
	return nil
}

// tailWriter splits output into lines, emits each, and keeps the last few.
type tailWriter struct {
	mu   sync.Mutex
	max  int
	buf  []byte
	tail []string
	emit func(string)
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.push(strings.TrimRight(string(w.buf[:i]), "\r"))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *tailWriter) push(line string) {
	w.tail = append(w.tail, line)
	if len(w.tail) > w.max {
		w.tail = w.tail[1:]
	}
	if w.emit != nil {
		w.emit(line)
	}
}

func (w *tailWriter) lines(r *secrets.Redactor) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.push(string(w.buf))
		w.buf = nil
	}
	out := make([]string, len(w.tail))
	for i, l := range w.tail {
		out[i] = r.Redact(l)
	}
	return out
}

var _ io.Writer = (*tailWriter)(nil)
