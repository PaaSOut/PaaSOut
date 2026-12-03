package dokku

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

// Finding: the git token's header went to any git host; it's a GitHub token.
func TestGitTokenOnlyForGitHub(t *testing.T) {
	d := file(t, generate(t, "laravel-multi.yaml"), "deploy.sh")
	if !strings.Contains(d, "GIT_CONFIG_KEY_0="+runtimes.GitHubHeaderKey) || strings.Contains(d, "GIT_CONFIG_KEY_0=http.extraHeader") {
		t.Errorf("the token's header must be scoped to github.com:\n%s", d)
	}
}

func dbApp(t *testing.T, name, db string) *runtimes.Bundle {
	t.Helper()
	spec := `name: ` + name + `
services:
  - name: web
    image: { registry_type: DOCKER_HUB, repository: nginx, tag: "1" }
    http_port: 8080
    envs:
      - { key: DATABASE_URL, value: '${` + db + `.DATABASE_URL}' }
databases:
  - { name: ` + db + `, engine: PG, production: false }
`
	app, err := digitalocean.ParseSpec([]byte(spec), name+".yaml")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Runtime{}.Generate(app, runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Finding: Dokku service names are <app>-<db>, so apps "blog" (database "main-db") and
// "blog-main" (database "db") both use the service blog-main-db, and the second app's deploy
// linked the first app's database.
func TestNoLinkToAnotherAppsDatabase(t *testing.T) {
	a, b := dbApp(t, "blog", "main-db"), dbApp(t, "blog-main", "db")
	if a.DBEndpoints["main-db"].Host != b.DBEndpoints["db"].Host {
		t.Fatalf("the names no longer collide: %s, %s", a.DBEndpoints["main-db"].Host, b.DBEndpoints["db"].Host)
	}
	d := file(t, a, "deploy.sh")
	block := d[strings.Index(d, "dsn() {"):]
	block = block[:strings.Index(block, "\ndsn DB_")]
	for _, tc := range []struct {
		name, linked, record string
		ok                   bool
	}{
		{"another app's service", "1", "", false},
		{"already linked to this app (deployed before)", "0", "", true},
		{"created by this app's last deploy, not linked yet", "1", "postgres blog-main-db\n", true},
	} {
		dir := t.TempDir()
		if tc.record != "" {
			_ = os.WriteFile(filepath.Join(dir, "dokku-services"), []byte(tc.record), 0o644)
		}
		stub := `set -euo pipefail; cd ` + dir + `; APP=blog; log() { :; }; plugin() { :; }; fail() { echo "FAIL: $*"; exit 1; }
dokku() { echo "dokku $*" >> calls; case "$1" in *:exists) return 0;; *:linked) return ` + tc.linked + `;; esac; }
`
		out, err := exec.Command("bash", "-c", stub+block+"\n").CombinedOutput()
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		linked := strings.Contains(string(calls), "postgres:link ")
		if tc.ok && (err != nil || (tc.linked == "1" && !linked)) {
			t.Errorf("%s: refused: %v\n%s%s", tc.name, err, out, calls)
		}
		if !tc.ok && (err == nil || linked) {
			t.Errorf("%s: linked another app's database:\n%s%s", tc.name, out, calls)
		}
	}
}

// Finding: the env file for older Dokku was created with deploy.sh's umask 022 and chmodded
// afterwards.
func TestEnvFileCreatedPrivate(t *testing.T) {
	d := file(t, generate(t, "laravel-multi.yaml"), "deploy.sh")
	n := 0
	for _, l := range strings.Split(d, "\n") {
		if strings.Contains(l, "> "+EnvFile("acme-shop")) {
			n++
			if !strings.Contains(l, "umask 077") {
				t.Errorf("the env file is created with the default umask: %s", l)
			}
		}
	}
	if n == 0 {
		t.Fatalf("no env file written:\n%s", d)
	}
}
