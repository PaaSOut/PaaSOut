package selfhosted

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted/fake"
)

func TestGitOf(t *testing.T) {
	for _, c := range []struct{ url, repo, host, ssh string }{
		{"https://github.com/acme/shop.git", "acme/shop", "github.com", "git@github.com:acme/shop.git"},
		{"https://oauth2:tok@gitlab.example.com/team/app", "team/app", "gitlab.example.com", "git@gitlab.example.com:team/app.git"},
		{"git@bitbucket.org:team/app.git", "team/app", "bitbucket.org", "git@bitbucket.org:team/app.git"},
	} {
		g := gitOf(&model.GitSource{URL: c.url, Branch: "main"})
		if g.Repo != c.repo || g.Host != c.host || g.SSHURL() != c.ssh {
			t.Errorf("%s: %+v %s", c.url, g, g.SSHURL())
		}
	}
}

// A job runs in its host application's container, so the volumes it writes to are mounted there.
func TestJobVolumesMountInTheHost(t *testing.T) {
	img := model.Build{Image: &model.ImageRef{Repository: "acme/app"}}
	app := &model.App{Name: "acme", Components: []model.Component{
		{Name: "web", Kind: model.KindService, HTTPPort: 80, Build: img, Volumes: []model.Volume{{Name: "uploads", Path: "/u"}}},
		{Name: "migrate", Kind: model.KindJob, Trigger: model.TriggerPreDeploy, Command: "migrate", Build: img,
			Volumes: []model.Volume{{Name: "uploads", Path: "/u"}, {Name: "sqlite", Path: "/db"}}},
	}}
	s, err := Build(app, runtimes.Options{}, Options{Platform: "acme", Title: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Applications[0].Volumes; len(got) != 2 || got[0] != (Volume{"acme--uploads", "/u"}) || got[1] != (Volume{"acme--sqlite", "/db"}) {
		t.Errorf("web volumes: %+v", got)
	}
}

func TestResolve(t *testing.T) {
	v := &Values{IP: "203.0.113.9", Hostnames: map[string]string{"api": "shop-api-x1"},
		DBs:     map[string]DBInfo{"db": {URL: "postgres://u:p@h:5432/d", Password: "p"}},
		Commits: map[string]string{"https://g/x#main": "abc123"}}
	a := &Application{Name: "shop-web", Component: "web", Git: &Git{URL: "https://g/x", Branch: "main"}}
	got, err := v.Resolve("${paasout:preview_url} ${paasout:host:api} ${paasout:db:db:url} ${paasout:db:db:password} ${paasout:commit} ${KEEP}", a)
	if err != nil || got != "https://shop.203.0.113.9.sslip.io shop-api-x1 postgres://u:p@h:5432/d?sslmode=disable p abc123 ${KEEP}" {
		t.Errorf("%q %v", got, err)
	}
	if _, err := v.Resolve("${paasout:host:nope}", a); err == nil {
		t.Error("unknown host must fail")
	}
	vars, err := v.ResolveEnv(&Application{Name: "shop-web", Component: "web", Env: []Env{{Key: "S", Secret: true}}}, map[string]string{})
	if err == nil || vars != nil {
		t.Error("a missing secret must fail")
	}
}

func TestDotEnvQuote(t *testing.T) {
	for in, want := range map[string]string{"plain": "plain", "a b": "'a b'", "it's": `"it's"`, `'"`: "`'\"`", "": ""} {
		if got, err := dotenvQuote(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := dotenvQuote("'\"`"); err == nil {
		t.Error("every quote kind must fail")
	}
}

func TestAPIErrorsAndSecrets(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-123456" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(422)
		_, _ = w.Write([]byte(`{"message":"Validation failed.","errors":{"name":["required"]}}`))
	}))
	defer ts.Close()
	srv := fake.New()
	a := &API{Server: srv, Platform: "X", Base: ts.URL, Headers: []string{"Authorization: Bearer tok-123456"}}
	err := a.Do(context.Background(), "POST", "/things?x=1", map[string]any{"secret": "body-secret-value"}, nil)
	if !IsStatus(err, 422) || !strings.Contains(err.Error(), "name: [required]") || strings.Contains(err.Error(), "?x=1") {
		t.Errorf("%v", err)
	}
	// The token and body travel base64-encoded inside the script, never in the clear.
	var script bytes.Buffer
	rec := &recorder{Server: srv, script: &script}
	a.Server = rec
	_ = a.Do(context.Background(), "POST", "/things", map[string]any{"secret": "body-secret-value"}, nil)
	if strings.Contains(script.String(), "tok-123456") || strings.Contains(script.String(), "body-secret-value") {
		t.Error("secrets in the script's clear text")
	}
	down := &API{Server: srv, Platform: "X", Base: "http://127.0.0.1:1"}
	if err := down.Do(context.Background(), "GET", "/", nil, nil); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Errorf("%v", err)
	}
}

func TestRetryOnRateLimit(t *testing.T) {
	RetryWait = 10 * time.Millisecond
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n < 3 {
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()
	var out struct{ OK bool }
	a := &API{Server: fake.New(), Platform: "X", Base: ts.URL}
	if err := a.Do(context.Background(), "GET", "/", nil, &out); err != nil || !out.OK || n != 3 {
		t.Errorf("%v %v %d", err, out, n)
	}
}

type recorder struct {
	*fake.Server
	script *bytes.Buffer
}

func (r *recorder) Run(ctx context.Context, script string, out io.Writer) error {
	r.script.WriteString(script)
	return r.Server.Run(ctx, script, out)
}

func TestImageVersion(t *testing.T) {
	for _, c := range []struct {
		engine      model.Engine
		image, want string
	}{
		{model.EnginePostgres, "postgres:16-alpine", "16"},
		{model.EnginePostgres, "postgres:17.2", "17"},
		{model.EnginePostgres, "17.6", "17"},
		{model.EnginePostgres, "postgis/postgis:16-3.4", "16"},
		{model.EnginePostgres, "postgres:latest", ""},
		{model.EnginePostgres, "postgres", ""},
		{model.EnginePostgres, "registry.example.com:5000/postgres", ""},
		{model.EngineMySQL, "mysql:8.4.3", "8.4"},
		{model.EngineMySQL, "mysql:8", "8"},
		{model.EngineMySQL, "mysql:9.1-oracle", "9.1"},
		{model.EngineMySQL, "mysql:8.4@sha256:abc", "8.4"},
	} {
		if got := ImageVersion(c.engine, c.image); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.engine, c.image, got, c.want)
		}
	}
}
