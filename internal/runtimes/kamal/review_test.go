package kamal

import (
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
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
