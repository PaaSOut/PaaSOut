package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paasout/paasout/internal/backup"
	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/compose"
	"github.com/paasout/paasout/internal/state"
)

// removeServer answers what Remove asks a server: the app's manifest (when deployed), its
// volumes, its backup dumps, and which of its database files stayed.
type removeServer struct {
	manifest string
	busy     bool   // a deploy holds deploy.lock past remove's wait
	fail     string // a Run whose script contains this fails
	scripts  []string
}

func (f *removeServer) Host() string                                         { return "root@203.0.113.5" }
func (f *removeServer) Upload(context.Context, string, []byte, uint32) error { return nil }
func (f *removeServer) WaitReachable(context.Context, time.Duration) error   { return nil }
func (f *removeServer) Run(_ context.Context, script string, out io.Writer) error {
	f.scripts = append(f.scripts, script)
	switch {
	case f.fail != "" && strings.Contains(script, f.fail):
		return errors.New("exit status 1")
	case strings.HasPrefix(script, "docker volume ls"):
		fmt.Fprintln(out, "paasout-shop_db_data")
	case strings.Contains(script, "dumps/*/*.sql.gz"):
		fmt.Fprintln(out, "db/db-20261203-030000.sql.gz\t2048\t1796266800")
	}
	return nil
}
func (f *removeServer) Output(_ context.Context, script string) (string, error) {
	f.scripts = append(f.scripts, script)
	switch {
	case strings.Contains(script, "paasout.json"):
		if f.manifest == "" {
			return "PAASOUT_NO_APP\n", nil
		}
		return f.manifest, nil
	case f.busy && strings.Contains(script, "deploy.lock"):
		return "PAASOUT_DEPLOY_BUSY\n", nil
	case strings.Contains(script, "generated.env"):
		return "PAASOUT_KEPT generated.env\nPAASOUT_KEPT dokku-services\n", nil
	}
	return "", nil
}

func (f *removeServer) ran(substr string) bool {
	for _, s := range f.scripts {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

func TestRemove(t *testing.T) {
	setup(t)
	f := &removeServer{}
	connect = func(string) interface {
		runtimes.Server
		Output(ctx context.Context, script string) (string, error)
		WaitReachable(ctx context.Context, every time.Duration) error
	} {
		return f
	}
	_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5", Provider: "ssh", Apps: []string{"ghost", "shop", "shop-api"}})
	e, _ := testEnv()
	ctx := context.Background()
	// A person's approval, as the CLI and MCP gate checks it.
	gate := func(b Binding) error {
		if _, ok := state.ApprovedFor(RemoveKey("apps-1", "shop"), b.Digest); !ok {
			return commands.Errorf("NEEDS_APPROVAL", commands.ExitNeedsApproval, "", "needs a person")
		}
		return nil
	}
	approve := func(deleteData bool) {
		s, _ := state.FindServer("apps-1")
		_ = state.ApproveBound(RemoveKey("apps-1", "shop"), "person", BindRemove(s, "shop", deleteData).Digest)
	}

	// An app PaaSOut didn't deploy there is refused before any approval; a stale inventory entry goes.
	called := false
	_, err := Remove(ctx, e, "apps-1", "ghost", false, nil, func(Binding) error { called = true; return nil })
	if ce := commands.AsError(err); err == nil || ce.Code != "APP_NOT_FOUND" || !strings.Contains(ce.Hint, "paasout servers inspect apps-1") || called {
		t.Fatalf("unknown app: %v (approval asked: %v)", err, called)
	}
	if s, _ := state.FindServer("apps-1"); strings.Join(s.Apps, ",") != "shop,shop-api" {
		t.Errorf("inventory %v", s.Apps)
	}
	if _, err := Remove(ctx, e, "nope", "shop", false, nil, gate); commands.AsError(err).Code != "UNKNOWN_SERVER" {
		t.Errorf("unknown server: %v", err)
	}

	// Without an approval (or with one for --delete-data) nothing changes.
	f.manifest = `{"app":"shop","runtime":"compose"}`
	approve(true)
	f.scripts = nil
	if _, err := Remove(ctx, e, "apps-1", "shop", false, nil, gate); commands.AsError(err).Code != "NEEDS_APPROVAL" || len(f.scripts) != 1 {
		t.Fatalf("unapproved: %v %q", err, f.scripts)
	}

	// Approved: the app goes, its data stays and the result says where.
	approve(false)
	out, err := Remove(ctx, e, "apps-1", "shop", false, nil, gate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"docker compose -p 'paasout-shop' down --remove-orphans\n", "rm -f /etc/cron.d/paasout-shop /etc/cron.d/paasout-shop--autodeploy\n",
		"/etc/cron.d/paasout-shop--backup", "cd /opt/paasout/apps/shop && find . -mindepth 1 -maxdepth 1 ! -name generated.env ! -name dokku-services -exec rm -rf {} +"} {
		if !f.ran(want) {
			t.Errorf("didn't run %q", want)
		}
	}
	if f.ran("shop-api") || f.ran("cron.d/paasout-shop*") || f.ran("down --remove-orphans -v") || f.ran("rm -rf /opt/paasout/backups/shop\n") {
		t.Errorf("removed too much: %q", f.scripts)
	}
	text := out.Text()
	for _, want := range []string{"Docker volume paasout-shop_db_data", "/opt/paasout/apps/shop/generated.env", "/opt/paasout/apps/shop/dokku-services", "1 backup dump in /opt/paasout/backups/shop/dumps"} {
		if !strings.Contains(text, want) {
			t.Errorf("result doesn't say %q:\n%s", want, text)
		}
	}
	if s, _ := state.FindServer("apps-1"); strings.Join(s.Apps, ",") != "shop-api" {
		t.Errorf("inventory %v", s.Apps)
	}
	// The approval was used up.
	if _, err := Remove(ctx, e, "apps-1", "shop", false, nil, gate); commands.AsError(err).Code != "NEEDS_APPROVAL" {
		t.Errorf("approval reused: %v", err)
	}

	// --delete-data: volumes, backups and the directory go, and the cutover mark with them.
	_ = state.Mark(CutoverKey("apps-1", "shop"))
	approve(true)
	f.scripts = nil
	out, err = Remove(ctx, e, "apps-1", "shop", true, nil, gate)
	if err != nil {
		t.Fatal(err)
	}
	if !f.ran("down --remove-orphans -v") || !f.ran("rm -rf /opt/paasout/apps/shop /opt/paasout/backups/shop\n") || len(out.Kept) != 0 || !strings.Contains(out.Text(), "Its data was deleted too.") {
		t.Errorf("delete data: %q %s", f.scripts, out.Text())
	}
	if state.Marked(CutoverKey("apps-1", "shop")) {
		t.Error("the cutover mark stayed")
	}

	// A runtime failure keeps the approval for the retry, and the app in the inventory.
	approve(false)
	_ = state.AddApp("apps-1", "shop")
	f.fail = "docker compose -p"
	if _, err = Remove(ctx, e, "apps-1", "shop", false, nil, gate); commands.AsError(err).Code != "REMOVE_FAILED" {
		t.Fatalf("%v", err)
	}
	if exists, _ := state.ApprovedFor(RemoveKey("apps-1", "shop"), "x"); !exists {
		t.Error("a failed removal used up the approval")
	}
	if s, _ := state.FindServer("apps-1"); !strings.Contains(strings.Join(s.Apps, ","), "shop,") {
		t.Errorf("inventory %v", s.Apps)
	}
}

// An app without databases has an empty generated.env: remove takes its whole directory. One with
// databases keeps only the files a later deploy needs to use them again.
func TestRemoveKeepsOnlyTheDatabaseFiles(t *testing.T) {
	for _, tc := range []struct{ env, services, left string }{
		{"", "", ""},
		{"DB_PASSWORD=x\n", "", "generated.env"},
		{"", "redis shop-cache\n", "dokku-services"},
		{"DB_PASSWORD=x\n", "redis shop-cache\n", "dokku-services generated.env"},
	} {
		dir := filepath.Join(t.TempDir(), "app")
		os.MkdirAll(filepath.Join(dir, "src"), 0o755)
		os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("x"), 0o644)
		os.WriteFile(filepath.Join(dir, "generated.env"), []byte(tc.env), 0o600)
		if tc.services != "" {
			os.WriteFile(filepath.Join(dir, "dokku-services"), []byte(tc.services), 0o644)
		}
		out, err := exec.Command("bash", "-c", "set -e\n"+keepDatabaseFiles(dir)).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var left []string
		entries, err := os.ReadDir(dir)
		for _, e := range entries {
			left = append(left, e.Name())
			if !strings.Contains(string(out), "PAASOUT_KEPT "+e.Name()+"\n") {
				t.Errorf("%s stayed without saying so: %q", e.Name(), out)
			}
		}
		if strings.Join(left, " ") != tc.left || os.IsNotExist(err) != (tc.left == "") {
			t.Errorf("%+v: left %v (%v)", tc, left, err)
		}
	}
}

// PaaSOut's cron files for one app never share a path with another app's: an app named
// backup-shop or shop-autodeploy must not own shop's backup or deploy-on-push file, or deploying
// or removing one deletes the other's.
func TestCronFilesNeverCollide(t *testing.T) {
	files := func(app string) []string {
		return []string{"/etc/cron.d/paasout-" + app, compose.AutodeployCronFile(app), backup.CronPath(app)}
	}
	owner := map[string]string{}
	for _, app := range []string{"shop", "backup-shop", "shop-backup", "shop-autodeploy", "autodeploy-shop", "backup", "autodeploy"} {
		for _, f := range files(app) {
			if other, ok := owner[f]; ok {
				t.Errorf("%s is a cron file of both %s and %s", f, other, app)
			}
			owner[f] = app
		}
	}
}

// remove turns the app's cron jobs off before anything else, then waits for a deploy in progress
// (deploy on push holds deploy.lock) before the runtime removes the containers, so a deploy can't
// bring the app back. A deploy that outlasts the wait stops the removal, saying so.
func TestRemoveStopsDeploysFirst(t *testing.T) {
	setup(t)
	f := &removeServer{manifest: `{"app":"shop","runtime":"compose"}`}
	connect = func(string) interface {
		runtimes.Server
		Output(ctx context.Context, script string) (string, error)
		WaitReachable(ctx context.Context, every time.Duration) error
	} {
		return f
	}
	_ = state.SaveServer(state.Server{Name: "apps-1", Host: "root@203.0.113.5", Address: "203.0.113.5", Provider: "ssh", Apps: []string{"shop"}})
	e, _ := testEnv()
	yes := func(Binding) error { return nil }
	at := func(substr string) int {
		for i, s := range f.scripts {
			if strings.Contains(s, substr) {
				return i
			}
		}
		return -1
	}
	if _, err := Remove(context.Background(), e, "apps-1", "shop", false, nil, yes); err != nil {
		t.Fatal(err)
	}
	cron, autodeploy, backups := at("rm -f /etc/cron.d/paasout-shop "), at(compose.AutodeployCronFile("shop")), at(backup.CronPath("shop"))
	lock, down := at("deploy.lock"), at("docker compose -p")
	if cron < 0 || autodeploy < 0 || backups < 0 || lock < 0 || down < 0 {
		t.Fatalf("cron %d, autodeploy %d, backup %d, lock %d, down %d: %q", cron, autodeploy, backups, lock, down, f.scripts)
	}
	if cron > lock || autodeploy > lock || backups > lock || lock > down {
		t.Errorf("want the cron files gone, then the deploy lock, then the containers: cron %d, autodeploy %d, backup %d, lock %d, down %d", cron, autodeploy, backups, lock, down)
	}

	f.busy, f.scripts = true, nil
	_ = state.AddApp("apps-1", "shop")
	_, err := Remove(context.Background(), e, "apps-1", "shop", false, nil, yes)
	ce := commands.AsError(err)
	if ce == nil || ce.Code != "DEPLOY_IN_PROGRESS" || !strings.Contains(ce.Message, "deploy") || !strings.Contains(ce.Hint, "remove again") {
		t.Fatalf("a deploy outlasting the wait: %v", err)
	}
	if at("docker compose -p") >= 0 || at("find . -mindepth 1") >= 0 {
		t.Errorf("removed the app while a deploy ran: %q", f.scripts)
	}
	if s, _ := state.FindServer("apps-1"); len(s.Apps) != 1 {
		t.Errorf("inventory %v", s.Apps)
	}
}
