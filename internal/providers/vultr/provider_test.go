package vultr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/providers"
)

func TestContract(t *testing.T) { adaptertest.Provider(t, Provider{}) }

const (
	existingKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop"
	newKey      = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICsldvmsczwFAiVcnh8FaDp4cyGGBg94eJvv4y+oKcm9 other@laptop"
	instanceID  = "cb676a46-66fd-4dfb-b839-443f2e6c0b60"
)

type fake struct {
	mu      sync.Mutex
	created map[string]any
	polls   int
	keyAdds int
}

func instance(id, label string, tags []string, status, power, ip string) map[string]any {
	return map[string]any{"id": id, "label": label, "hostname": label, "tags": tags, "status": status, "power_status": power,
		"server_status": "none", "main_ip": ip, "region": "ewr", "plan": "vc2-2c-4gb", "ram": 4096, "os": "Ubuntu 24.04 LTS x64",
		"os_id": 2284, "default_password": "fake-default-password"}
}

func page(w http.ResponseWriter, key string, items any, next string) {
	json.NewEncoder(w).Encode(map[string]any{key: items, "meta": map[string]any{"total": 1, "links": map[string]string{"next": next, "prev": ""}}})
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/plans", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"error": "Invalid API token.", "status": 401})
			return
		}
		plan := func(id string, cpu, ram, disk int, cost float64, typ string, locs ...string) map[string]any {
			return map[string]any{"id": id, "vcpu_count": cpu, "ram": ram, "disk": disk, "disk_count": 1, "bandwidth": 2048,
				"monthly_cost": cost, "type": typ, "locations": locs}
		}
		if r.URL.Query().Get("cursor") == "bmV4dF9fdmhm" {
			page(w, "plans", []any{
				plan("vhf-2c-4gb", 2, 4096, 128, 24, "vhf", "ewr", "fra"),
				plan("vdc-4c-16gb", 4, 16384, 384, 120, "vdc", "ewr"),
				plan("vc2-4c-8gb", 4, 8192, 160, 40, "vc2", "ewr", "fra"),
			}, "")
			return
		}
		page(w, "plans", []any{
			plan("vc2-1c-1gb", 1, 1024, 25, 5, "vc2", "ewr", "fra"),
			plan("vc2-1c-2gb", 1, 2048, 55, 10, "vc2", "ewr", "fra"),
			plan("vc2-2c-4gb", 2, 4096, 80, 20, "vc2", "ewr", "fra"),
			plan("vc2-2c-2gb", 2, 2048, 65, 15, "vc2"),
		}, "bmV4dF9fdmhm")
	})
	mux.HandleFunc("GET /v2/os", func(w http.ResponseWriter, r *http.Request) {
		page(w, "os", []map[string]any{
			{"id": 1743, "name": "Ubuntu 22.04 LTS x64", "arch": "x64", "family": "ubuntu"},
			{"id": 2284, "name": "Ubuntu 24.04 LTS x64", "arch": "x64", "family": "ubuntu"},
			{"id": 2285, "name": "Ubuntu 24.04 LTS arm64", "arch": "arm64", "family": "ubuntu"},
		}, "")
	})
	mux.HandleFunc("GET /v2/ssh-keys", func(w http.ResponseWriter, r *http.Request) {
		page(w, "ssh_keys", []map[string]any{
			{"id": "3b8066a7-b438-455a-9688-44afc9a3597f", "name": "laptop", "ssh_key": existingKey, "date_created": "2025-01-01T00:00:00+00:00"},
		}, "")
	})
	mux.HandleFunc("POST /v2/ssh-keys", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["ssh_key"] != newKey || body["name"] != "paasout-laptop" {
			t.Errorf("add key body %v", body)
		}
		f.mu.Lock()
		f.keyAdds++
		f.mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"ssh_key": map[string]any{"id": "7a2b5c1e-0d1f-4a8b-9c3d-2e4f6a8b0c1d", "name": body["name"], "ssh_key": newKey}})
	})
	mux.HandleFunc("GET /v2/instances", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tag") != "paasout" {
			t.Errorf("instances listed without the paasout tag: %s", r.URL.RawQuery)
		}
		page(w, "instances", []any{
			instance("11111111-1111-1111-1111-111111111111", "apps-1", []string{}, "active", "running", "203.0.113.7"),
			instance("22222222-2222-2222-2222-222222222222", "apps-1", []string{"paasout"}, "active", "running", "203.0.113.8"),
			instance("33333333-3333-3333-3333-333333333333", "apps-2", []string{"paasout"}, "active", "running", "203.0.113.9"),
		}, "")
	})
	mux.HandleFunc("POST /v2/instances", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.created = body
		f.mu.Unlock()
		w.WriteHeader(202)
		json.NewEncoder(w).Encode(map[string]any{"instance": instance(instanceID, "apps-3", []string{"paasout"}, "pending", "stopped", "0.0.0.0")})
	})
	mux.HandleFunc("GET /v2/instances/"+instanceID, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.polls++
		n := f.polls
		f.mu.Unlock()
		switch {
		case n == 1:
			json.NewEncoder(w).Encode(map[string]any{"instance": instance(instanceID, "apps-3", []string{"paasout"}, "pending", "stopped", "0.0.0.0")})
		case n == 2:
			json.NewEncoder(w).Encode(map[string]any{"instance": instance(instanceID, "apps-3", []string{"paasout"}, "active", "stopped", "192.0.2.42")})
		default:
			json.NewEncoder(w).Encode(map[string]any{"instance": instance(instanceID, "apps-3", []string{"paasout"}, "active", "running", "192.0.2.42")})
		}
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return f, s
}

func testClient(t *testing.T) (*fake, providers.Client) {
	f, s := newFake(t)
	t.Setenv("VULTR_API_KEY", "test-key")
	c, err := Provider{BaseURL: s.URL}.Client()
	if err != nil {
		t.Fatal(err)
	}
	c.(*client).every = time.Millisecond
	return f, c
}

func TestSizes(t *testing.T) {
	_, c := testClient(t)
	sizes, err := c.Sizes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 6 {
		t.Errorf("want 6 orderable plans over two pages, got %d", len(sizes))
	}
	if s, _ := providers.FindSize(sizes, "vhf-2c-4gb"); s.Shared {
		t.Error("only vc2 plans count as shared")
	}
	s, _ := providers.FindSize(sizes, "vc2-2c-4gb")
	if s.MemoryMB != 4096 || s.VCPUs != 2 || s.DiskGB != 80 || s.PriceMonthly != 20 || !s.Shared || s.Currency != "" || len(s.Regions) != 2 {
		t.Errorf("vc2-2c-4gb %+v", s)
	}
	if p, ok := providers.PickSize(sizes, "ewr", 3584); !ok || p.Slug != "vc2-2c-4gb" {
		t.Errorf("pick %+v", p)
	}
}

func TestBadKey(t *testing.T) {
	_, s := newFake(t)
	t.Setenv("VULTR_API_KEY", "wrong-key")
	c, _ := Provider{BaseURL: s.URL}.Client()
	_, err := c.Sizes(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refused the API key") || strings.Contains(err.Error(), "wrong-key") {
		t.Errorf("%v", err)
	}
}

func TestEnsureSSHKey(t *testing.T) {
	f, c := testClient(t)
	// The same key with another comment is the same key.
	id, err := c.EnsureSSHKey(context.Background(), "paasout-laptop", strings.Replace(existingKey, "me@laptop", "me@other", 1))
	if err != nil || id != "3b8066a7-b438-455a-9688-44afc9a3597f" || f.keyAdds != 0 {
		t.Errorf("existing key: %q %v adds=%d", id, err, f.keyAdds)
	}
	id, err = c.EnsureSSHKey(context.Background(), "paasout-laptop", newKey)
	if err != nil || id != "7a2b5c1e-0d1f-4a8b-9c3d-2e4f6a8b0c1d" || f.keyAdds != 1 {
		t.Errorf("new key: %q %v adds=%d", id, err, f.keyAdds)
	}
}

func TestFindServer(t *testing.T) {
	_, c := testClient(t)
	s, err := c.FindServer(context.Background(), "apps-1", "")
	if err != nil || s == nil || s.ID != "22222222-2222-2222-2222-222222222222" || s.PublicIP != "203.0.113.8" {
		t.Errorf("want the tagged apps-1: %+v %v", s, err)
	}
	if s, err := c.FindServer(context.Background(), "apps-9", ""); s != nil || err != nil {
		t.Errorf("apps-9: %+v %v", s, err)
	}
}

func TestCreateAndWait(t *testing.T) {
	f, c := testClient(t)
	s, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-3", Region: "ewr", Size: "vc2-2c-4gb",
		SSHKeyID: "7a2b5c1e-0d1f-4a8b-9c3d-2e4f6a8b0c1d", UserData: providers.CloudInit(true), VPC: "vpc-0001", Tags: []string{"paasout"}})
	if err != nil || s.ID != instanceID || s.PublicIP != "" {
		t.Fatalf("%+v %v", s, err)
	}
	b := f.created
	ud, _ := base64.StdEncoding.DecodeString(b["user_data"].(string))
	if b["os_id"] != float64(2284) || b["plan"] != "vc2-2c-4gb" || b["region"] != "ewr" || b["label"] != "apps-3" || string(ud) != providers.CloudInit(true) {
		t.Errorf("create body %v", b)
	}
	if tags, _ := b["tags"].([]any); len(tags) != 1 || tags[0] != "paasout" {
		t.Errorf("tags %v", b["tags"])
	}
	if keys, _ := b["sshkey_id"].([]any); len(keys) != 1 || keys[0] != "7a2b5c1e-0d1f-4a8b-9c3d-2e4f6a8b0c1d" {
		t.Errorf("sshkey_id %v", b["sshkey_id"])
	}
	if vpcs, _ := b["attach_vpc"].([]any); len(vpcs) != 1 || vpcs[0] != "vpc-0001" {
		t.Errorf("attach_vpc %v", b["attach_vpc"])
	}
	ready, err := c.WaitReady(context.Background(), instanceID)
	if err != nil || ready.PublicIP != "192.0.2.42" || f.polls != 3 {
		t.Errorf("%+v %v polls=%d", ready, err, f.polls)
	}
}
