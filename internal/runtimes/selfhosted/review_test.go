package selfhosted

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted/fake"
)

// A private service (Render's pserv) must never become the public site.
func TestPrivateServiceIsNotTheSite(t *testing.T) {
	app := &model.App{Name: "acme", Components: []model.Component{
		{Name: "internal", Kind: model.KindService, HTTPPort: 9000, Private: true, Build: model.Build{Image: &model.ImageRef{Repository: "i"}}},
		{Name: "web", Kind: model.KindService, HTTPPort: 3000, Build: model.Build{Image: &model.ImageRef{Repository: "w"}}},
	}}
	s, err := Build(app, runtimes.Options{}, Options{Platform: "coolify", Title: "Coolify"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range s.Applications {
		if a.Component == "internal" && len(a.Domains) > 0 || a.Component == "web" && len(a.Domains) == 0 {
			t.Errorf("%s: domains %v", a.Component, a.Domains)
		}
	}
}

// Finding: the git token's header went to any git host; it's a GitHub token.
func TestGitHeadsTokenOnlyForGitHub(t *testing.T) {
	srv := fake.New()
	GitHeads(context.Background(), srv, []*Application{{Git: &Git{URL: "https://gitlab.example/acme/app.git", Branch: "main"}}}, "tok")
	if len(srv.Scripts) != 1 || !strings.Contains(srv.Scripts[0], "GIT_CONFIG_KEY_0="+runtimes.GitHubHeaderKey+" ") {
		t.Errorf("the token's header must be scoped to github.com: %q", srv.Scripts)
	}
}

func TestRegistryHost(t *testing.T) {
	for image, want := range map[string]string{"nginx:1.25": "", "library/redis": "", "docker.io/acme/x:1": "",
		"ghcr.io/acme/app:1": "ghcr.io", "registry.digitalocean.com/acme/web": "registry.digitalocean.com", "localhost:5000/x": "localhost:5000"} {
		if got := RegistryHost(image); got != want {
			t.Errorf("%s: %q, want %q", image, got, want)
		}
	}
}

func TestRedactWriterCatchesSplitSecrets(t *testing.T) {
	var out bytes.Buffer
	var shared []string
	w, red := Redacting(&out, func(v ...string) { shared = append(shared, v...) })
	red.Add("p4ssw0rd-generated-on-server")
	w.Write([]byte("DATABASE_URL=postgres://u:p4ssw0rd-gen"))
	w.Write([]byte("erated-on-server@db/app\npartial"))
	w.Flush()
	if strings.Contains(out.String(), "p4ssw0rd") || !strings.Contains(out.String(), "[redacted]") || !strings.Contains(out.String(), "partial") {
		t.Errorf("%q", out.String())
	}
	if len(shared) != 1 {
		t.Errorf("value not passed to the caller's redactor: %v", shared)
	}
}

func TestHostRouteNotClaimedByCatchAll(t *testing.T) {
	app := &model.App{Name: "multi", Domains: []model.Domain{{Name: "api.example.test"}}, Components: []model.Component{
		{Name: "api", Kind: model.KindService, HTTPPort: 4000, Build: model.Build{Image: &model.ImageRef{Repository: "api"}}, Routes: []model.Route{{Path: "/", Domain: "api.example.test"}}},
		{Name: "web", Kind: model.KindService, HTTPPort: 3000, Build: model.Build{Image: &model.ImageRef{Repository: "web"}}, Routes: []model.Route{{Path: "/"}}},
	}}
	s, err := Build(app, runtimes.Options{}, Options{Platform: "coolify", Title: "Coolify"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range s.Applications {
		for _, d := range a.Domains {
			if d.Host == "api.example.test" && a.Component != "api" {
				t.Errorf("%s also claims api.example.test", a.Component)
			}
		}
	}
}
