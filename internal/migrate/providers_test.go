package migrate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/providers/hetzner"
	"github.com/hillelcoren/paasout/internal/providers/lightsail"
	"github.com/hillelcoren/paasout/internal/providers/linode"
	"github.com/hillelcoren/paasout/internal/providers/scaleway"
	"github.com/hillelcoren/paasout/internal/providers/vultr"
)

// TestPlanNewOnEachProvider plans --new on every provider through a fake of its size listing
// (the only API call planning makes) and checks the server PaaSOut would create.
func TestPlanNewOnEachProvider(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		handler http.HandlerFunc
		with    func(url string) providers.Provider
		region  string
		size    string
		usd     float64
		price   string
		user    string
	}{
		{
			name: "hetzner", env: map[string]string{"HCLOUD_TOKEN": "t"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				price := func(loc, net string) map[string]any {
					return map[string]any{"location": loc, "price_monthly": map[string]string{"net": net, "gross": net}}
				}
				json.NewEncoder(w).Encode(map[string]any{"server_types": []map[string]any{
					{"name": "cx23", "cores": 2, "memory": 4, "disk": 40, "cpu_type": "shared", "architecture": "x86", "deprecation": nil,
						"prices": []any{price("fsn1", "3.4900")}, "locations": []any{map[string]any{"name": "fsn1", "available": true}}},
					{"name": "cpx22", "cores": 2, "memory": 4, "disk": 80, "cpu_type": "shared", "architecture": "x86", "deprecation": nil,
						"prices": []any{price("ash", "7.9900")}, "locations": []any{map[string]any{"name": "ash", "available": true}}},
				}, "meta": map[string]any{"pagination": map[string]any{"page": 1, "next_page": nil}}})
			},
			with:   func(u string) providers.Provider { return hetzner.Provider{BaseURL: u} },
			region: "ash", size: "cpx22", usd: 9.27, price: "about $9.27/month (billed in EUR)", user: "root",
		},
		{
			name: "vultr", env: map[string]string{"VULTR_API_KEY": "t"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"plans": []map[string]any{
					{"id": "vc2-1c-2gb", "vcpu_count": 1, "ram": 2048, "disk": 55, "monthly_cost": 10, "type": "vc2", "locations": []string{"ewr"}},
					{"id": "vc2-2c-4gb", "vcpu_count": 2, "ram": 4096, "disk": 80, "monthly_cost": 20, "type": "vc2", "locations": []string{"ewr"}},
				}, "meta": map[string]any{"total": 2, "links": map[string]string{"next": "", "prev": ""}}})
			},
			with:   func(u string) providers.Provider { return vultr.Provider{BaseURL: u} },
			region: "ewr", size: "vc2-2c-4gb", usd: 20, price: "$20.00/month", user: "root",
		},
		{
			name: "linode", env: map[string]string{"LINODE_TOKEN": "t"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
					{"id": "g6-standard-1", "class": "standard", "memory": 2048, "vcpus": 1, "disk": 51200, "price": map[string]any{"monthly": 12}, "successor": nil},
					{"id": "g6-standard-2", "class": "standard", "memory": 4096, "vcpus": 2, "disk": 81920, "price": map[string]any{"monthly": 24}, "successor": nil},
				}, "page": 1, "pages": 1, "results": 2})
			},
			with:   func(u string) providers.Provider { return linode.Provider{BaseURL: u} },
			region: "us-east", size: "g6-standard-2", usd: 24, price: "$24.00/month", user: "root",
		},
		{
			name: "lightsail", env: map[string]string{"AWS_ACCESS_KEY_ID": "AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_REGION": ""},
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Amz-Target") != "Lightsail_20161128.GetBundles" {
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Type", "application/x-amz-json-1.1")
				json.NewEncoder(w).Encode(map[string]any{"bundles": []map[string]any{
					{"bundleId": "small_3_0", "price": 12, "ramSizeInGb": 2, "cpuCount": 2, "diskSizeInGb": 60, "isActive": true, "supportedPlatforms": []string{"LINUX_UNIX"}, "publicIpv4AddressCount": 1},
					{"bundleId": "medium_3_0", "price": 24, "ramSizeInGb": 4, "cpuCount": 2, "diskSizeInGb": 80, "isActive": true, "supportedPlatforms": []string{"LINUX_UNIX"}, "publicIpv4AddressCount": 1},
				}})
			},
			with:   func(u string) providers.Provider { return lightsail.Provider{BaseURL: u} },
			region: "us-east-1a", size: "medium_3_0", usd: 24, price: "$24.00/month", user: "ubuntu",
		},
		{
			name: "scaleway", env: map[string]string{"SCW_SECRET_KEY": "t", "SCW_DEFAULT_PROJECT_ID": "11111111-2222-3333-4444-555555555555"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				types := map[string]any{}
				if strings.Contains(r.URL.Path, "/zones/fr-par-1/") {
					types = map[string]any{
						"DEV1-S": map[string]any{"monthly_price": 6.42, "ncpus": 2, "ram": 2 << 30, "arch": "x86_64"},
						"DEV1-M": map[string]any{"monthly_price": 12.41, "ncpus": 3, "ram": 4 << 30, "arch": "x86_64"},
					}
				}
				w.Header().Set("X-Total-Count", "2")
				json.NewEncoder(w).Encode(map[string]any{"servers": types})
			},
			with:   func(u string) providers.Provider { return scaleway.Provider{BaseURL: u} },
			region: "fr-par-1", size: "DEV1-M", usd: 14.40, price: "about $14.40/month (billed in EUR)", user: "root",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setup(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			api := httptest.NewServer(tc.handler)
			t.Cleanup(api.Close)
			getProvider = func(name string) (providers.Provider, bool) {
				if name == tc.name {
					return tc.with(api.URL), true
				}
				return providers.Get(name)
			}
			t.Cleanup(func() { getProvider = providers.Get })
			key := filepath.Join(t.TempDir(), "id.pub")
			_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop\n"), 0o600)

			b, err := BuildPlan(context.Background(), Inputs{Source: laravel, New: true, Provider: tc.name, Server: "apps-1", SSHKey: key, EnvFile: envFile(t, laravelEnv)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			p := b.Plan
			if p.Target.Provider != tc.name || p.Target.Region != tc.region || p.Target.Size != tc.size || p.Target.MonthlyUSD != tc.usd || p.Target.SSHUser != tc.user || !p.Target.New {
				t.Errorf("target %+v", p.Target)
			}
			if ids := actionIDs(p); ids != "ssh-key,create-server,edge,upload,deploy,deploy-on-push" {
				t.Errorf("actions %s", ids)
			}
			create := p.Actions[1]
			want := tc.size + " in " + tc.region + ", " + tc.price
			if create.Effect != commands.EffectCostsMoney || !strings.Contains(create.Title, want) || !strings.Contains(create.Detail, "Ubuntu 24.04") {
				t.Errorf("create action %q (want %q)", create.Title, want)
			}
		})
	}
}
