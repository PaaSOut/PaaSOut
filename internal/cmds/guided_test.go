package cmds

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/state"
)

const (
	migrateFixture = "../../testdata/digitalocean/laravel-multi.yaml"
	secretValue    = "s3cr3t-app-key"
)

// migrateTest fakes the steps that reach a provider or a server (plan's probe, apply, verify)
// by swapping their registered Run, so migrate runs exactly what the CLI would. Analyze runs for
// real on the fixture. Cutover fails the test if anything calls it.
type migrateTest struct {
	t      *testing.T
	dir    string
	env    string // env file with every secret the fixture needs
	calls  []string
	events []string
}

func newMigrateTest(t *testing.T) *migrateTest {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	m := &migrateTest{t: t, dir: t.TempDir()}
	m.env = filepath.Join(m.dir, "shop.env")
	_ = os.WriteFile(m.env, []byte("APP_KEY="+secretValue+"\nDB_HOST=db.acme.example\nDB_PASSWORD=pw-acme-1\nDO_API_TOKEN=tok-acme-1\n"), 0o600)
	m.swap("plan", func(_ context.Context, _ *commands.Env, raw any) (*commands.Result, error) {
		in := raw.(*planIn)
		p := &migrate.Plan{PlanID: "plan_acme", App: "acme-shop", Runtime: "compose",
			Inputs: migrate.Inputs{Source: absRef(in.Source), EnvFile: absPath(in.EnvFile), New: in.New},
			Target: migrate.Target{Server: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5"}}
		if err := migrate.SavePlan(p, in.Out); err != nil {
			return nil, err
		}
		return &commands.Result{OK: true, Summary: p.Text() + "\nPlan written to " + in.Out + "."}, nil
	})
	m.swap("apply", func(_ context.Context, e *commands.Env, raw any) (*commands.Result, error) {
		in := raw.(*applyIn)
		p, err := migrate.ReadPlan(in.Plan)
		if err != nil {
			return nil, err
		}
		if err := approved(e, p, false, in.Plan); err != nil { // apply's real gate
			return nil, err
		}
		_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5", Provider: "ssh"})
		_ = state.AddApp("apps-1", p.App)
		return &commands.Result{OK: true, Summary: "acme-shop is running on apps-1 (203.0.113.5).",
			Data: &migrate.Outcome{App: p.App, Server: "apps-1", Address: "203.0.113.5", PreviewURL: "https://acme-shop.203.0.113.5.sslip.io"}}, nil
	})
	m.swap("verify", func(context.Context, *commands.Env, any) (*commands.Result, error) {
		return &commands.Result{OK: true, Summary: "acme-shop on apps-1: containers: web running.\n  200 https://acme-shop.203.0.113.5.sslip.io/ (12 ms)"}, nil
	})
	m.swap("cutover", func(context.Context, *commands.Env, any) (*commands.Result, error) {
		t.Error("migrate ran cutover")
		return nil, errors.New("cutover")
	})
	return m
}

func (m *migrateTest) swap(name string, run func(context.Context, *commands.Env, any) (*commands.Result, error)) {
	c, _ := commands.Get(name)
	orig := c.Run
	c.Run = func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
		m.calls = append(m.calls, name)
		return run(ctx, e, raw)
	}
	m.t.Cleanup(func() { c.Run = orig })
}

// cli is a CLI env; confirm is the person's answer to a prompt (nil: no terminal).
func (m *migrateTest) cli(confirm func(string) bool) *commands.Env {
	e := &commands.Env{Via: commands.ViaCLI, Approve: commands.ApproveTerminal, Redactor: &secrets.Redactor{},
		Emit: func(ev commands.Event) { m.events = append(m.events, ev.Message) }}
	if confirm != nil {
		e.Interactive, e.Confirm = true, confirm
	}
	return e
}

func (m *migrateTest) run(e *commands.Env, in *migrateIn) (*commands.Result, error) {
	m.calls = nil
	if in.Source == "" {
		in.Source = migrateFixture
	}
	if in.Out == "" {
		in.Out = filepath.Join(m.dir, "plan.json")
	}
	c, _ := commands.Get("migrate")
	return c.Run(context.Background(), e, in)
}

func TestMigrateStopsOnMissingSecrets(t *testing.T) {
	m := newMigrateTest(t)
	partial := filepath.Join(m.dir, "partial.env")
	_ = os.WriteFile(partial, []byte("APP_KEY=x\nDO_API_TOKEN=y\n"), 0o600)
	_, err := m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: partial}, Yes: true})
	e := commands.AsError(err)
	if err == nil || e.Code != "MISSING_SECRETS" || e.Exit != commands.ExitBlocked ||
		!strings.Contains(e.Message, "DB_HOST, DB_PASSWORD") || !strings.Contains(e.Hint, "add DB_HOST, DB_PASSWORD to "+partial) {
		t.Fatalf("%v (%s)", err, e.Hint)
	}
	_, err = m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{New: true}, Yes: true})
	if e := commands.AsError(err); err == nil || e.Code != "MISSING_SECRETS" || !strings.Contains(e.Hint, "--env-file") {
		t.Errorf("no env file: %v", err)
	}
	if len(m.calls) > 0 {
		t.Errorf("ran %v after a stop", m.calls)
	}
}

func TestMigrateStopsOnBlockers(t *testing.T) {
	m := newMigrateTest(t)
	spec := filepath.Join(m.dir, "app.yaml")
	_ = os.WriteFile(spec, []byte("name: acme-fn\nservices:\n  - name: web\n    image: { registry_type: DOCKER_HUB, repository: acme/web, tag: '1' }\n    http_port: 8080\nfunctions:\n  - name: api\n    github: { repo: acme/fn, branch: main }\n"), 0o644)
	_, err := m.run(m.cli(nil), &migrateIn{Source: spec, targetFlags: targetFlags{New: true}, Yes: true})
	if e := commands.AsError(err); err == nil || e.Code != "BLOCKED" || !strings.Contains(e.Message, "serverless functions") || !strings.Contains(e.Message, "Fix: ") {
		t.Fatalf("%v", err)
	}
	if len(m.calls) > 0 {
		t.Errorf("ran %v after a blocker", m.calls)
	}
}

func TestMigrateYesAppliesAndVerifies(t *testing.T) {
	m := newMigrateTest(t)
	res, err := m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}, Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.calls, []string{"plan", "apply", "verify"}) {
		t.Errorf("steps: %v", m.calls)
	}
	if !res.OK || !strings.Contains(res.Summary, "Preview: https://acme-shop.203.0.113.5.sslip.io") || !strings.Contains(res.Summary, "never cuts over") {
		t.Errorf("summary: %s", res.Summary)
	}
	if len(res.Next) != 3 || !res.Next[1].HumanOnly || !strings.HasSuffix(res.Next[1].CLI, "--cutover") || res.Next[2].Tool != "cutover" {
		t.Errorf("next: %+v", res.Next)
	}
	all := strings.Join(m.events, "\n")
	for _, want := range []string{"1/4 Analyze", "2/4 Plan", "3/4 Approve", "4/4 Apply and verify", "Secrets to supply (4)", "Plan plan_acme"} {
		if !strings.Contains(all, want) {
			t.Errorf("output lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(all+res.Summary, secretValue) {
		t.Error("a secret value reached the output")
	}

	// Run again after the successful apply: it says so and applies nothing.
	res, err = m.run(m.cli(func(string) bool { t.Error("prompted"); return true }), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.calls) > 0 || !strings.Contains(res.Summary, "already deployed on apps-1") || res.Next[0].Tool != "verify" {
		t.Errorf("re-run: %v %s", m.calls, res.Summary)
	}
	// Naming that server is the same target.
	res, err = m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{Server: "apps-1", EnvFile: m.env}})
	if err != nil || len(m.calls) > 0 || !strings.Contains(res.Summary, "already deployed on apps-1") {
		t.Errorf("re-run with --server apps-1: %v %v", m.calls, err)
	}
}

// Deployed on apps-1, the app can still move to another server: migrate with --server or --host
// for another target plans and applies as usual instead of saying it's already deployed.
func TestMigrateToAnotherTarget(t *testing.T) {
	m := newMigrateTest(t)
	if _, err := m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}, Yes: true}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []targetFlags{{Server: "apps-2"}, {Host: "root@198.51.100.7"}, {New: true, Server: "apps-3"}} {
		target.EnvFile = m.env
		res, err := m.run(m.cli(nil), &migrateIn{targetFlags: target, Yes: true})
		if err != nil {
			t.Fatalf("%+v: %v", target, err)
		}
		if strings.Contains(res.Summary, "already deployed") || !slices.Equal(m.calls, []string{"plan", "apply", "verify"}) {
			t.Errorf("%+v: %v %s", target, m.calls, res.Summary)
		}
	}
}

func TestMigrateWithoutTerminalStopsAfterPlan(t *testing.T) {
	m := newMigrateTest(t)
	_, err := m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}})
	e := commands.AsError(err)
	if err == nil || e.Code != "NEEDS_APPROVAL" || e.Exit != commands.ExitNeedsApproval || !strings.Contains(e.Hint, "paasout approve ") || !strings.HasPrefix(e.RetryCommand, "paasout apply ") {
		t.Fatalf("%v", err)
	}
	if !slices.Equal(m.calls, []string{"plan"}) || state.Approved("plan_acme") {
		t.Errorf("steps %v, approved %v", m.calls, state.Approved("plan_acme"))
	}
	if _, err := os.Stat(filepath.Join(m.dir, "plan.json")); err != nil {
		t.Errorf("no plan file: %v", err)
	}
	// A person approves it later with `paasout approve`; migrate then applies it.
	_ = state.Approve("plan_acme", "person")
	if _, err := m.run(m.cli(nil), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}}); err != nil || !slices.Equal(m.calls, []string{"plan", "apply", "verify"}) {
		t.Errorf("approved plan: %v %v", err, m.calls)
	}
}

func TestMigratePrompt(t *testing.T) {
	m := newMigrateTest(t)
	var asked string
	_, err := m.run(m.cli(func(q string) bool { asked = q; return false }), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}})
	if e := commands.AsError(err); err == nil || e.Code != "DECLINED" || !strings.Contains(asked, "plan_acme") {
		t.Fatalf("%v (asked %q)", err, asked)
	}
	if !slices.Equal(m.calls, []string{"plan"}) || state.Approved("plan_acme") {
		t.Errorf("declined, yet: steps %v, approved %v", m.calls, state.Approved("plan_acme"))
	}
	if _, err := m.run(m.cli(func(string) bool { return true }), &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}}); err != nil || !slices.Equal(m.calls, []string{"plan", "apply", "verify"}) {
		t.Errorf("accepted: %v %v", err, m.calls)
	}
}

// migrate records a person's approval, so an agent can't reach it: it's no MCP tool, and its
// Run refuses anything but the CLI.
func TestMigrateIsForPeople(t *testing.T) {
	m := newMigrateTest(t)
	c, _ := commands.Get("migrate")
	if !c.CLIOnly || c.Effect != commands.EffectApprove {
		t.Errorf("%+v", c)
	}
	_, err := m.run(&commands.Env{Via: commands.ViaMCP, Approve: commands.ApproveAuto, Emit: func(commands.Event) {}}, &migrateIn{targetFlags: targetFlags{New: true, EnvFile: m.env}, Yes: true})
	if e := commands.AsError(err); err == nil || e.Code != "NEEDS_TERMINAL" || len(m.calls) > 0 {
		t.Errorf("%v %v", err, m.calls)
	}
}
