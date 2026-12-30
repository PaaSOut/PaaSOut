package compose

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
)

// runBash runs a script with bash, stub commands first on PATH. It returns the combined output.
func runBash(t *testing.T, script string, env ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// section returns the lines of s from the first line containing from to the first line after
// it containing to (both included).
func section(t *testing.T, s, from, to string) string {
	t.Helper()
	i := strings.Index(s, from)
	if i < 0 {
		t.Fatalf("no %q in:\n%s", from, s)
	}
	i = strings.LastIndex(s[:i], "\n") + 1
	j := strings.Index(s[i:], to)
	if j < 0 {
		t.Fatalf("no %q after %q in:\n%s", to, from, s)
	}
	j += i + len(to)
	if k := strings.Index(s[j:], "\n"); k >= 0 && !strings.HasSuffix(to, "\n") {
		j += k + 1
	}
	return s[i:j]
}

func genApp(t *testing.T, app *model.App) *runtimes.Bundle {
	t.Helper()
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Finding: deploy.sh wrote the app's Caddyfile in place before `caddy reload`, and after
// promoting the release: routes Caddy rejects stayed on disk (breaking every later reload or
// restart of the shared edge) and the release was already current.
func TestCaddyRoutesValidatedBeforeTheyGoLive(t *testing.T) {
	d := file(t, generate(t, "laravel-multi.yaml"), "deploy.sh")
	for _, l := range strings.Split(d, "\n") {
		if strings.Contains(l, "> Caddyfile") && !strings.Contains(l, "> Caddyfile.new") && !strings.Contains(l, "> Caddyfile.check") {
			t.Errorf("the live Caddyfile is written directly: %s", l)
		}
	}
	validate := strings.Index(d, "caddy validate")
	up := strings.Index(d, "up -d --remove-orphans")
	swap := strings.Index(d, "mv Caddyfile.new Caddyfile")
	promote := strings.Index(d, `echo "PAASOUT_TAG=$TAG"`)
	if validate < 0 || validate > up {
		t.Error("the new routes must be validated against the edge before the new containers start")
	}
	if swap < 0 || swap > promote {
		t.Error("the routes must be live (or the deploy failed) before the release is promoted")
	}
	if !strings.Contains(d, "Caddyfile.prev") {
		t.Error("a reload that fails must restore the previous routes")
	}
}

// Finding: the git token went into git's argv (-c http.extraHeader=...), visible in ps, and to
// whatever host the repo is on.
func TestGitTokenStaysOutOfArgvAndOffOtherHosts(t *testing.T) {
	d := file(t, generate(t, "laravel-multi.yaml"), "deploy.sh")
	fetch := section(t, d, "fetch() {", "\n}\n")
	stub := `git() { printf 'ARGV %s\n' "$*"; env | grep '^GIT_CONFIG' || true; }` + "\n"
	out, err := runBash(t, stub+fetch+"\nfetch /nonexistent/dir https://github.com/acme/app.git main\n", "PAASOUT_GIT_TOKEN=tok-123-secret")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "ARGV") && strings.Contains(l, "Authorization") {
			t.Errorf("the token is on git's command line: %s", l)
		}
	}
	if !strings.Contains(out, "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader") || !strings.Contains(out, "GIT_CONFIG_VALUE_0=Authorization: Basic ") {
		t.Errorf("the token must reach git through its environment, for github.com only:\n%s", out)
	}
	out, _ = runBash(t, stub+fetch+"\nfetch /nonexistent/dir https://github.com/acme/app.git main\nenv | grep -c '^GIT_CONFIG' || true\n", "PAASOUT_GIT_TOKEN=tok")
	if !strings.HasSuffix(strings.TrimSpace(out), "0") {
		t.Errorf("the token's git settings must not outlive the fetch:\n%s", out)
	}
}

// Finding: a static site's build used $GC (the commit) but GC was only set by image builds, so
// an app whose only git build is a static site aborted under `set -u`.
func TestStaticSiteBuildKnowsItsCommit(t *testing.T) {
	app := &model.App{Name: "docs", Components: []model.Component{{Name: "site", Kind: model.KindStaticSite, Build: model.Build{
		Git: &model.GitSource{URL: "https://github.com/acme/docs.git", Repo: "acme/docs", Branch: "main"}, Command: "npm run build"},
		Env: []model.EnvVar{{Key: "RELEASE", Value: "${_self.COMMIT_HASH}", Scope: model.ScopeBuild}}}}}
	d := file(t, genApp(t, app), "deploy.sh")
	build := section(t, d, "fetch src/site-site", "docker run")
	stub := `set -euo pipefail; COMMIT=""; fetch() { :; }; git() { echo 0123456789ab; }; docker() { printf 'ARGV %s\n' "$*"; echo "RELEASE=${RELEASE:-}"; }` + "\n"
	out, err := runBash(t, stub+build)
	if err != nil || !strings.Contains(out, "0123456789ab") {
		t.Errorf("the site's build doesn't get its commit: %v\n%s\n--- script:\n%s", err, out, build)
	}
}

// Finding: secret files (.env with the database passwords) were created with the default umask
// and chmodded afterwards.
func TestEnvFileCreatedPrivate(t *testing.T) {
	d := file(t, generate(t, "node-buildpack.yaml"), "deploy.sh")
	for _, l := range strings.Split(d, "\n") {
		if strings.Contains(l, "> .env") && !strings.Contains(l, "umask 077") {
			t.Errorf(".env is created with the default umask: %s", l)
		}
	}
}

// Finding: build arguments built from generated database passwords went on docker build's
// command line; static-site builds passed values as -e KEY=value.
func TestDerivedBuildValuesStayOffArgv(t *testing.T) {
	d := file(t, generate(t, "ingress-hosts.yaml"), "deploy.sh")
	for _, l := range strings.Split(d, "\n") {
		if (strings.Contains(l, "docker build") || strings.Contains(l, "pack build") || strings.Contains(l, "docker run --rm")) && strings.Contains(l, "$PAASOUT_DB_") {
			t.Errorf("a database password is on a command line: %s", l)
		}
	}
	// The value still reaches the build, from the environment.
	build := section(t, d, "export 'DATABASE_URL=", "docker build")
	stub := `set -euo pipefail; PAASOUT_DB_DB_PASSWORD=pw-generated; PAASOUT_PREVIEW_DOMAIN=p.example; GC=abc; TAG=t; docker() { { printf 'ARGV %s\n' "$*"; echo "VALUE=$DATABASE_URL"; } >&2; }` + "\n"
	out, err := runBash(t, stub+build)
	if err != nil || strings.Contains(strings.Split(out, "\n")[0], "pw-generated") || !strings.Contains(out, "VALUE=mysql://app:pw-generated@db:3306/app") || !strings.Contains(out, "--build-arg DATABASE_URL ") {
		t.Errorf("%v\n%s\n--- script:\n%s", err, out, build)
	}

	app := &model.App{Name: "docs", Databases: []model.Database{{Name: "db", Engine: model.EnginePostgres}},
		Components: []model.Component{{Name: "site", Kind: model.KindStaticSite, Build: model.Build{
			Git: &model.GitSource{URL: "https://github.com/acme/docs.git", Repo: "acme/docs", Branch: "main"}, Command: "npm run build"},
			Env: []model.EnvVar{{Key: "DATABASE_URL", Value: "${db.DATABASE_URL}", Scope: model.ScopeBuild}, {Key: "API_BASE", Value: "https://api.example.test", Scope: model.ScopeBuild}}}}}
	d = file(t, genApp(t, app), "deploy.sh")
	if strings.Contains(d, "-e 'DATABASE_URL=") || !strings.Contains(d, "-e DATABASE_URL ") {
		t.Errorf("a static site's build values holding a password must come from the environment:\n%s", d)
	}
	if !strings.Contains(d, "-e 'API_BASE=https://api.example.test'") {
		t.Errorf("plain values stay as they were:\n%s", d)
	}
}

type localServer struct{ path string }

func (s localServer) Run(_ context.Context, script string, out io.Writer) error {
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+s.path+":"+os.Getenv("PATH"))
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}
func (localServer) Upload(context.Context, string, []byte, uint32) error { return nil }
func (localServer) Host() string                                         { return "root@localhost" }

// Finding: Stop and Restart skipped only Postgres and MySQL, so Redis, Valkey and Mongo were
// stopped, and with nothing to skip `docker compose stop` (no services) stopped everything.
func TestStopLeavesEveryDatabaseRunning(t *testing.T) {
	dir := t.TempDir()
	stub := "#!/bin/sh\nif [ \"$2\" = config ]; then printf '%s\\n' $SERVICES; elif [ \"$1\" = ps ]; then :; else echo \"$*\" >> " + dir + "/calls; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		dbs      []model.Database
		services string
		want     string // the compose command, "" for none
	}{
		{"redis and postgres", []model.Database{{Name: "db", Engine: model.EnginePostgres}, {Name: "cache", Engine: model.EngineRedis}, {Name: "docs", Engine: model.EngineMongo}}, "db cache docs web", "compose stop web"},
		{"only a cache", []model.Database{{Name: "cache", Engine: model.EngineValkey}}, "cache", ""},
	} {
		comps := []model.Component{{Name: "web", Kind: model.KindService, HTTPPort: 80, Build: model.Build{Image: &model.ImageRef{Repository: "web"}}}}
		if tc.want == "" {
			comps = nil
		}
		b := genApp(t, &model.App{Name: "x", Databases: tc.dbs, Components: comps})
		b.Dir = t.TempDir()
		_ = os.Remove(filepath.Join(dir, "calls"))
		var out bytes.Buffer
		t.Setenv("SERVICES", tc.services)
		if err := (Runtime{}).Stop(context.Background(), &runtimes.Deployment{Server: localServer{dir}, Bundle: b, Output: &out}); err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, out.String())
		}
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		if strings.TrimSpace(string(calls)) != tc.want {
			t.Errorf("%s: ran %q, want %q", tc.name, strings.TrimSpace(string(calls)), tc.want)
		}
	}
}

// Finding: hostnames were <app>-<component>, so apps "blog" (component "main-web") and
// "blog-main" (component "web") answered to the same name on the server-wide network, and
// the edge sent one app's traffic to the other.
func TestHostnamesDontCollideAcrossApps(t *testing.T) {
	web := func(name string) model.Component {
		return model.Component{Name: name, Kind: model.KindService, HTTPPort: 80, Build: model.Build{Image: &model.ImageRef{Repository: "w"}}}
	}
	blog := genApp(t, &model.App{Name: "blog", Components: []model.Component{web("main-web")}})
	blogMain := genApp(t, &model.App{Name: "blog-main", Components: []model.Component{web("web")}})
	up := func(b *runtimes.Bundle) string {
		c := file(t, b, "Caddyfile.tmpl")
		i := strings.Index(c, "reverse_proxy ")
		return strings.Fields(c[i:])[1]
	}
	if up(blog) == up(blogMain) {
		t.Errorf("both apps' edge routes go to %s", up(blog))
	}
	// Images too: one app's deploy would retag (and clean up) the other's.
	image := func(b *runtimes.Bundle) string {
		c := file(t, b, "compose.yml")
		i := strings.Index(c, "image: ")
		return strings.Fields(c[i:])[1]
	}
	if image(blog) == image(blogMain) {
		t.Errorf("both apps build %s", image(blog))
	}
}

// A private service (Render's pserv) must never become the public site.
func TestPrivateServiceIsNotTheSite(t *testing.T) {
	app := &model.App{Name: "acme", Components: []model.Component{
		{Name: "internal", Kind: model.KindService, HTTPPort: 9000, Private: true, Build: model.Build{Image: &model.ImageRef{Repository: "i"}}},
		{Name: "web", Kind: model.KindService, HTTPPort: 3000, Build: model.Build{Image: &model.ImageRef{Repository: "w"}}},
	}}
	caddy := file(t, genApp(t, app), "Caddyfile.tmpl")
	if strings.Contains(caddy, "internal:9000") || !strings.Contains(caddy, "web:3000") {
		t.Errorf("the private service is served publicly:\n%s", caddy)
	}
}
