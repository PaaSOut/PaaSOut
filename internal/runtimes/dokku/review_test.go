package dokku

import (
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Finding: the git token's header went to any git host; it's a GitHub token.
func TestGitTokenOnlyForGitHub(t *testing.T) {
	d := file(t, generate(t, "laravel-multi.yaml"), "deploy.sh")
	if !strings.Contains(d, "GIT_CONFIG_KEY_0="+runtimes.GitHubHeaderKey) || strings.Contains(d, "GIT_CONFIG_KEY_0=http.extraHeader") {
		t.Errorf("the token's header must be scoped to github.com:\n%s", d)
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
