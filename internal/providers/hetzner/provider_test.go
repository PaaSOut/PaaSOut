package hetzner

import (
	"context"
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
)

func price(loc, net string) map[string]any {
	return map[string]any{"location": loc, "price_hourly": map[string]string{"net": "0.0056", "gross": "0.0067"},
		"price_monthly": map[string]string{"net": net, "gross": net}}
}

func locs(names ...string) []map[string]any {
	var out []map[string]any
	for i, n := range names {
		out = append(out, map[string]any{"id": i + 1, "name": n, "deprecation": nil, "recommended": true, "available": true})
	}
	return out
}

type fake struct {
	t       *testing.T
	mu      sync.Mutex
	created map[string]any
	polls   int
	keyAdds int
}

func (f *fake) server(id int, name string, labels map[string]string, status, ip string) map[string]any {
	pub := map[string]any{"ipv4": nil, "ipv6": nil, "floating_ips": []int{}}
	if ip != "" {
		pub["ipv4"] = map[string]any{"id": 9, "ip": ip, "blocked": false, "dns_ptr": "static.example.com"}
	}
	return map[string]any{"id": id, "name": name, "status": status, "labels": labels, "public_net": pub,
		"server_type": map[string]any{"name": "cx23", "memory": 4, "cores": 2}, "location": map[string]any{"name": "fsn1"}}
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{t: t}
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, key string, items any) {
		json.NewEncoder(w).Encode(map[string]any{key: items, "meta": map[string]any{"pagination": map[string]any{
			"page": 1, "per_page": 50, "previous_page": nil, "next_page": nil, "last_page": 1, "total_entries": 1}}})
	}
	mux.HandleFunc("GET /v1/server_types", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "unauthorized", "message": "unable to authenticate"}})
			return
		}
		// Two pages, to exercise pagination.
		if r.URL.Query().Get("page") == "2" {
			page(w, "server_types", []map[string]any{
				{"id": 4, "name": "ccx13", "cores": 2, "memory": 8, "disk": 80, "cpu_type": "dedicated", "architecture": "x86", "deprecation": nil,
					"prices": []any{price("fsn1", "12.4900")}, "locations": locs("fsn1")},
				{"id": 5, "name": "cx22", "cores": 2, "memory": 4, "disk": 40, "cpu_type": "shared", "architecture": "x86",
					"deprecation": map[string]string{"announced": "2025-09-01T00:00:00Z", "unavailable_after": "2025-12-31T00:00:00Z"},
					"prices":      []any{price("fsn1", "1.0000")}, "locations": locs("fsn1")},
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"server_types": []map[string]any{
			{"id": 1, "name": "cx23", "cores": 2, "memory": 4, "disk": 40, "cpu_type": "shared", "architecture": "x86", "deprecation": nil,
				"prices": []any{price("fsn1", "3.4900"), price("nbg1", "3.4900"), price("hel1", "3.4900")}, "locations": locs("fsn1", "nbg1", "hel1")},
			{"id": 2, "name": "cpx22", "cores": 2, "memory": 4, "disk": 80, "cpu_type": "shared", "architecture": "x86", "deprecation": nil,
				"prices": []any{price("fsn1", "5.9900"), price("ash", "7.9900")}, "locations": locs("fsn1", "ash")},
			{"id": 3, "name": "cax11", "cores": 2, "memory": 4, "disk": 40, "cpu_type": "shared", "architecture": "arm", "deprecation": nil,
				"prices": []any{price("fsn1", "3.2900")}, "locations": locs("fsn1")},
			{"id": 6, "name": "cx13", "cores": 1, "memory": 2, "disk": 20, "cpu_type": "shared", "architecture": "x86", "deprecation": nil,
				"prices": []any{price("fsn1", "2.4900")}, "locations": locs("fsn1")},
		}, "meta": map[string]any{"pagination": map[string]any{"page": 1, "per_page": 50, "next_page": 2, "last_page": 2, "total_entries": 6}}})
	})
	mux.HandleFunc("GET /v1/ssh_keys", func(w http.ResponseWriter, r *http.Request) {
		want, _ := Fingerprint(existingKey)
		if fp := r.URL.Query().Get("fingerprint"); fp == want {
			page(w, "ssh_keys", []map[string]any{{"id": 111, "name": "laptop", "fingerprint": fp, "public_key": existingKey, "labels": map[string]string{}}})
			return
		}
		page(w, "ssh_keys", []any{})
	})
	mux.HandleFunc("POST /v1/ssh_keys", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["public_key"] != newKey || body["name"] != "paasout-laptop" {
			t.Errorf("add key body %v", body)
		}
		f.mu.Lock()
		f.keyAdds++
		f.mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"ssh_key": map[string]any{"id": 222, "name": body["name"], "public_key": newKey}})
	})
	mux.HandleFunc("GET /v1/servers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("label_selector") != "paasout" {
			t.Errorf("servers listed without the paasout label selector: %s", r.URL.RawQuery)
		}
		// The fake ignores the filters on purpose: the client must still check label and name.
		page(w, "servers", []any{
			f.server(7, "apps-1", map[string]string{}, "running", "203.0.113.7"),
			f.server(8, "apps-1", map[string]string{"paasout": "true"}, "running", "203.0.113.8"),
			f.server(9, "apps-2", map[string]string{"paasout": "true"}, "running", "203.0.113.9"),
		})
	})
	mux.HandleFunc("POST /v1/servers", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.created = body
		f.mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"server": f.server(42, body["name"].(string), map[string]string{"paasout": "true"}, "initializing", ""),
			"action": map[string]any{"id": 1, "command": "create_server", "status": "running"}, "next_actions": []any{}, "root_password": nil})
	})
	mux.HandleFunc("GET /v1/servers/42", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.polls++
		n := f.polls
		f.mu.Unlock()
		if n < 3 {
			json.NewEncoder(w).Encode(map[string]any{"server": f.server(42, "apps-3", map[string]string{"paasout": "true"}, "initializing", "")})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"server": f.server(42, "apps-3", map[string]string{"paasout": "true"}, "running", "192.0.2.42")})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return f, s
}

func testClient(t *testing.T) (*fake, providers.Client) {
	f, s := newFake(t)
	t.Setenv("HCLOUD_TOKEN", "test-token")
	c, err := Provider{BaseURL: s.URL + "/v1"}.Client()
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
	if _, ok := providers.FindSize(sizes, "cx22"); ok {
		t.Error("deprecated cx22 listed")
	}
	if s, _ := providers.FindSize(sizes, "ccx13"); s.Shared {
		t.Error("ccx13 is dedicated")
	}
	if s, _ := providers.FindSize(sizes, "cax11"); s.Arch != "arm64" || !s.Shared {
		t.Errorf("cax11 %+v", s)
	}
	cpx, _ := providers.FindSize(sizes, "cpx22")
	if cpx.MemoryMB != 4096 || cpx.VCPUs != 2 || cpx.DiskGB != 80 || cpx.Currency != "EUR" || !cpx.Shared || cpx.Arch != "x86_64" ||
		cpx.PriceMonthly != 9.27 || strings.Join(cpx.Regions, ",") != "fsn1,ash" {
		t.Errorf("cpx22 %+v (want the highest location price, 7.99 EUR = 9.27 USD)", cpx)
	}
	if s, ok := providers.PickSize(sizes, "fsn1", 3584); !ok || s.Slug != "cx23" || s.PriceMonthly != 4.05 {
		t.Errorf("fsn1 pick %+v", s)
	}
	if s, ok := providers.PickSize(sizes, "ash", 3584); !ok || s.Slug != "cpx22" {
		t.Errorf("ash pick %+v", s)
	}
}

func TestBadToken(t *testing.T) {
	_, s := newFake(t)
	t.Setenv("HCLOUD_TOKEN", "wrong-token")
	c, _ := Provider{BaseURL: s.URL + "/v1"}.Client()
	_, err := c.Sizes(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refused the token") || strings.Contains(err.Error(), "wrong-token") {
		t.Errorf("%v", err)
	}
}

func TestEnsureSSHKey(t *testing.T) {
	f, c := testClient(t)
	id, err := c.EnsureSSHKey(context.Background(), "paasout-laptop", existingKey)
	if err != nil || id != "111" || f.keyAdds != 0 {
		t.Errorf("existing key: %q %v adds=%d", id, err, f.keyAdds)
	}
	id, err = c.EnsureSSHKey(context.Background(), "paasout-laptop", newKey)
	if err != nil || id != "222" || f.keyAdds != 1 {
		t.Errorf("new key: %q %v adds=%d", id, err, f.keyAdds)
	}
	if _, err := c.EnsureSSHKey(context.Background(), "x", "not a key"); err == nil {
		t.Error("bad key accepted")
	}
}

func TestFindServer(t *testing.T) {
	_, c := testClient(t)
	s, err := c.FindServer(context.Background(), "apps-1", "")
	if err != nil || s == nil || s.ID != "8" || s.PublicIP != "203.0.113.8" {
		t.Errorf("want the labelled apps-1 (8): %+v %v", s, err)
	}
	if s, err := c.FindServer(context.Background(), "apps-9", ""); s != nil || err != nil {
		t.Errorf("apps-9: %+v %v", s, err)
	}
}

func TestCreateAndWait(t *testing.T) {
	f, c := testClient(t)
	s, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-3", Region: "fsn1", Size: "cx23", SSHKeyID: "222",
		UserData: providers.CloudInit(true), VPC: "4711", Tags: []string{"paasout"}})
	if err != nil || s.ID != "42" {
		t.Fatalf("%+v %v", s, err)
	}
	b := f.created
	labels, _ := b["labels"].(map[string]any)
	if b["image"] != "ubuntu-24.04" || b["server_type"] != "cx23" || b["location"] != "fsn1" || b["user_data"] != providers.CloudInit(true) ||
		labels["paasout"] == nil || b["start_after_create"] != true {
		t.Errorf("create body %v", b)
	}
	if keys, _ := b["ssh_keys"].([]any); len(keys) != 1 || keys[0] != float64(222) {
		t.Errorf("ssh_keys %v", b["ssh_keys"])
	}
	if nets, _ := b["networks"].([]any); len(nets) != 1 || nets[0] != float64(4711) {
		t.Errorf("networks %v", b["networks"])
	}
	if _, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "x", SSHKeyID: "1", VPC: "not-a-number"}); err == nil {
		t.Error("bad network id accepted")
	}
	ready, err := c.WaitReady(context.Background(), "42")
	if err != nil || ready.PublicIP != "192.0.2.42" || ready.Status != "running" || f.polls != 3 || ready.MemoryMB != 4096 {
		t.Errorf("%+v %v polls=%d", ready, err, f.polls)
	}
}
