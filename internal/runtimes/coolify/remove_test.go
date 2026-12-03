package coolify

import (
	"context"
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

func TestRemoveFromFakeCoolify(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	rec := record(t, b)
	spec := rec.Spec
	// A persistent volume (model.VolumeName) on the first application.
	spec.Applications[0].Volumes = []selfhosted.Volume{{Name: b.App + "--uploads", Path: "/app/uploads"}}
	if len(spec.Databases) == 0 {
		t.Fatal("the fixture has no database")
	}
	for _, deleteData := range []bool{false, true} {
		fc := &fakeCoolify{t: t, envs: map[string]map[string]string{}, tasks: map[string][]map[string]any{}, deploys: map[string]int{}}
		fc.projects = []map[string]any{{"uuid": "proj1", "name": spec.Project}}
		for _, a := range spec.Applications {
			fc.apps = append(fc.apps, map[string]any{"uuid": "app-" + a.Name, "name": a.Name, "environment_id": 7})
			// The same name in another project's environment: another app's.
			fc.apps = append(fc.apps, map[string]any{"uuid": "other-" + a.Name, "name": a.Name, "environment_id": 8})
		}
		for _, db := range spec.Databases {
			fc.dbs = append(fc.dbs, map[string]any{"uuid": "db-" + db.Name, "name": db.Name, "environment_id": 7})
			fc.dbs = append(fc.dbs, map[string]any{"uuid": "otherdb-" + db.Name, "name": db.Name, "environment_id": 8})
		}
		var mu sync.Mutex
		var deletes []string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				mu.Lock()
				deletes = append(deletes, strings.TrimPrefix(r.URL.RequestURI(), "/api/v1"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"message":"Deletion request queued."}`))
				return
			}
			fc.ServeHTTP(w, r)
		}))
		srv := fake.New()
		ctx := context.Background()
		_ = srv.Upload(ctx, TokenPath, []byte("1|coolifytokenvalue\n"), 0o600)
		_ = srv.Upload(ctx, b.Dir+"/"+RecordFile, selfhosted.JSON(rec), 0o644)
		d := &runtimes.Deployment{Server: srv, Bundle: &runtimes.Bundle{App: b.App, Dir: b.Dir}, Settings: map[string]string{"COOLIFY_URL": ts.URL}, Output: io.Discard}
		kept, err := Runtime{}.Remove(ctx, d, deleteData)
		ts.Close()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{}
		for _, a := range spec.Applications {
			want = append(want, "/applications/app-"+a.Name+map[bool]string{false: "?delete_volumes=false", true: "?delete_volumes=true"}[deleteData]+"&delete_connected_networks=false")
		}
		if deleteData {
			for _, db := range spec.Databases {
				want = append(want, "/databases/db-"+db.Name+"?delete_volumes=true&delete_connected_networks=false")
			}
		}
		if strings.Join(deletes, " ") != strings.Join(want, " ") {
			t.Errorf("deleteData %v: deleted %q, want %q", deleteData, deletes, want)
		}
		for _, c := range fc.snapshot() {
			if c.Method != "GET" {
				t.Errorf("changed something else: %s %s", c.Method, c.Path)
			}
		}
		if deleteData != (len(kept) == 0) || (!deleteData && (!strings.Contains(strings.Join(kept, "\n"), "db-"+spec.Databases[0].Name) || !strings.HasPrefix(kept[0], "Persistent storage "+b.App+"--uploads "))) {
			t.Errorf("deleteData %v: kept %q", deleteData, kept)
		}
	}
	// Without the deploy record PaaSOut can't tell which resources are the app's.
	_, err := Runtime{}.Remove(context.Background(), &runtimes.Deployment{Server: fake.New(), Bundle: &runtimes.Bundle{App: "shop", Dir: runtimes.AppDir("shop")}}, true)
	if err == nil || !strings.Contains(err.Error(), "coolify.json isn't on the server") {
		t.Errorf("no record: %v", err)
	}
}
