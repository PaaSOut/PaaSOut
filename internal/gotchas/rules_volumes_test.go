package gotchas

import (
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
)

// findings returns the findings of one rule with a severity ("" for any).
func findings(fs []Finding, rule string, sev Severity) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.Rule == rule && (sev == "" || f.Severity == sev) {
			out = append(out, f)
		}
	}
	return out
}

func TestVolumeFindings(t *testing.T) {
	for _, c := range []struct {
		rule, runtime string
		app           *model.App
		mounted       string // in the Info
		export        string // in the Warning's Fix
		restore       string
	}{
		{"render-persistent-disks", "compose", renderFixture(t, "acme-blog"), "blog: /var/data (Docker volume acme-blog--uploads)",
			"ssh <blog's Render SSH address> 'tar cz -C /var/data .' > uploads.tgz",
			"ssh root@<server> 'docker run --rm -i -v acme-blog--uploads:/v alpine tar xz -C /v' < uploads.tgz"},
		{"fly-volumes", "kamal", flyToml(t, "acme-api"), "web: /rails/storage (directory /opt/paasout/volumes/acme-api/acme-storage)",
			"fly ssh console -a acme-api -s -C 'tar cz -C /rails/storage .' > acme-storage.tgz",
			"ssh root@<server> 'mkdir -p /opt/paasout/volumes/acme-api/acme-storage && tar xz -C /opt/paasout/volumes/acme-api/acme-storage' < acme-storage.tgz"},
		{"railway-volumes", "dokku", railwaySnapshot(t), "web: /app/uploads (directory /var/lib/dokku/data/storage/acme-store--uploads)",
			"railway ssh --service web -- sh -c 'tar cz -C /app/uploads . | base64' | tr -d '\\r' | base64 -d > uploads.tgz",
			"tar xz -C /var/lib/dokku/data/storage/acme-store--uploads' < uploads.tgz"},
		{"compose-volumes", "coolify", composeFixture(t, "acme-shop/compose.yaml"), "web: /app/uploads (Docker volume acme-shop--uploads)",
			"docker run --rm -v acme-shop_uploads:/v alpine tar cz -C /v . > uploads.tgz",
			"docker run --rm -i -v acme-shop--uploads:/v alpine tar xz -C /v' < uploads.tgz"},
	} {
		fs := Check(Input{App: c.app, Runtime: c.runtime})
		info, warn := findings(fs, c.rule, Info), findings(fs, c.rule, Warning)
		if len(info) != 1 || !info[0].Handled || len(warn) == 0 {
			t.Fatalf("%s: want a handled Info and a Warning: %+v", c.rule, findings(fs, c.rule, ""))
		}
		if !strings.Contains(info[0].Detail, c.mounted) {
			t.Errorf("%s: %q lacks %q", c.rule, info[0].Detail, c.mounted)
		}
		if !strings.Contains(warn[0].Detail, "start empty") || !strings.Contains(warn[0].Fix, c.export) || !strings.Contains(warn[0].Fix, c.restore) {
			t.Errorf("%s: the copy commands are missing:\n%s\nwant %q and %q", c.rule, warn[0].Fix, c.export, c.restore)
		}
		// With --skip volumes: nothing is mounted, and files written there are lost.
		skipped := findings(Check(Input{App: c.app, Runtime: c.runtime, Skip: []string{"volumes"}}), c.rule, "")
		if len(skipped) != 1 || skipped[0].Severity != Warning || !strings.Contains(skipped[0].Detail, "lost on every redeploy") {
			t.Errorf("%s skipped: %+v", c.rule, skipped)
		}
	}

	// compose's acme-shop runs two web instances on its uploads volume.
	shop := findings(Check(Input{App: composeFixture(t, "acme-shop/compose.yaml"), Runtime: "compose"}), "compose-volumes", Warning)
	if len(shop) != 2 || !strings.Contains(shop[1].Detail, "web runs 2 instances") {
		t.Errorf("replicas on a volume: %+v", shop)
	}

	// No volumes: none of the rules fire.
	for _, app := range []*model.App{flyToml(t, "minimal"), renderFixture(t, "acme-shop"), composeFixture(t, "images-only/docker-compose.yml")} {
		for _, r := range []string{"fly-volumes", "render-persistent-disks", "compose-volumes"} {
			if fs := findings(Check(Input{App: app, Runtime: "compose"}), r, ""); len(fs) > 0 {
				t.Errorf("%s fired on %s: %+v", r, app.Name, fs)
			}
		}
	}

	// Read-only files from the old host are flagged, not mounted.
	ro := &model.App{Name: "acme", Source: model.Origin{Kind: composeKind}, Extra: map[string]string{"host_files": "web:/etc/nginx/nginx.conf"}}
	if fs := findings(Check(Input{App: ro}), "compose-volumes", ""); len(fs) != 1 || !strings.Contains(fs[0].Detail, "/etc/nginx/nginx.conf") {
		t.Errorf("host files: %+v", fs)
	}
}
