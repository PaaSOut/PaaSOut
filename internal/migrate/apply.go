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

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/datamove"
	"github.com/paasout/paasout/internal/dbenv"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/providers"
	"github.com/paasout/paasout/internal/providers/ssh"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/secrets"
	"github.com/paasout/paasout/internal/sources"
	"github.com/paasout/paasout/internal/state"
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
	// Data are the database copies made (a test copy at apply, the final one at cutover).
	Data []*datamove.Result `json:"data,omitempty"`
}

// Verify recomputes the plan from its inputs and checks it still matches.
func Verify(ctx context.Context, p *Plan, progress func(string)) (*Built, error) {
	if createdBy(p) {
		// An earlier apply of this very plan created the server, then failed. Recompute the plan
		// as the new-server plan it was (apply then reuses the server): it must still match.
		if built, err := buildPlan(ctx, p.Inputs, progress, true); err == nil && built.Plan.PlanID == p.PlanID {
			return built, nil
		}
	}
	built, err := BuildPlan(ctx, p.Inputs, progress)
	if err != nil {
		return nil, err
	}
	if built.Plan.PlanID != p.PlanID {
		return nil, commands.Errorf("PLAN_STALE", commands.ExitStalePlan,
			"something changed since the plan was made (the source, the env file's keys, PaaSOut or runtime settings, or the server). Run the same `paasout plan` command again, review the new plan, and approve that one",
			"plan %s is out of date: the same inputs now make plan %s", p.PlanID, built.Plan.PlanID)
	}
	return built, nil
}

// createdBy reports whether the plan's new server is in the inventory because this plan's own
// apply created it: same name, created by PaaSOut for this plan id, the provider, region and
// size the plan asked for, and no app but this one on it.
func createdBy(p *Plan) bool {
	if !p.Target.New || !p.Inputs.New || p.PlanID == "" {
		return false
	}
	s, err := state.FindServer(p.Target.Server)
	if err != nil || s == nil || s.CreatedBy != "paasout" || s.PlanID != p.PlanID {
		return false
	}
	if s.Provider != p.Target.Provider || !sameRegion(p.Target.Region, s.Region) || s.Size != p.Target.Size {
		return false
	}
	for _, a := range s.Apps {
		if a != p.App {
			return false
		}
	}
	return true
}

// sameRegion reports whether a provider's region for a server is the planned one: the same,
// or an availability zone of it (Lightsail reports us-east-1a for us-east-1).
func sameRegion(planned, actual string) bool {
	if planned == actual {
		return true
	}
	n := len(planned)
	return n > 0 && len(actual) == n+1 && strings.HasPrefix(actual, planned) && actual[n] >= 'a' && actual[n] <= 'z'
}

// server hook (overridable in tests).
var connect = func(host string) interface {
	runtimes.Server
	Output(ctx context.Context, script string) (string, error)
	WaitReachable(ctx context.Context, every time.Duration) error
} {
	return ssh.Server{Target: host}
}

// Apply executes a verified plan: create or prepare the server, then hand over to the runtime.
func Apply(ctx context.Context, e *commands.Env, built *Built) (*Outcome, error) {
	p := built.Plan
	if p.Blockers > 0 {
		return nil, commands.Errorf("BLOCKED", commands.ExitBlocked, "fix each blocker as the plan says, then plan again", "the plan has %s, so nothing was changed", countOf(p.Blockers, "blocker"))
	}
	values := map[string]string{}
	if len(p.FromSource) > 0 {
		e.Progress("secrets", "reading %s from the source", countOf(len(p.FromSource), "secret value"))
		fromSource, err := readSourceSecrets(ctx, built)
		if err != nil {
			return nil, err
		}
		for k, v := range fromSource {
			values[k] = v
		}
	}
	if p.Inputs.EnvFile != "" {
		fileValues, err := secrets.ReadEnvFile(p.Inputs.EnvFile)
		if err != nil {
			return nil, err
		}
		for k, v := range fileValues { // the env file wins over the source
			values[k] = v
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
			"add them to your env file, one KEY=VALUE per line, and plan again with --env-file (values are never shown); `paasout export` writes secrets.env.example with every key",
			"%s missing: %s", countOf(len(missing), "secret value"), strings.Join(missing, ", "))
	}
	for _, v := range values {
		e.Redactor.Add(v)
	}
	appEnv, settings := map[string]string{}, map[string]string{}
	for _, k := range p.SecretKeys {
		appEnv[k] = values[k]
	}
	app := map[string]bool{}
	for _, k := range p.SecretKeys {
		app[k] = true
	}
	for k, v := range values {
		if !app[k] && IsSetting(k) {
			settings[k] = v
		}
	}
	b := built.Bundle
	// Before anything is created or changed (a new server costs money): can the deploy do what
	// it will need to?
	if pf, ok := built.Runtime.(runtimes.Preflighter); ok {
		err := pf.Preflight(ctx, &runtimes.Deployment{Bundle: b, Settings: settings, AppEnv: appEnv,
			Progress: func(step, msg string) { e.Progress(step, "%s", msg) }, AddSecret: e.Redactor.Add})
		if err != nil {
			ce := commands.AsError(err)
			if ce.RetryCommand == "" && ce.Exit == commands.ExitBlocked {
				ce.RetryCommand = PlanCommand(p.Inputs)
			}
			return nil, ce
		}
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

	tail := &tailWriter{max: 40, emit: func(l string) { e.Output("deploy", l) }}
	dep := &runtimes.Deployment{
		Server: srv, Bundle: b, AppEnv: appEnv, Settings: settings, Address: t.Address,
		Progress:  func(step, msg string) { e.Progress(step, "%s", msg) },
		Output:    tail,
		AddSecret: e.Redactor.Add,
	}
	err := built.Runtime.Deploy(ctx, dep)
	if err != nil {
		if ce, ok := err.(*commands.Error); ok {
			return nil, ce
		}
		return nil, commands.Errorf("DEPLOY_FAILED", commands.ExitRemote,
			"read the log tail; fix and run `paasout apply` again (it's safe to repeat)",
			"the deploy failed on %s: %v\n%s", t.Server, err, strings.Join(tail.lines(e.Redactor), "\n"))
	}
	_ = state.AddApp(t.Server, p.App)
	out := &Outcome{App: p.App, Server: t.Server, Host: t.Host, Address: t.Address, AppDir: b.Dir,
		Domains: b.Manifest.Domains}
	if len(p.DataCopies) > 0 && state.Marked(CutoverKey(t.Server, p.App)) {
		// After cutover the server's database is the live one: never copy over it again.
		e.Progress("copy-data", "%s was cut over on %s: its live data stays as it is (not copied again)", p.App, t.Server)
	} else {
		if err := copyAll(ctx, e, srv, built, values, dep, out); err != nil {
			return nil, err
		}
	}
	if err := applyBackups(ctx, e, srv, built, dep.DBEndpoints, settings); err != nil {
		return nil, err
	}
	out.LogTail = tail.lines(e.Redactor)
	if t.Address != "" {
		out.PreviewURL = "https://" + p.App + "." + t.Address + ".sslip.io"
	}
	// An approval covers one successful apply. A failed apply keeps it, so the retry needs no
	// one; applying again after success (a redeploy) needs a person again.
	_ = state.Unapprove(p.PlanID)
	return out, nil
}

func copyAll(ctx context.Context, e *commands.Env, srv runtimes.Server, built *Built, values map[string]string, dep *runtimes.Deployment, out *Outcome) error {
	for _, c := range built.Plan.DataCopies {
		res, err := copyData(ctx, e, srv, built.App, c, values, dep.DBEndpoints)
		if err != nil {
			return err
		}
		out.Data = append(out.Data, res)
	}
	return nil
}

// copyData copies one database's data onto the server and checks it.
func copyData(ctx context.Context, e *commands.Env, srv runtimes.Server, app *model.App, c DataCopy, values map[string]string, eps map[string]runtimes.DBEndpoint) (*datamove.Result, error) {
	dst, ok := eps[c.Database]
	if !ok {
		return nil, commands.Errorf("DATA_TARGET", commands.ExitRemote, "", "the runtime didn't report where database %s is on the server", c.Database)
	}
	var keys map[string]string
	for _, d := range app.Databases {
		if d.Name == c.Database {
			keys = d.EnvKeys
		}
	}
	src, err := dbenv.SourceConn(c.Engine, keys, values)
	if err != nil {
		return nil, commands.Errorf("DATA_SOURCE", commands.ExitBlocked, "put the old database's connection values in the env file, then plan again", "%s: %v", c.Database, err)
	}
	e.Redactor.Add(src.Password)
	e.Progress("copy-data-"+c.Database, "copying %s from %s (this can take a while for big databases)", c.Database, src.Redacted())
	tail := &tailWriter{max: 20, emit: func(l string) { e.Output("copy-data-"+c.Database, l) }}
	res, err := datamove.Copy(ctx, srv, c.Database, src, dst, tail)
	if err != nil {
		return nil, commands.Errorf("DATA_COPY_FAILED", commands.ExitRemote,
			"check the old database accepts connections from the server (trusted sources, firewall or VPC), then retry with `paasout apply`. A Postgres copy is all-or-nothing; a MySQL copy that failed partway leaves the server's database partly replaced until the retry succeeds",
			"%v\n%s", err, strings.Join(tail.lines(e.Redactor), "\n"))
	}
	e.Progress("copy-data-"+c.Database, "%s", res.Text())
	return res, nil
}

// settingPrefixes mark env-file keys that configure PaaSOut or a runtime rather than the app.
var settingPrefixes = []string{"PAASOUT_", "COOLIFY_", "DOKPLOY_", "KAMAL_", "DOKKU_"}

// IsSetting reports whether an env-file key is a PaaSOut or runtime setting.
func IsSetting(k string) bool {
	for _, p := range settingPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

func readSourceSecrets(ctx context.Context, built *Built) (map[string]string, error) {
	src := sources.For(built.Plan.Inputs.Source)
	reader, ok := src.(sources.SecretReader)
	if !ok {
		return nil, commands.Errorf("SOURCE_SECRETS", commands.ExitError, "", "the source can't read secret values after all")
	}
	vals, err := reader.SecretValues(ctx, forSecrets(built.App))
	if err != nil {
		return nil, commands.Errorf("SOURCE_SECRETS", commands.ExitRemote, "check the source token is still valid, or put the values in an env file", "reading secret values from the source failed: %v", err)
	}
	return vals, nil
}

// forSecrets is a copy of the app for a SecretReader: variables the source can read are marked
// FromSource again, including those --databases move rewired (an old DATABASE_URL the copy
// still needs, though the app itself now points at the new database).
func forSecrets(app *model.App) *model.App {
	if len(app.SourceReadable) == 0 {
		return app
	}
	readable := map[string]bool{}
	for _, k := range app.SourceReadable {
		readable[k] = true
	}
	c := *app
	mark := func(env []model.EnvVar) []model.EnvVar {
		out := append([]model.EnvVar(nil), env...)
		for i := range out {
			if readable[out[i].Key] {
				out[i].Secret, out[i].FromSource = true, true
			}
		}
		return out
	}
	c.Env = mark(app.Env)
	c.Components = append([]model.Component(nil), app.Components...)
	for i := range c.Components {
		c.Components[i].Env = mark(c.Components[i].Env)
	}
	return &c
}

// PlanCommand is the `paasout plan` command that makes a plan from these inputs again (for a
// retry once the env file is fixed: new setting values make a new plan).
func PlanCommand(in Inputs) string {
	q := func(s string) string {
		if s == "" || strings.ContainsAny(s, " \t'\"$&;|<>()*?`\\") {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
		return s
	}
	parts := []string{"paasout", "plan", q(in.Source)}
	flag := func(name, v string) {
		if v != "" {
			parts = append(parts, "--"+name, q(v))
		}
	}
	flag("runtime", in.Runtime)
	flag("name", in.Name)
	if in.New {
		parts = append(parts, "--new")
	}
	flag("server", in.Server)
	flag("host", in.Host)
	flag("provider", in.Provider)
	flag("region", in.Region)
	flag("size", in.Size)
	flag("ssh-key", in.SSHKey)
	flag("vpc", in.VPC)
	flag("env-file", in.EnvFile)
	flag("repo", in.Repo)
	if in.CurrentCost > 0 {
		flag("current-cost", fmt.Sprint(in.CurrentCost))
	}
	flag("databases", in.Databases)
	flag("db-engine", in.DBEngine)
	for _, k := range in.Keep {
		flag("keep", k)
	}
	for _, s := range in.Skip {
		flag("skip", s)
	}
	return strings.Join(parts, " ")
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

// SecurityUpdates is the --skip name for automatic security updates and key-only SSH on a new
// server (providers.CloudInit). Existing servers are only inspected for them, never changed.
const SecurityUpdates = "security-updates"

func init() {
	Features[SecurityUpdates] = "automatic security updates and key-only SSH on servers PaaSOut creates"
}

func createServer(ctx context.Context, e *commands.Env, p *Plan) (host, addr string, err error) {
	t := p.Target
	prov, ok := getProvider(t.Provider)
	if !ok {
		return "", "", fmt.Errorf("no provider %q", t.Provider)
	}
	info := prov.Info()
	c, err := prov.Client()
	if err != nil {
		return "", "", commands.AsError(err)
	}
	_, pub, err := providers.LocalPublicKey(p.Inputs.SSHKey)
	if err != nil {
		return "", "", err
	}
	e.Progress("ssh-key", "checking your SSH key on %s", info.Title)
	hn, _ := os.Hostname()
	keyID, err := c.EnsureSSHKey(ctx, "paasout-"+hn, pub)
	if err != nil {
		return "", "", err
	}
	s, err := c.FindServer(ctx, t.Server, t.Region)
	if err != nil {
		return "", "", err
	}
	reused := s != nil
	if reused {
		if err := sameServer(t, s); err != nil {
			return "", "", err
		}
		e.Progress("create-server", "reusing server %s (%s)", s.Name, s.ID)
	} else {
		e.Progress("create-server", "creating %s server %s (%s, %s)", info.Title, t.Server, t.Size, t.Region)
		s, err = c.CreateServer(ctx, providers.CreateRequest{Name: t.Server, Region: t.Region, Size: t.Size,
			SSHKeyID: keyID, UserData: providers.CloudInit(!p.Inputs.Skipped(SecurityUpdates)), VPC: t.VPC, Tags: []string{"paasout"}})
		if err != nil {
			return "", "", err
		}
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	s, err = c.WaitReady(wctx, s.ID)
	if err != nil {
		return "", "", err
	}
	if reused {
		if err := sameServer(t, s); err != nil {
			return "", "", err
		}
	}
	addr = s.PublicIP
	user := t.SSHUser
	if user == "" {
		user = info.SSHUser
	}
	host = user + "@" + addr
	// Save the server as the provider reports it (the plan's values where it reports nothing).
	saved := state.Server{Name: t.Server, Host: host, Address: addr, Provider: info.Name, ID: s.ID,
		Region: s.Region, Size: s.Size, MemoryMB: s.MemoryMB, CreatedBy: "paasout", PlanID: p.PlanID}
	if saved.Region == "" {
		saved.Region = t.Region
	}
	if saved.Size == "" {
		saved.Size = t.Size
	}
	if saved.MemoryMB == 0 {
		saved.MemoryMB = t.MemoryMB
	}
	if err := state.SaveServer(saved); err != nil {
		return "", "", err
	}
	e.Progress("create-server", "server is up at %s; waiting for ssh and first-boot setup", addr)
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

// sameServer refuses a provider server that isn't the one the plan describes: another size or
// region than the person approved. Fields the provider didn't report aren't compared.
func sameServer(t Target, s *providers.Server) error {
	if (s.Size != "" && s.Size != t.Size) || (s.Region != "" && !sameRegion(t.Region, s.Region)) {
		return commands.Errorf("SERVER_MISMATCH", commands.ExitStalePlan,
			"the plan was made for "+t.Size+" in "+t.Region+": choose another --server name and plan again, or remove that server at the provider; nothing was created",
			"%s already has a PaaSOut server named %s, but it's %s in %s", t.Provider, t.Server, s.Size, s.Region)
	}
	return nil
}

const installScript = `set -e
export DEBIAN_FRONTEND=noninteractive
if command -v apt-get >/dev/null; then apt-get update -qq && apt-get install -y -qq git curl openssl >/dev/null; fi
command -v docker >/dev/null || curl -fsSL https://get.docker.com | sh
docker compose version >/dev/null
mkdir -p /opt/paasout/apps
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
		out[i] = r.Redact(commands.StripANSI(l))
	}
	return out
}

var _ io.Writer = (*tailWriter)(nil)
