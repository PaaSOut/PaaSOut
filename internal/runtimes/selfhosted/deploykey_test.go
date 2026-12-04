package selfhosted

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/paasout/paasout/internal/runtimes/selfhosted/fake"
)

// fakeGitHub lists the given keys and answers POST /keys with status and body.
func fakeGitHub(t *testing.T, keys string, status int, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = w.Write([]byte(keys))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

// GitHub answers 422 both for a key that's already there and for refusals such as an organisation
// that turned deploy keys off. Only the first is fine: the second must stop the deploy with
// GitHub's reason, not surface later as "Permission denied (publickey)" in the build log.
func TestDeployKeyRefusedIsAnError(t *testing.T) {
	ts := fakeGitHub(t, `[]`, 422, `{"message":"Validation Failed","errors":[{"resource":"PublicKey","code":"custom","message":"Deploy keys are disabled for this repository"}]}`)
	defer ts.Close()
	old := GitHubAPI
	GitHubAPI = ts.URL
	defer func() { GitHubAPI = old }()
	err := AddGitHubDeployKey(context.Background(), fake.New(), "tok-abcdef", "acme/shop", "paasout", "ssh-ed25519 AAAAkey paasout")
	if err == nil {
		t.Fatal("a refused deploy key was treated as added")
	}
	for _, want := range []string{"Deploy keys are disabled for this repository", "acme/shop"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "tok-abcdef") {
		t.Error("the token is in the error")
	}
}

func TestDeployKeyAlreadyThereIsFine(t *testing.T) {
	ts := fakeGitHub(t, `[{"key":"ssh-ed25519 AAAAkey"}]`, 422, `{"message":"Validation Failed","errors":[{"message":"key is already in use"}]}`)
	defer ts.Close()
	old := GitHubAPI
	GitHubAPI = ts.URL
	defer func() { GitHubAPI = old }()
	if err := AddGitHubDeployKey(context.Background(), fake.New(), "tok", "acme/shop", "paasout", "ssh-ed25519 AAAAkey paasout"); err != nil {
		t.Fatal(err)
	}
}

// GitHub lists validation errors as an array of objects; their messages carry the real reason.
func TestErrorMessageReadsGitHubErrorArray(t *testing.T) {
	got := errorMessage([]byte(`{"message":"Validation Failed","errors":[{"resource":"PublicKey","code":"custom","message":"Deploy keys are disabled for this repository"}]}`))
	if !strings.Contains(got, "Deploy keys are disabled for this repository") {
		t.Errorf("%q", got)
	}
}
