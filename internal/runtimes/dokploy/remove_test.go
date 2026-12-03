package dokploy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted/fake"
)

func TestRemoveFromFakeDokploy(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	rec := selfhosted.ReadRecord(b, RecordFile)
	spec := rec.Spec
	// A persistent volume (model.VolumeName) on the first application.
	spec.Applications[0].Volumes = []selfhosted.Volume{{Name: b.App + "--uploads", Path: "/app/uploads"}}
	if len(spec.Databases) == 0 {
		t.Fatal("the fixture has no database")
	}
	env := func(prefix string) map[string]any {
		var apps, pgs []any
		for _, a := range spec.Applications {
			apps = append(apps, map[string]any{"name": a.Name, "applicationId": prefix + a.Name})
		}
		for _, d := range spec.Databases {
			pgs = append(pgs, map[string]any{"name": d.Name, "postgresId": prefix + d.Name})
		}
		return map[string]any{"environmentId": prefix + "env", "name": "production", "applications": apps, "postgres": pgs}
	}
	// The app's project, and another app's with the same names inside.
	projects := []any{
		map[string]any{"projectId": "other", "name": "other-app", "environments": []any{env("other-")}},
		map[string]any{"projectId": "p1", "name": spec.Project, "environments": []any{env("mine-")}},
	}
	for _, deleteData := range []bool{false, true} {
		var mu sync.Mutex
		var changes []string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route := strings.TrimPrefix(r.URL.Path, "/api/")
			w.Header().Set("Content-Type", "application/json")
			switch {
			case route == "settings.health":
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			case r.Header.Get("x-api-key") != "dokploykey":
				w.WriteHeader(401)
			case route == "project.all":
				_ = json.NewEncoder(w).Encode(projects)
			case r.Method == "POST":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				changes = append(changes, fmt.Sprintf("%s %v", route, body))
				mu.Unlock()
				_, _ = w.Write([]byte(`true`))
			default:
				w.WriteHeader(404)
			}
		}))
		srv := fake.New()
		ctx := context.Background()
		_ = srv.Upload(ctx, b.Dir+"/"+RecordFile, selfhosted.JSON(rec), 0o644)
		d := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{App: b.App, Dir: b.Dir},
			Settings: map[string]string{"DOKPLOY_URL": ts.URL, "DOKPLOY_API_KEY": "dokploykey"}, Output: io.Discard}
		kept, err := Runtime{}.Remove(ctx, d, deleteData)
		ts.Close()
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, a := range spec.Applications {
			want = append(want, "application.delete map[applicationId:mine-"+a.Name+"]")
		}
		if deleteData {
			for _, db := range spec.Databases {
				want = append(want, "postgres.remove map[postgresId:mine-"+db.Name+"]")
			}
		}
		if strings.Join(changes, "; ") != strings.Join(want, "; ") {
			t.Errorf("deleteData %v: %q, want %q", deleteData, changes, want)
		}
		volumeGone := srv.RanScript("docker volume rm '" + b.App + "--uploads'")
		if volumeGone != deleteData || srv.RanScript("volume rm 'other") {
			t.Errorf("deleteData %v: volume removed %v", deleteData, volumeGone)
		}
		if deleteData != (len(kept) == 0) || (!deleteData && !strings.HasPrefix(kept[0], "Docker volume "+b.App+"--uploads ")) {
			t.Errorf("deleteData %v: kept %q", deleteData, kept)
		}
	}
}
