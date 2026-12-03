package selfhosted

import (
	"bytes"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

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
