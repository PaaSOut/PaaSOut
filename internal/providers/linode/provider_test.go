package linode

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

const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop"

type fake struct {
	mu       sync.Mutex
	created  map[string]any
	polls    int
	requests int
}

func linode(id int, label string, tags []string, status string, ips ...string) map[string]any {
	return map[string]any{"id": id, "label": label, "tags": tags, "status": status, "ipv4": ips, "ipv6": "2001:db8::1/128",
		"region": "us-east", "type": "g6-standard-2", "image": "linode/ubuntu24.04", "specs": map[string]any{"memory": 4096, "vcpus": 2, "disk": 81920}}
}

func linodeType(id, class string, mem, vcpus, disk int, monthly float64, successor any) map[string]any {
	return map[string]any{"id": id, "label": id, "class": class, "memory": mem, "vcpus": vcpus, "disk": disk,
		"price": map[string]any{"hourly": monthly / 730, "monthly": monthly}, "region_prices": []any{}, "successor": successor}
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests++
		f.mu.Unlock()
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /v4/linode/types", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"reason": "Invalid Token"}}})
			return
		}
		if r.URL.Query().Get("page") == "2" {
			json.NewEncoder(w).Encode(map[string]any{"data": []any{
				linodeType("g6-dedicated-2", "dedicated", 4096, 2, 81920, 36, nil),
				linodeType("g5-standard-2", "standard", 4096, 2, 81920, 20, "g6-standard-2"),
			}, "page": 2, "pages": 2, "results": 5})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []any{
			linodeType("g6-nanode-1", "nanode", 1024, 1, 25600, 5, nil),
			linodeType("g6-standard-1", "standard", 2048, 1, 51200, 12, nil),
			linodeType("g6-standard-2", "standard", 4096, 2, 81920, 24, nil),
		}, "page": 1, "pages": 2, "results": 5})
	})
	mux.HandleFunc("GET /v4/linode/instances", func(w http.ResponseWriter, r *http.Request) {
		var filter map[string]string
		if err := json.Unmarshal([]byte(r.Header.Get("X-Filter")), &filter); err != nil || filter["label"] == "" {
			t.Errorf("instances listed without a label filter: %q", r.Header.Get("X-Filter"))
		}
		// The fake ignores the filter on purpose: the client must still check tag and label.
		json.NewEncoder(w).Encode(map[string]any{"data": []any{
			linode(7, "apps-1", []string{}, "running", "203.0.113.7"),
			linode(8, "apps-1", []string{"paasout"}, "running", "192.168.130.8", "203.0.113.8"),
			linode(9, "apps-2", []string{"paasout"}, "running", "203.0.113.9"),
		}, "page": 1, "pages": 1, "results": 3})
	})
	mux.HandleFunc("POST /v4/linode/instances", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.created = body
		f.mu.Unlock()
		if body["label"] == "too-weak" {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"field": "root_pass", "reason": "Password does not meet strength requirement."}}})
			return
		}
		json.NewEncoder(w).Encode(linode(42, body["label"].(string), []string{"paasout"}, "provisioning", "192.0.2.42"))
	})
	mux.HandleFunc("GET /v4/linode/instances/42", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.polls++
		n := f.polls
		f.mu.Unlock()
		status := map[int]string{1: "provisioning", 2: "booting"}[n]
		if status == "" {
			status = "running"
		}
		json.NewEncoder(w).Encode(linode(42, "apps-3", []string{"paasout"}, status, "192.0.2.42", "192.168.130.42"))
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return f, s
}

func testClient(t *testing.T) (*fake, providers.Client) {
	f, s := newFake(t)
	t.Setenv("LINODE_TOKEN", "test-token")
	c, err := Provider{BaseURL: s.URL + "/v4"}.Client()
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
	if _, ok := providers.FindSize(sizes, "g5-standard-2"); ok {
		t.Error("retired type listed")
	}
	if s, _ := providers.FindSize(sizes, "g6-dedicated-2"); s.Shared {
		t.Error("dedicated type marked shared")
	}
	if s, _ := providers.FindSize(sizes, "g6-nanode-1"); !s.Shared || s.MemoryMB != 1024 || s.DiskGB != 25 {
		t.Errorf("nanode %+v", s)
	}
	s, ok := providers.PickSize(sizes, "us-east", 3584)
	if !ok || s.Slug != "g6-standard-2" || s.PriceMonthly != 24 || s.DiskGB != 80 || s.VCPUs != 2 {
		t.Errorf("pick %+v", s)
	}
}

func TestBadToken(t *testing.T) {
	_, s := newFake(t)
	t.Setenv("LINODE_TOKEN", "wrong-token")
	c, _ := Provider{BaseURL: s.URL + "/v4"}.Client()
	_, err := c.Sizes(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refused the token") || strings.Contains(err.Error(), "wrong-token") {
		t.Errorf("%v", err)
	}
}

// TestEnsureSSHKey: Linode takes the key at creation, so the key is its own id and the account
// isn't touched (no account scope needed).
func TestEnsureSSHKey(t *testing.T) {
	f, c := testClient(t)
	id, err := c.EnsureSSHKey(context.Background(), "paasout-laptop", key)
	if err != nil || id != strings.TrimSuffix(key, " me@laptop") || f.requests != 0 {
		t.Errorf("%q %v requests=%d", id, err, f.requests)
	}
	if _, err := c.EnsureSSHKey(context.Background(), "x", "not a key"); err == nil {
		t.Error("bad key accepted")
	}
}

func TestFindServer(t *testing.T) {
	_, c := testClient(t)
	s, err := c.FindServer(context.Background(), "apps-1", "")
	if err != nil || s == nil || s.ID != "8" || s.PublicIP != "203.0.113.8" {
		t.Errorf("want the tagged apps-1 with its public IP: %+v %v", s, err)
	}
	if s, err := c.FindServer(context.Background(), "apps-9", ""); s != nil || err != nil {
		t.Errorf("apps-9: %+v %v", s, err)
	}
}

func TestCreateAndWait(t *testing.T) {
	f, c := testClient(t)
	keyID, _ := c.EnsureSSHKey(context.Background(), "paasout-laptop", key)
	s, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-3", Region: "us-east", Size: "g6-standard-2",
		SSHKeyID: keyID, UserData: providers.CloudInit(true), VPC: "123", Tags: []string{"paasout"}})
	if err != nil || s.ID != "42" {
		t.Fatalf("%+v %v", s, err)
	}
	b := f.created
	md, _ := b["metadata"].(map[string]any)
	ud, _ := base64.StdEncoding.DecodeString(md["user_data"].(string))
	if b["image"] != "linode/ubuntu24.04" || b["type"] != "g6-standard-2" || b["region"] != "us-east" || b["label"] != "apps-3" ||
		string(ud) != providers.CloudInit(true) || b["booted"] != true {
		t.Errorf("create body %v", b)
	}
	if tags, _ := b["tags"].([]any); len(tags) != 1 || tags[0] != "paasout" {
		t.Errorf("tags %v", b["tags"])
	}
	if keys, _ := b["authorized_keys"].([]any); len(keys) != 1 || keys[0] != keyID {
		t.Errorf("authorized_keys %v", b["authorized_keys"])
	}
	if pass, _ := b["root_pass"].(string); len(pass) != 40 {
		t.Errorf("root_pass must be a random 40-character password, got %d characters", len(pass))
	}
	ifaces, _ := b["interfaces"].([]any)
	if b["interface_generation"] != "legacy_config" || len(ifaces) != 2 || ifaces[1].(map[string]any)["subnet_id"] != float64(123) {
		t.Errorf("vpc interfaces %v %v", b["interface_generation"], ifaces)
	}
	ready, err := c.WaitReady(context.Background(), "42")
	if err != nil || ready.PublicIP != "192.0.2.42" || ready.Status != "running" || f.polls != 3 {
		t.Errorf("%+v %v polls=%d", ready, err, f.polls)
	}

	// An API error names the field, never the generated password.
	_, err = c.CreateServer(context.Background(), providers.CreateRequest{Name: "too-weak", Region: "us-east", Size: "g6-standard-2", SSHKeyID: keyID})
	pass, _ := f.created["root_pass"].(string)
	if err == nil || !strings.Contains(err.Error(), "root_pass") || pass == "" || strings.Contains(err.Error(), pass) {
		t.Errorf("%v", err)
	}
}

func TestRootPassword(t *testing.T) {
	a, _ := RootPassword()
	b, _ := RootPassword()
	if a == b || len(a) != 40 {
		t.Errorf("passwords must be random and 40 characters long")
	}
	for _, set := range []string{"ABCDEFGHJKLMNPQRSTUVWXYZ", "abcdefghijkmnopqrstuvwxyz", "23456789", "-_.,:+=@%"} {
		if !strings.ContainsAny(a, set) {
			t.Errorf("password lacks a character from %q", set)
		}
	}
}
