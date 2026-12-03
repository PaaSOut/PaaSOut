package kamal

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

func TestImageVersionShortDigest(t *testing.T) {
	if got := imageVersion("", "sha256:abc"); got != "abc" {
		t.Errorf("%q", got)
	}
	if got := imageVersion("", "sha256:0123456789abcdef0123"); got != "0123456789ab" {
		t.Errorf("%q", got)
	}
	if got := imageVersion("1.2", ""); got != "1.2" {
		t.Errorf("%q", got)
	}
}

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

// Finding: Kamal names an accessory's container <service>-<accessory>, so apps "blog"
// (database "main-db") and "blog-main" (database "db") share blog-main-db; Kamal skips booting
// an accessory whose container exists, so the second app used the first app's database.
func TestNoAccessoryOfAnotherApp(t *testing.T) {
	a, b := dbApp(t, "blog", "main-db"), dbApp(t, "blog-main", "db")
	if a.DBEndpoints["main-db"].Host != b.DBEndpoints["db"].Host {
		t.Fatalf("the names no longer collide: %s, %s", a.DBEndpoints["main-db"].Host, b.DBEndpoints["db"].Host)
	}
	if !strings.Contains(file(t, a, "config/deploy.yml"), "paasout.app: blog") {
		t.Errorf("the accessory isn't labelled with its app:\n%s", file(t, a, "config/deploy.yml"))
	}
	d := file(t, a, "deploy.sh")
	i := strings.Index(d, "# Kamal names each database accessory's container")
	if i < 0 {
		t.Fatalf("deploy.sh doesn't check whose database containers it uses:\n%s", d)
	}
	block := d[i:]
	block = block[:strings.Index(block, "> accessories")+len("> accessories")]
	for _, tc := range []struct {
		name, owner string
		exists      bool
		files       []string
		ok          bool
	}{
		{"another app's container", "blog-main", true, nil, false},
		{"its own container", "blog", true, nil, true},
		{"no container yet", "", false, nil, true},
		{"made by an older PaaSOut for this app (deployed before)", "", true, []string{".version"}, true},
		{"made by an older PaaSOut, recorded", "", true, []string{".version", "accessories"}, true},
		{"unlabelled, and this app was never deployed", "", true, nil, false},
	} {
		dir := t.TempDir()
		for _, f := range tc.files {
			content := "x\n"
			if f == "accessories" {
				content = "blog-main-db\n"
			}
			_ = os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644)
		}
		rc := "0"
		if !tc.exists {
			rc = "1"
		}
		stub := `set -euo pipefail; cd ` + dir + `; APP=blog; fail() { echo "FAIL: $*"; exit 1; }
docker() { [ "$1" = inspect ] && echo "` + tc.owner + `"; return ` + rc + `; }
`
		out, err := exec.Command("bash", "-c", stub+block+"\n").CombinedOutput()
		if tc.ok != (err == nil) {
			t.Errorf("%s: ok=%v: %v\n%s", tc.name, err == nil, err, out)
		}
	}
}

// Finding: .kamal/secrets was created with deploy.sh's umask 022 and chmodded afterwards.
func TestKamalSecretsCreatedPrivate(t *testing.T) {
	d := file(t, generate(t, "laravel-multi.yaml"), "deploy.sh")
	for _, l := range strings.Split(d, "\n") {
		if strings.Contains(l, "> .kamal/secrets") && !strings.Contains(l, "umask 077") {
			t.Errorf("the secrets file is created with the default umask: %s", l)
		}
	}
}
