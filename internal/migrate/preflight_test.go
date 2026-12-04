package migrate

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
	"github.com/paasout/paasout/internal/state"
)

// fakeGitHub answers GET /repos/{owner}/{repo}/keys with status and counts the calls.
func fakeGitHub(t *testing.T, status int) (*int, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if r.Method != "GET" || r.URL.Path != "/repos/acme/shop/keys" || r.Header.Get("Authorization") != "Bearer ghp_tokentokentoken" {
			t.Errorf("GitHub got %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == 200 {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by personal access token"})
	}))
	t.Cleanup(gh.Close)
	old := selfhosted.GitHubAPI
	selfhosted.GitHubAPI = gh.URL
	t.Cleanup(func() { selfhosted.GitHubAPI = old })
	return &calls, &mu
}

// The golden test's bug: a token with only Contents: read surfaced on Coolify only after the
// droplet was made and Coolify installed. Apply must stop before it creates or changes anything.
func TestApplyStopsBeforeCreatingWhenGitTokenCantAddDeployKey(t *testing.T) {
	for _, rt := range []string{"coolify", "dokploy"} {
		for _, status := range []int{403, 404} {
			t.Run(rt+"/"+http.StatusText(status), func(t *testing.T) {
				servers, _ := setup(t)
				do, api := fakeDOState(t)
				calls, _ := fakeGitHub(t, status)
				in := Inputs{Source: laravel, Runtime: rt, New: true, Server: "apps-1", SSHKey: useFakeDO(t, api.URL), EnvFile: envFile(t, laravelEnv)}
				b, err := BuildPlan(context.Background(), in, nil)
				if err != nil {
					t.Fatal(err)
				}
				env, evs := testEnv()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second) // a deploy that goes ahead waits for the runtime
				defer cancel()
				_, err = Apply(ctx, env, b)
				if err == nil {
					t.Fatal("apply went ahead")
				}
				ce := env.RedactError(err)
				if ce.Code != "GIT_TOKEN_ACCESS" || ce.Exit != commands.ExitBlocked {
					t.Fatalf("want GIT_TOKEN_ACCESS, got %v", err)
				}
				if *calls != 1 || do.creates != 0 || len(servers) != 0 {
					t.Errorf("GitHub calls %d, droplets created %d, servers touched %d", *calls, do.creates, len(servers))
				}
				if s, _ := state.FindServer("apps-1"); s != nil {
					t.Errorf("a server was saved: %+v", s)
				}
				for _, want := range []string{"acme/shop", fmt.Sprintf("HTTP %d", status)} {
					if !strings.Contains(ce.Message, want) {
						t.Errorf("message lacks %q: %s", want, ce.Message)
					}
				}
				if !strings.Contains(ce.Message, "Nothing was created or changed") ||
					!strings.Contains(ce.Hint, "fine-grained token for acme/shop with Administration: Read and write (and Contents: Read)") ||
					!strings.Contains(ce.Hint, "paasout docs deploy-on-push") ||
					!strings.HasPrefix(ce.RetryCommand, "paasout plan ") || !strings.Contains(ce.RetryCommand, "--runtime "+rt) ||
					!strings.Contains(ce.RetryCommand, "--new") || !strings.Contains(ce.RetryCommand, "--env-file ") {
					t.Errorf("error %+v", ce)
				}
				// The token never shows, even unredacted.
				raw := commands.AsError(err)
				all := raw.Message + raw.Hint + raw.RetryCommand + ce.Message + ce.Hint + ce.RetryCommand
				for _, e := range *evs {
					all += e.Message
				}
				if strings.Contains(all, "ghp_tokentokentoken") {
					t.Errorf("the token leaked: %s", all)
				}
			})
		}
	}
}

// On a server you already run, the check comes before anything runs on it (the runtime's
// install included).
func TestApplyPreflightOnExistingServer(t *testing.T) {
	servers, facts := setup(t)
	facts["root@203.0.113.5"] = readyFacts(8192)
	fakeGitHub(t, 403)
	b, err := BuildPlan(context.Background(), Inputs{Source: laravel, Runtime: "coolify", Host: "root@203.0.113.5", EnvFile: envFile(t, laravelEnv)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, _ := testEnv()
	_, err = Apply(context.Background(), env, b)
	if ce := commands.AsError(err); ce.Code != "GIT_TOKEN_ACCESS" {
		t.Fatalf("want GIT_TOKEN_ACCESS, got %v", err)
	}
	if len(servers) != 0 {
		t.Errorf("apply touched the server: %+v", servers)
	}
}

// A token that can manage the keys, and an answer that settles nothing, let apply go on; so
// do compose (no deploy key) and a plan without a token.
func TestGitTokenPreflightPasses(t *testing.T) {
	for _, status := range []int{200, 500} {
		calls, _ := fakeGitHub(t, status)
		if err := selfhosted.CheckGitHubDeployKeys(context.Background(), "Coolify", "ghp_tokentokentoken", []string{"acme/shop"}); err != nil || *calls != 1 {
			t.Errorf("HTTP %d: %v (calls %d)", status, err, *calls)
		}
	}
	calls, _ := fakeGitHub(t, 403)
	// compose clones with the token itself: no deploy key, nothing to check.
	servers, _ := setup(t)
	do, api := fakeDOState(t)
	in := Inputs{Source: laravel, Runtime: "compose", New: true, Server: "apps-1", SSHKey: useFakeDO(t, api.URL), EnvFile: envFile(t, laravelEnv)}
	b, err := BuildPlan(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	env, _ := testEnv()
	if _, err := Apply(context.Background(), env, b); err != nil || do.creates != 1 || len(servers) == 0 {
		t.Errorf("compose apply: %v (created %d)", err, do.creates)
	}
	// Coolify without a token: nothing to check (a public repo, or the existing behaviour).
	in.Runtime, in.EnvFile, in.Server = "coolify", "", "apps-2"
	b, err = BuildPlan(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	pf, ok := b.Runtime.(runtimes.Preflighter)
	if !ok {
		t.Fatal("coolify has no Preflight")
	}
	if err := pf.Preflight(context.Background(), &runtimes.Deployment{Bundle: b.Bundle, Settings: map[string]string{}}); err != nil {
		t.Errorf("coolify without a token: %v", err)
	}
	if *calls != 0 {
		t.Errorf("GitHub was asked %d times", *calls)
	}
}

func TestPlanCommand(t *testing.T) {
	got := PlanCommand(Inputs{Source: "do:acme shop", Runtime: "coolify", New: true, Server: "apps-1", EnvFile: "/tmp/acme.env", Keep: []string{"web"}, Skip: []string{"backups"}})
	want := "paasout plan 'do:acme shop' --runtime coolify --new --server apps-1 --env-file /tmp/acme.env --keep web --skip backups"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
