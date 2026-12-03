package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/providers/digitalocean"
	"github.com/hillelcoren/paasout/internal/providers/ssh"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/state"

	_ "github.com/hillelcoren/paasout/internal/runtimes/compose"
	_ "github.com/hillelcoren/paasout/internal/runtimes/dokploy"
	_ "github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

const laravel = "../../testdata/digitalocean/laravel-multi.yaml"
const node = "../../testdata/digitalocean/node-buildpack.yaml"

// fakeServer records what apply does to a server.
type fakeServer struct {
	mu      sync.Mutex
	host    string
	files   map[string]string
	scripts []string
	say     string // printed by every Run
	fail    string // a Run whose script contains this fails
}

func (f *fakeServer) Host() string { return f.host }
func (f *fakeServer) Run(_ context.Context, script string, out io.Writer) error {
	f.mu.Lock()
	f.scripts = append(f.scripts, script)
	fail := f.fail != "" && strings.Contains(script, f.fail)
	f.mu.Unlock()
	fmt.Fprintln(out, f.say)
	if fail {
		return errors.New("exit status 1")
	}
	return nil
}
func (f *fakeServer) Upload(_ context.Context, path string, content []byte, _ uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = string(content)
	return nil
}
func (f *fakeServer) Output(context.Context, string) (string, error)     { return "", nil }
func (f *fakeServer) WaitReachable(context.Context, time.Duration) error { return nil }

func setup(t *testing.T) (servers map[string]*fakeServer, facts map[string]*ssh.Facts) {
	t.Helper()
	t.Setenv("PAASOUT_HOME", t.TempDir())
	servers, facts = map[string]*fakeServer{}, map[string]*ssh.Facts{}
	probe = func(_ context.Context, host string) (*runtimes.Facts, error) {
		if f, ok := facts[host]; ok {
			return f, nil
		}
		return nil, errors.New("unreachable " + host)
	}
	connect = func(host string) interface {
		runtimes.Server
		Output(ctx context.Context, script string) (string, error)
		WaitReachable(ctx context.Context, every time.Duration) error
	} {
		if servers[host] == nil {
			servers[host] = &fakeServer{host: host, files: map[string]string{}}
		}
		return servers[host]
	}
	return servers, facts
}

func readyFacts(mem int, apps ...runtimes.Manifest) *ssh.Facts {
	return &ssh.Facts{OS: "Ubuntu 24.04", MemoryMB: mem, Docker: "28.0", Compose: "2.30", Markers: map[string]bool{"edge": len(apps) > 0}, PublicIP: "203.0.113.5",
		Tools: map[string]bool{"git": true, "curl": true, "openssl": true}, Apps: apps}
}

func envFile(t *testing.T, content string) string {
	p := filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const laravelEnv = "APP_KEY=base64:supersecretkey123\nDB_HOST=db.internal\nDB_PASSWORD=hunter2hunter2\nDO_API_TOKEN=dop_v1_abcdef\nPAASOUT_GIT_TOKEN=ghp_tokentokentoken\n"

func testEnv() (*commands.Env, *[]commands.Event) {
	var evs []commands.Event
	var mu sync.Mutex
	return &commands.Env{Via: commands.ViaCLI, Redactor: &secrets.Redactor{}, Emit: func(e commands.Event) {
		mu.Lock()
		evs = append(evs, e)
		mu.Unlock()
	}}, &evs
}

func TestExistingServerWithOtherApps(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(4096, runtimes.Manifest{App: "blog", MemoryMB: 1024, Domains: []string{"shop.example.com"}})
	if err := state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Provider: "ssh"}); err != nil {
		t.Fatal(err)
	}
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Server: "apps-1", EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := b.Plan
	ids := actionIDs(p)
	if strings.Contains(ids, "install-docker") || strings.Contains(ids, "edge") || ids != "upload,deploy,deploy-on-push" {
		t.Errorf("actions %s", ids)
	}
	if p.Capacity.Fits || p.Capacity.OtherAppsMB != 1024 || p.Capacity.OtherApps[0] != "blog" {
		t.Errorf("capacity %+v", p.Capacity)
	}
	if p.Blockers != 1 || p.Gotchas[0].Rule != "domain-clash" {
		t.Errorf("want a domain-clash blocker first: %d %+v", p.Blockers, p.Gotchas[0])
	}
	if !hasRule(p, "capacity") {
		t.Error("no capacity warning")
	}
	if p.Savings != nil {
		t.Error("savings without a known current cost")
	}
	if len(p.MissingSecrets) != 0 || p.PreviewURL != "https://acme-shop.203.0.113.5.sslip.io" {
		t.Errorf("missing %v preview %s", p.MissingSecrets, p.PreviewURL)
	}
	env, _ := testEnv()
	if _, err := Apply(context.Background(), env, b); err == nil || commands.AsError(err).Code != "BLOCKED" {
		t.Errorf("apply must refuse a blocked plan: %v", err)
	}
}

func TestFreshExistingServer(t *testing.T) {
	_, facts := setup(t)
	f := readyFacts(8192)
	f.Docker, f.Port80 = "", "nginx"
	facts["deploy@198.51.100.7"] = f
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "deploy@198.51.100.7"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ids := actionIDs(b.Plan); ids != "install-docker,edge,upload,deploy,deploy-on-push" {
		t.Errorf("actions %s", ids)
	}
	f2 := readyFacts(8192)
	f2.Port443 = "docker-proxy" // someone else's container on 443, and no PaaSOut edge
	facts["root@198.51.100.8"] = f2
	b2, _ := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@198.51.100.8"}, nil)
	if !hasRule(b2.Plan, "port-in-use") {
		t.Error("a container on 443 must block the edge")
	}
	rules := func(p *Plan) string {
		var out []string
		for _, g := range p.Gotchas {
			if g.Rule == "ssh-password-login" || g.Rule == "security-updates-off" {
				out = append(out, g.Rule)
			}
		}
		return strings.Join(out, ",")
	}
	if rules(b2.Plan) != "" {
		t.Error("security findings when the probe couldn't tell")
	}
	no, yes := false, true
	f.AutoSecurityUpdates, f.PasswordSSH = &no, &yes
	b3, _ := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "deploy@198.51.100.7"}, nil)
	if rules(b3.Plan) != "ssh-password-login,security-updates-off" || b3.Plan.Blockers != b.Plan.Blockers {
		t.Errorf("security findings: %+v", b3.Plan.Gotchas)
	}
	if b.Plan.Target.Server != "198.51.100.7" || !hasRule(b.Plan, "port-in-use") || len(b.Plan.MissingSecrets) != 4 {
		t.Errorf("target %+v missing %v", b.Plan.Target, b.Plan.MissingSecrets)
	}
}

func TestPlanIDAndStale(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	in := Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: envFile(t, laravelEnv)}
	a, err := BuildPlan(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	facts["root@203.0.113.5"].MemoryFreeMB = 1234 // volatile facts don't change the id
	b, _ := BuildPlan(context.Background(), in, nil)
	if a.Plan.PlanID != b.Plan.PlanID || !strings.HasPrefix(a.Plan.PlanID, "plan_") {
		t.Fatalf("ids differ: %s %s", a.Plan.PlanID, b.Plan.PlanID)
	}
	if _, err := Verify(context.Background(), a.Plan, nil); err != nil {
		t.Errorf("fresh plan: %v", err)
	}
	facts["root@203.0.113.5"].Docker = "" // the server changed: Docker would now be installed
	_, err = Verify(context.Background(), a.Plan, nil)
	if e := commands.AsError(err); err == nil || e.Code != "PLAN_STALE" || e.Exit != commands.ExitStalePlan {
		t.Errorf("want PLAN_STALE, got %v", err)
	}
	// A plan survives a JSON round trip.
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := SavePlan(a.Plan, path); err != nil {
		t.Fatal(err)
	}
	p, err := ReadPlan(path)
	if err != nil || p.PlanID != a.Plan.PlanID {
		t.Errorf("round trip: %v", err)
	}
}

// Settings in the env file (PAASOUT_*, COOLIFY_URL, DOKPLOY_URL...) decide where apply deploys
// and as whom, so changing one after approval must change the plan id; app secrets don't.
func TestPlanIDCoversSettingValues(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	path := envFile(t, laravelEnv)
	id := func(env string) string {
		if err := os.WriteFile(path, []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: path}, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(b.Plan)
		if strings.Contains(string(data), "ghp_") || strings.Contains(string(data), "registry.example") {
			t.Errorf("a setting value reached the plan: %s", data)
		}
		return b.Plan.PlanID
	}
	base := id(laravelEnv)
	if other := id(strings.Replace(laravelEnv, "ghp_tokentokentoken", "ghp_othertokenother", 1)); other == base {
		t.Error("a different PAASOUT_GIT_TOKEN kept the plan id")
	}
	if other := id(laravelEnv + "PAASOUT_REGISTRY_USER=someone@registry.example\n"); other == base {
		t.Error("an added registry setting kept the plan id")
	}
	if same := id(strings.Replace(laravelEnv, "hunter2hunter2", "hunter3hunter3", 1)); same != base {
		t.Error("an app secret's value changed the plan id")
	}
}

func TestMissingTarget(t *testing.T) {
	setup(t)
	_, err := BuildPlan(context.Background(), Inputs{Source: laravel}, nil)
	if e := commands.AsError(err); e.Code != "MISSING_TARGET" || !strings.Contains(e.Hint, "--new") {
		t.Errorf("%+v", e)
	}
	_, err = BuildPlan(context.Background(), Inputs{Source: laravel, Server: "nope"}, nil)
	if e := commands.AsError(err); e.Code != "UNKNOWN_SERVER" {
		t.Errorf("%+v", e)
	}
}

func TestApplyExisting(t *testing.T) {
	servers, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", Server: "apps-1", EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, evs := testEnv()
	srvOut := "connecting with hunter2hunter2"
	connect("root@203.0.113.5")
	servers["root@203.0.113.5"].say = srvOut
	out, err := Apply(context.Background(), env, b)
	if err != nil {
		t.Fatal(err)
	}
	f := servers["root@203.0.113.5"]
	sec := f.files["/opt/paasout/apps/acme-shop/secrets.env"]
	own := f.files["/opt/paasout/apps/acme-shop/paasout.env"]
	if !strings.Contains(sec, "APP_KEY='base64:supersecretkey123'") || strings.Contains(sec, "PAASOUT_GIT_TOKEN") {
		t.Errorf("secrets.env:\n%s", sec)
	}
	if !strings.Contains(own, "PAASOUT_GIT_TOKEN=") || !strings.Contains(own, "PAASOUT_SERVER_IP='203.0.113.5'") {
		t.Errorf("paasout.env:\n%s", own)
	}
	for _, p := range []string{"/opt/paasout/edge/compose.yml", "/opt/paasout/edge/Caddyfile", "/opt/paasout/apps/acme-shop/deploy.sh", "/opt/paasout/apps/acme-shop/compose.yml"} {
		if f.files[p] == "" {
			t.Errorf("not uploaded: %s", p)
		}
	}
	// deploy.sh runs; after it, only the removal of a nightly backup an earlier apply installed
	// (the app runs no database on the server).
	if n := len(f.scripts); n < 2 || !strings.Contains(f.scripts[n-2], "/opt/paasout/apps/acme-shop/deploy.sh") || !strings.HasPrefix(f.scripts[n-1], "rm -rf /etc/cron.d/paasout-acme-shop--backup ") {
		t.Errorf("scripts %q", f.scripts)
	}
	for _, e := range *evs {
		if strings.Contains(e.Message, "hunter2hunter2") {
			t.Errorf("secret in an event: %q", e.Message)
		}
	}
	for _, l := range out.LogTail {
		if strings.Contains(l, "hunter2") {
			t.Errorf("secret in the log tail: %q", l)
		}
	}
	s, _ := state.FindServer("apps-1")
	if s == nil || s.Host != "root@203.0.113.5" || len(s.Apps) != 1 || s.Apps[0] != "acme-shop" {
		t.Errorf("inventory: %+v", s)
	}
	if out.PreviewURL != "https://acme-shop.203.0.113.5.sslip.io" {
		t.Errorf("preview %s", out.PreviewURL)
	}
}

// An approval covers one successful apply: a failed apply keeps it (apply is safe to run again
// after a failure), a successful one uses it up, so applying again needs a person again.
func TestApplyUsesUpItsApproval(t *testing.T) {
	servers, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", Server: "apps-1", EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := b.Plan.PlanID
	if err := state.Approve(id, "someone"); err != nil {
		t.Fatal(err)
	}
	connect("root@203.0.113.5")
	servers["root@203.0.113.5"].fail = "deploy.sh"
	env, _ := testEnv()
	if _, err := Apply(context.Background(), env, b); err == nil {
		t.Fatal("the deploy was meant to fail")
	}
	if !state.Approved(id) {
		t.Fatal("a failed apply used up the approval: the retry would need a person again")
	}
	servers["root@203.0.113.5"].fail = ""
	if _, err := Apply(context.Background(), env, b); err != nil {
		t.Fatal(err)
	}
	if state.Approved(id) {
		t.Error("the approval still covers further applies after a successful one")
	}
}

func TestApplyMissingSecrets(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: envFile(t, "APP_KEY=x\n")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, _ := testEnv()
	_, err = Apply(context.Background(), env, b)
	if e := commands.AsError(err); e.Code != "MISSING_SECRETS" || strings.Contains(e.Message, "APP_KEY") {
		t.Errorf("%v", err)
	}
}

// TestNewServerThenAddApp is the four-apps-on-one-droplet flow: the first plan creates the
// droplet, the next app is added to it by name.
func TestNewServerThenAddApp(t *testing.T) {
	servers, facts := setup(t)
	api := fakeDO(t)
	t.Setenv("DIGITALOCEAN_TOKEN", "t")
	getProvider = func(name string) (providers.Provider, bool) {
		if name == "digitalocean" {
			return digitalocean.Provider{BaseURL: api.URL}, true
		}
		return providers.Get(name)
	}
	t.Cleanup(func() { getProvider = providers.Get })
	key := filepath.Join(t.TempDir(), "id.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop\n"), 0o600)

	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-1", SSHKey: key, EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := b.Plan
	b0, _ := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-0", SSHKey: key, CurrentCost: 120}, nil)
	if s := b0.Plan.Savings; s == nil || s.MonthlyUSD != 96 || !strings.Contains(b0.Plan.Text(), "about $1152 a year") {
		t.Errorf("savings: %+v", s)
	}
	if p.Target.Size != "s-2vcpu-4gb" || p.Target.Region != "nyc1" || p.Target.MonthlyUSD != 24 {
		t.Errorf("target %+v", p.Target)
	}
	if ids := actionIDs(p); ids != "ssh-key,create-server,edge,upload,deploy,deploy-on-push" {
		t.Errorf("actions %s", ids)
	}
	if p.Actions[1].Effect != commands.EffectCostsMoney || !strings.Contains(p.Actions[1].Title, "$24.00/month") || p.Target.SSHUser != "root" {
		t.Errorf("create action %+v", p.Actions[1])
	}
	env, _ := testEnv()
	out, err := Apply(context.Background(), env, b)
	if err != nil {
		t.Fatal(err)
	}
	if out.Address != "192.0.2.10" || servers["root@192.0.2.10"] == nil {
		t.Fatalf("outcome %+v", out)
	}
	s, _ := state.FindServer("apps-1")
	if s.CreatedBy != "paasout" || s.Provider != "digitalocean" || s.ID != "42" || s.Apps[0] != "acme-shop" {
		t.Errorf("inventory %+v", s)
	}

	// The second app goes onto the same droplet.
	facts["root@192.0.2.10"] = readyFacts(4096, runtimes.Manifest{App: "acme-shop", MemoryMB: 2560, Domains: []string{"shop.example.com"}})
	b2, err := BuildPlan(context.Background(), Inputs{Source: node, Server: "apps-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b2.Plan.Target.New || actionIDs(b2.Plan) != "upload,deploy,backups" || b2.Plan.Capacity.OtherApps[0] != "acme-shop" || b2.Plan.Blockers != 0 {
		t.Errorf("second plan: new=%v actions=%s cap=%+v blockers=%d", b2.Plan.Target.New, actionIDs(b2.Plan), b2.Plan.Capacity, b2.Plan.Blockers)
	}
	// --new again on the server PaaSOut created plans it as the existing server it is.
	b3, err := BuildPlan(context.Background(), Inputs{Source: node, New: true, Server: "apps-1", SSHKey: key}, nil)
	if err != nil || b3.Plan.Target.New || b3.Plan.Capacity.OtherApps[0] != "acme-shop" {
		t.Errorf("--new on an existing PaaSOut server: %v %+v", err, b3)
	}
	// Planning --new under a name PaaSOut didn't create is refused.
	_ = state.SaveServer(state.Server{Name: "mine", Host: "root@198.51.100.1", Provider: "ssh"})
	_, err = BuildPlan(context.Background(), Inputs{Source: node, New: true, Server: "mine", SSHKey: key}, nil)
	if e := commands.AsError(err); e.Code != "SERVER_EXISTS" {
		t.Errorf("%v", err)
	}
}

// A new server gets security updates and key-only SSH unless the plan skips them.
func TestNewServerSecurityUpdates(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(fmt.Sprint("skip=", skip), func(t *testing.T) {
			setup(t)
			do, api := fakeDOState(t)
			in := Inputs{Source: laravel, New: true, Server: "apps-1", SSHKey: useFakeDO(t, api.URL), EnvFile: envFile(t, laravelEnv)}
			if skip {
				in.Skip = []string{SecurityUpdates}
			}
			b, err := BuildPlan(context.Background(), in, nil)
			if err != nil {
				t.Fatal(err)
			}
			env, _ := testEnv()
			if _, err := Apply(context.Background(), env, b); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(do.userData, "unattended-upgrades") == skip || strings.Contains(do.userData, "PasswordAuthentication no") == skip ||
				!strings.Contains(do.userData, "get.docker.com") {
				t.Errorf("cloud-init:\n%s", do.userData)
			}
			if strings.Contains(b.Plan.Actions[1].Detail, "key-only SSH") == skip {
				t.Errorf("create-server detail: %s", b.Plan.Actions[1].Detail)
			}
		})
	}
}

func useFakeDO(t *testing.T, url string) string {
	t.Setenv("DIGITALOCEAN_TOKEN", "t")
	getProvider = func(name string) (providers.Provider, bool) {
		if name == "digitalocean" {
			return digitalocean.Provider{BaseURL: url}, true
		}
		return providers.Get(name)
	}
	t.Cleanup(func() { getProvider = providers.Get })
	key := filepath.Join(t.TempDir(), "id.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop\n"), 0o600)
	return key
}

// The first apply of a --new plan creates the server, then fails (say, the build). Re-running
// apply on the same approved plan must work, as its hints promise, and reuse that server.
func TestRetryNewServerApplyAfterFailure(t *testing.T) {
	servers, facts := setup(t)
	do, api := fakeDOState(t)
	key := useFakeDO(t, api.URL)
	in := Inputs{Source: laravel, New: true, Server: "apps-1", SSHKey: key, EnvFile: envFile(t, laravelEnv)}
	b, err := BuildPlan(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := b.Plan
	other, err := BuildPlan(context.Background(), Inputs{Source: node, New: true, Server: "apps-1", Region: "nyc1", SSHKey: key}, nil)
	if err != nil || !other.Plan.Target.New {
		t.Fatal(err)
	}
	// The same app, server name and size, but another plan (no env file).
	sibling, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-1", SSHKey: key}, nil)
	if err != nil || sibling.Plan.PlanID == p.PlanID || sibling.Plan.Target.Size != p.Target.Size {
		t.Fatal("want a sibling plan of the same size", err)
	}
	connect("root@192.0.2.10")
	servers["root@192.0.2.10"].fail = "deploy.sh"
	env, _ := testEnv()
	if _, err := Apply(context.Background(), env, b); err == nil {
		t.Fatal("the deploy was meant to fail")
	}
	facts["root@192.0.2.10"] = readyFacts(4096) // the server is up now, and reachable

	again, err := Verify(context.Background(), p, nil)
	if err != nil {
		t.Fatalf("re-running apply on the approved plan: %v", err)
	}
	if again.Plan.PlanID != p.PlanID || !again.Plan.Target.New {
		t.Fatalf("verified as %s (new=%v), want the approved %s", again.Plan.PlanID, again.Plan.Target.New, p.PlanID)
	}
	servers["root@192.0.2.10"].fail = ""
	if _, err := Apply(context.Background(), env, again); err != nil {
		t.Fatal(err)
	}
	do.mu.Lock()
	creates := do.creates
	do.mu.Unlock()
	if creates != 1 {
		t.Errorf("created %d servers, want 1 (the retry reuses it)", creates)
	}

	// Only the plan that created the server gets this: another app's --new plan for the same
	// name, made before the server existed, doesn't verify as a new server.
	if _, err := Verify(context.Background(), other.Plan, nil); err == nil || commands.AsError(err).Code != "PLAN_STALE" {
		t.Errorf("a new-server plan that didn't create apps-1 verified: %v", err)
	}
	if _, err := Verify(context.Background(), sibling.Plan, nil); err == nil || commands.AsError(err).Code != "PLAN_STALE" {
		t.Errorf("another plan for the same app and size verified as the server's creator: %v", err)
	}
	// Nor once another app has been put on it.
	_ = state.AddApp("apps-1", "acme-blog")
	if _, err := Verify(context.Background(), p, nil); err == nil || commands.AsError(err).Code != "PLAN_STALE" {
		t.Errorf("verified as a new server although another app is on it now: %v", err)
	}
}

// A PaaSOut server of the plan's name already at the provider (an interrupted apply, or another
// plan) is reused only if it's what the person approved: another size or region is refused,
// and what's saved is what the provider reports.
func TestApplyRefusesReusingAnotherServer(t *testing.T) {
	setup(t)
	do, api := fakeDOState(t)
	key := useFakeDO(t, api.URL)
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-1", SSHKey: key, EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	set := func(region, size string, memory int) {
		do.mu.Lock()
		do.creates, do.name, do.region, do.size, do.memory = 1, "apps-1", region, size, memory
		do.mu.Unlock()
	}
	set("nyc1", "s-4vcpu-8gb", 8192)
	env, _ := testEnv()
	_, err = Apply(context.Background(), env, b)
	if err == nil || commands.AsError(err).Code != "SERVER_MISMATCH" {
		t.Fatalf("reused an s-4vcpu-8gb server for an s-2vcpu-4gb plan: %v", err)
	}
	if s, _ := state.FindServer("apps-1"); s != nil {
		t.Errorf("the mismatched server was saved: %+v", s)
	}
	set("sfo3", "s-2vcpu-4gb", 4096)
	if _, err := Apply(context.Background(), env, b); err == nil || commands.AsError(err).Code != "SERVER_MISMATCH" {
		t.Errorf("reused a server in another region: %v", err)
	}
	// The right size and region: reused, and saved as the provider reports it.
	set("nyc1", "s-2vcpu-4gb", 4000)
	if _, err := Apply(context.Background(), env, b); err != nil {
		t.Fatal(err)
	}
	if s, _ := state.FindServer("apps-1"); s == nil || s.Size != "s-2vcpu-4gb" || s.Region != "nyc1" || s.MemoryMB != 4000 {
		t.Errorf("inventory %+v", s)
	}
}

// Nor if the server in the inventory isn't the size the plan created.
func TestRetryNewServerRefusesAnotherServer(t *testing.T) {
	servers, facts := setup(t)
	_, api := fakeDOState(t)
	key := useFakeDO(t, api.URL)
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-1", SSHKey: key, EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	connect("root@192.0.2.10")
	servers["root@192.0.2.10"].fail = "deploy.sh"
	env, _ := testEnv()
	_, _ = Apply(context.Background(), env, b)
	facts["root@192.0.2.10"] = readyFacts(4096)
	s, _ := state.FindServer("apps-1")
	if s == nil {
		t.Fatal("the server wasn't saved")
	}
	s.Size = "s-4vcpu-8gb"
	_ = state.SaveServer(*s)
	if _, err := Verify(context.Background(), b.Plan, nil); err == nil || commands.AsError(err).Code != "PLAN_STALE" {
		t.Errorf("verified against a server of another size: %v", err)
	}
}

// A --size the provider doesn't offer in the plan's region must fail planning, not apply.
func TestPlanSizeNotInRegion(t *testing.T) {
	setup(t)
	api := fakeDO(t)
	t.Setenv("DIGITALOCEAN_TOKEN", "t")
	getProvider = func(name string) (providers.Provider, bool) {
		if name == "digitalocean" {
			return digitalocean.Provider{BaseURL: api.URL}, true
		}
		return providers.Get(name)
	}
	t.Cleanup(func() { getProvider = providers.Get })
	key := filepath.Join(t.TempDir(), "id.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop\n"), 0o600)
	_, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-1", Size: "s-2vcpu-4gb", Region: "sfo3", SSHKey: key}, nil)
	if err == nil {
		t.Fatal("planned a size the region doesn't offer")
	}
	if e := commands.AsError(err); e.Code != "SIZE_NOT_IN_REGION" || !strings.Contains(e.Hint, "nyc1") {
		t.Errorf("want SIZE_NOT_IN_REGION naming where it is offered: %+v", e)
	}
	if _, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Server: "apps-1", Size: "s-2vcpu-4gb", Region: "nyc1", SSHKey: key}, nil); err != nil {
		t.Errorf("offered in nyc1: %v", err)
	}
}

// doState is what the fake DigitalOcean API holds: the droplet once it's created.
type doState struct {
	mu       sync.Mutex
	creates  int
	name     string
	region   string // what the droplet reports (default: what was asked for)
	size     string
	memory   int
	userData string
}

func (d *doState) droplet(status string) map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	return map[string]any{"id": 42, "name": d.name, "status": status, "region": map[string]any{"slug": d.region}, "size_slug": d.size, "memory": d.memory,
		"networks": map[string]any{"v4": []map[string]string{{"ip_address": "10.0.0.2", "type": "private"}, {"ip_address": "192.0.2.10", "type": "public"}}}}
}

func (d *doState) created() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.creates > 0
}

func fakeDO(t *testing.T) *httptest.Server {
	_, s := fakeDOState(t)
	return s
}

func fakeDOState(t *testing.T) (*doState, *httptest.Server) {
	d := &doState{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/sizes", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"sizes": []map[string]any{
			{"slug": "s-1vcpu-2gb", "memory": 2048, "vcpus": 1, "disk": 50, "price_monthly": 12, "regions": []string{"nyc1"}, "available": true},
			{"slug": "s-2vcpu-4gb", "memory": 4096, "vcpus": 2, "disk": 80, "price_monthly": 24, "regions": []string{"nyc1"}, "available": true},
			{"slug": "s-4vcpu-8gb", "memory": 8192, "vcpus": 4, "disk": 160, "price_monthly": 48, "regions": []string{"nyc1"}, "available": true},
		}})
	})
	mux.HandleFunc("GET /v2/account/keys/{fp}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	mux.HandleFunc("POST /v2/account/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ssh_key": map[string]any{"id": 7}})
	})
	mux.HandleFunc("GET /v2/droplets", func(w http.ResponseWriter, r *http.Request) {
		list := []any{}
		if d.created() {
			list = append(list, d.droplet("active"))
		}
		json.NewEncoder(w).Encode(map[string]any{"droplets": list})
	})
	mux.HandleFunc("POST /v2/droplets", func(w http.ResponseWriter, r *http.Request) {
		var req digitalocean.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Size != "s-2vcpu-4gb" || req.SSHKeys[0] != 7 || !strings.Contains(req.UserData, "get.docker.com") || req.Tags[0] != "paasout" {
			t.Errorf("create request %+v", req)
		}
		d.mu.Lock()
		d.creates++
		d.name, d.userData = req.Name, req.UserData
		if d.region == "" {
			d.region = req.Region
		}
		if d.size == "" {
			d.size = req.Size
		}
		if d.memory == 0 {
			d.memory = 4096
		}
		d.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"droplet": d.droplet("new")})
	})
	mux.HandleFunc("GET /v2/droplets/42", func(w http.ResponseWriter, r *http.Request) {
		if !d.created() {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"droplet": d.droplet("active")})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return d, s
}

func actionIDs(p *Plan) string {
	var ids []string
	for _, a := range p.Actions {
		ids = append(ids, a.ID)
	}
	return strings.Join(ids, ",")
}

func hasRule(p *Plan, rule string) bool {
	for _, g := range p.Gotchas {
		if g.Rule == rule && g.Severity != gotchas.Info {
			return true
		}
	}
	return false
}

func TestPlanMoveDatabases(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	env := envFile(t, laravelEnv+"DB_CONNECTION=mysql\nDB_DATABASE=shop\nDB_USERNAME=doadmin\n")
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: env, Databases: "move"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := b.Plan
	if len(p.DataCopies) != 1 || p.DataCopies[0].Engine != "mysql" || p.DataCopies[0].From != "mysql on db.internal:3306/shop" {
		t.Fatalf("copies %+v", p.DataCopies)
	}
	if !strings.Contains(actionIDs(p), "copy-data-db") || p.Blockers != 0 {
		t.Errorf("actions %s blockers %d %+v", actionIDs(p), p.Blockers, p.Gotchas)
	}
	for _, k := range p.SecretKeys {
		if strings.HasPrefix(k, "DB_") {
			t.Errorf("%s must point at the new database, not come from secrets", k)
		}
	}
	if ep := b.Bundle.DBEndpoints["db"]; ep.Engine != "mysql" || ep.User != "root" || ep.Network != "paasout-acme-shop_default" {
		t.Errorf("endpoint %+v", ep)
	}
	// Without the engine: a blocker naming --db-engine.
	b2, _ := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: envFile(t, laravelEnv), Databases: "move"}, nil)
	if !hasRule(b2.Plan, "db-engine-unknown") {
		t.Error("unknown engine not flagged")
	}
	// A runtime without data moves blocks.
	runtimes.Register(noDataRuntime{})
	b3, err := BuildPlan(context.Background(), Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: env, Databases: "move", Runtime: "nodata"}, nil)
	if err != nil || !hasRule(b3.Plan, "data-move-runtime") {
		t.Errorf("runtime without data moves not flagged: %v", err)
	}
}

func TestMovePlanIsDeterministic(t *testing.T) {
	_, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	env := envFile(t, laravelEnv+"DB_CONNECTION=mysql\n")
	in := Inputs{Source: laravel, Host: "root@203.0.113.5", EnvFile: env, Databases: "move"}
	first, err := BuildPlan(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		b, _ := BuildPlan(context.Background(), in, nil)
		if b.Plan.PlanID != first.Plan.PlanID {
			t.Fatalf("plan id changed between identical runs: %s vs %s", first.Plan.PlanID, b.Plan.PlanID)
		}
	}
}

// noDataRuntime is a runtime that can't take a data copy (every real one can).
type noDataRuntime struct{}

func (noDataRuntime) Info() runtimes.Info {
	return runtimes.Info{Name: "nodata", Title: "No data moves", Notes: "test only"}
}
func (noDataRuntime) Generate(app *model.App, _ runtimes.Options) (*runtimes.Bundle, error) {
	return &runtimes.Bundle{Runtime: "nodata", App: app.Name, Dir: runtimes.AppDir(app.Name), Manifest: runtimes.Manifest{App: app.Name, Runtime: "nodata"}}, nil
}
func (noDataRuntime) PlanServer(runtimes.ServerState) runtimes.ServerPlan {
	return runtimes.ServerPlan{}
}
func (noDataRuntime) Deploy(context.Context, *runtimes.Deployment) error { return nil }

func TestForSecretsRemarksMovedKeys(t *testing.T) {
	app := &model.App{Name: "a", SourceReadable: []string{"DATABASE_URL"},
		Env: []model.EnvVar{{Key: "DATABASE_URL", Value: "${db.DATABASE_URL}", Bindings: []string{"db.DATABASE_URL"}}}}
	c := forSecrets(app)
	if !c.Env[0].FromSource || !c.Env[0].Secret {
		t.Error("the moved key isn't readable from the source")
	}
	if app.Env[0].FromSource {
		t.Error("the app itself must keep pointing at the new database")
	}
}
