package digitalocean

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/sources"
)

const liveID = "4f6c71e2-1e90-4762-9fee-6cc4a0a9f2cf"

// fakeDO serves the documented App Platform responses from testdata.
func fakeDO(t *testing.T) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "digitalocean", "api-app.json"))
	if err != nil {
		t.Fatal(err)
	}
	var one struct {
		App json.RawMessage `json:"app"`
	}
	if err := json.Unmarshal(data, &one); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(401)
			w.Write([]byte(`{"id":"unauthorized","message":"Unable to authenticate you."}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/apps":
			w.Write([]byte(`{"apps":[` + string(one.App) + `],"links":{},"meta":{"total":1}}`))
		case "/v2/apps/" + liveID:
			w.Write(data)
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"id":"not_found","message":"The resource you were accessing could not be found."}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAPIContract(t *testing.T) {
	t.Setenv("DIGITALOCEAN_TOKEN", "test-token")
	src := API{BaseURL: fakeDO(t).URL}
	app := adaptertest.Source(t, src, "do:"+liveID, "EV[1:c2VjcmV0:bm90LWEtcmVhbC1zZWNyZXQ=]", "EV[1:ZGJwYXNz:b3RoZXItc2VjcmV0]")
	if app.Source.Kind != Kind || app.Source.ID != liveID || app.Extra["live"] != "1" {
		t.Errorf("origin/live: %+v %v", app.Source, app.Extra)
	}
	// Where a component left on App Platform (--keep) answers: the ondigitalocean.app URL, not
	// the custom domain that moves.
	if app.Extra["platform_url"] != "https://acme-live-x7k2p.ondigitalocean.app" {
		t.Errorf("platform url %q", app.Extra["platform_url"])
	}
	if app.Extra["vpc"] != "c22d8f48-4bc4-49f5-8ca0-58e7164427ac" || !app.HasEnv("CONSOLE_ONLY_FLAG") {
		t.Errorf("the live spec's VPC and console envs must be read: %v", app.Extra)
	}
	for _, e := range app.AllEnv() {
		if e.Secret && e.FromSource {
			t.Errorf("%s: App Platform never returns secret values, so it can't be FromSource", e.Key)
		}
	}
	if got := strings.Join(app.SecretNames(), ","); got != "APP_KEY,DB_PASSWORD" {
		t.Errorf("secrets: %s", got)
	}
	if len(app.Domains) != 1 || app.Domains[0].Name != "shop.example.com" {
		t.Errorf("domains: %+v", app.Domains)
	}
	if _, ok := sources.Source(src).(sources.SecretReader); ok {
		t.Error("the DO API source can't read secret values")
	}
	if _, err := (compose.Runtime{}).Generate(app, runtimes.Options{}); err != nil {
		t.Errorf("compose can't generate the app: %v", err)
	}
}

func TestAPIByName(t *testing.T) {
	t.Setenv("DIGITALOCEAN_TOKEN", "test-token")
	src := API{BaseURL: fakeDO(t).URL}
	app, err := src.Load(context.Background(), "do:acme-live")
	if err != nil || app.Source.ID != liveID {
		t.Fatalf("by name: %v %+v", err, app)
	}
	if _, err := src.Load(context.Background(), "do:acme-missing"); err == nil {
		t.Error("an unknown name must fail")
	}
}

func TestAPIList(t *testing.T) {
	t.Setenv("DIGITALOCEAN_TOKEN", "test-token")
	apps, err := API{BaseURL: fakeDO(t).URL}.List(context.Background())
	if err != nil || len(apps) != 1 {
		t.Fatalf("list: %v %+v", err, apps)
	}
	if a := apps[0]; a.Ref != "do:"+liveID || a.Name != "acme-live" || !strings.Contains(a.Detail, "nyc") || !strings.Contains(a.Detail, "https://shop.example.com") {
		t.Errorf("app ref: %+v", a)
	}
}

func TestAPITokenErrors(t *testing.T) {
	srv := fakeDO(t)
	t.Setenv("DIGITALOCEAN_TOKEN", "")
	t.Setenv("DIGITALOCEAN_ACCESS_TOKEN", "")
	if _, err := (API{BaseURL: srv.URL}).Load(context.Background(), "do:"+liveID); err == nil || !strings.Contains(err.Error(), "DIGITALOCEAN_TOKEN") {
		t.Errorf("missing token: %v", err)
	}
	t.Setenv("DIGITALOCEAN_TOKEN", "wrong")
	_, err := API{BaseURL: srv.URL}.Load(context.Background(), "do:"+liveID)
	if err == nil || !strings.Contains(err.Error(), "DIGITALOCEAN_TOKEN") || !strings.Contains(err.Error(), "401") {
		t.Errorf("refused token: %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Error("the token leaked into the error")
	}
}

func TestSpecFileSkipsRenderBlueprint(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "blueprint.yaml")
	os.WriteFile(p, []byte("services:\n  - type: web\n    name: acme\n    runtime: node\n"), 0o644)
	if (specFile{}).Match(p) {
		t.Error("a Render Blueprint must not match the App Platform spec source")
	}
	if !(specFile{}).Match(filepath.Join("..", "..", "..", "testdata", "digitalocean", "node-buildpack.yaml")) {
		t.Error("App Platform specs must still match")
	}
}
