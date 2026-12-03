package scaleway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	project     = "11111111-2222-3333-4444-555555555555"
	serverID    = "8a3b1c2d-0000-4000-8000-00000000abcd"
	gb          = int64(1000 * 1000 * 1000)
)

type fake struct {
	mu       sync.Mutex
	created  map[string]any
	userData string
	nics     []string
	actions  []string
	polls    int
	keyAdds  int
	// Failure modes for the half-created server tests.
	failUserData  bool
	alwaysStopped bool
	deleted       []string
}

func serverType(eur float64, cpus int, ramGB int64, arch string, minDisk int64, eos bool) map[string]any {
	return map[string]any{"monthly_price": eur, "hourly_price": eur / 730, "ncpus": cpus, "ram": ramGB << 30, "arch": arch, "end_of_service": eos,
		"volumes_constraint": map[string]any{"min_size": minDisk, "max_size": 0}, "alt_names": []string{}, "baremetal": false}
}

func instance(id, name string, tags []string, state, ip string) map[string]any {
	ips := []any{}
	if ip != "" {
		ips = append(ips, map[string]any{"id": "ip-1", "address": "2001:db8::42", "family": "inet6", "dynamic": false},
			map[string]any{"id": "ip-2", "address": ip, "family": "inet", "dynamic": true})
	}
	return map[string]any{"id": id, "name": name, "tags": tags, "state": state, "commercial_type": "DEV1-M", "zone": "fr-par-1",
		"project": project, "public_ips": ips, "public_ip": nil}
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /instance/v1/zones/{zone}/products/servers", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "test-secret" {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"type": "denied_authentication", "message": "invalid authentication token"})
			return
		}
		var types map[string]any
		total := 0
		switch r.PathValue("zone") {
		case "fr-par-1":
			total = 7
			if r.URL.Query().Get("page") == "2" {
				types = map[string]any{
					"COPARM1-2C-8G": serverType(28, 2, 8, "arm64", 0, false),
					"DEV1-XL":       serverType(40, 4, 12, "x86_64", 0, true),
				}
				break
			}
			types = map[string]any{
				"DEV1-S":      serverType(6.42, 2, 2, "x86_64", 0, false),
				"DEV1-M":      serverType(12.41, 3, 4, "x86_64", 0, false),
				"PLAY2-NANO":  serverType(19.71, 2, 4, "x86_64", 0, false),
				"POP2-2C-8G":  serverType(52.56, 2, 8, "x86_64", 0, false),
				"GP1-XS-BIG1": serverType(70, 4, 16, "x86_64", 150*gb, false),
			}
		case "nl-ams-1":
			total = 1
			types = map[string]any{"DEV1-M": serverType(13, 3, 4, "x86_64", 0, false)}
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
		json.NewEncoder(w).Encode(map[string]any{"servers": types})
	})
	mux.HandleFunc("GET /iam/v1alpha1/ssh-keys", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("project_id") != project {
			t.Errorf("ssh keys listed without the project: %s", r.URL.RawQuery)
		}
		json.NewEncoder(w).Encode(map[string]any{"ssh_keys": []any{
			map[string]any{"id": "key-disabled", "name": "old", "public_key": existingKey, "project_id": project, "disabled": true},
			map[string]any{"id": "key-1", "name": "laptop", "public_key": existingKey, "fingerprint": "256 MD5:fake (ssh-ed25519)", "project_id": project, "disabled": false},
		}, "total_count": 2})
	})
	mux.HandleFunc("POST /iam/v1alpha1/ssh-keys", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["public_key"] != strings.TrimSuffix(newKey, " other@laptop") || body["project_id"] != project || body["name"] != "paasout-laptop" {
			t.Errorf("add key body %v", body)
		}
		f.mu.Lock()
		f.keyAdds++
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"id": "key-2", "name": body["name"], "public_key": body["public_key"], "project_id": project})
	})
	mux.HandleFunc("GET /instance/v1/zones/{zone}/servers", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("tags") != "paasout" || q.Get("project") != project {
			t.Errorf("servers listed without the paasout tag or project: %s", r.URL.RawQuery)
		}
		// The fake ignores the filters on purpose: the client must still check tag and name.
		var list []any
		switch r.PathValue("zone") {
		case "fr-par-1":
			list = []any{instance("s-1", "apps-1", []string{}, "running", "203.0.113.7"), instance("s-3", "apps-10", []string{"paasout"}, "running", "203.0.113.10")}
		case "nl-ams-1":
			list = []any{instance("s-2", "apps-1", []string{"paasout"}, "running", "203.0.113.8")}
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(len(list)))
		json.NewEncoder(w).Encode(map[string]any{"servers": list})
	})
	mux.HandleFunc("POST /instance/v1/zones/fr-par-1/servers", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.created = body
		f.mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"server": instance(serverID, body["name"].(string), []string{"paasout"}, "stopped", "")})
	})
	mux.HandleFunc("PATCH /instance/v1/zones/fr-par-1/servers/"+serverID+"/user_data/cloud-init", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != "text/plain" {
			t.Errorf("user data content type %q", r.Header.Get("Content-Type"))
		}
		f.mu.Lock()
		f.userData = string(b)
		fail := f.failUserData
		f.mu.Unlock()
		if fail {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]any{"type": "internal_error", "message": "boom"})
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("DELETE /instance/v1/zones/fr-par-1/servers/"+serverID, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.deleted = append(f.deleted, serverID)
		f.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /instance/v1/zones/fr-par-1/servers/"+serverID+"/private_nics", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.nics = append(f.nics, body["private_network_id"])
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"private_nic": map[string]any{"id": "nic-1", "private_network_id": body["private_network_id"]}})
	})
	mux.HandleFunc("POST /instance/v1/zones/fr-par-1/servers/"+serverID+"/action", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.actions = append(f.actions, body["action"])
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"task": map[string]any{"id": "task-1", "status": "pending"}})
	})
	mux.HandleFunc("GET /instance/v1/zones/fr-par-1/servers/"+serverID, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.polls++
		n := f.polls
		stopped := f.alwaysStopped
		f.mu.Unlock()
		if stopped {
			json.NewEncoder(w).Encode(map[string]any{"server": instance(serverID, "apps-3", []string{"paasout"}, "stopped", "")})
			return
		}
		switch n {
		case 1:
			json.NewEncoder(w).Encode(map[string]any{"server": instance(serverID, "apps-3", []string{"paasout"}, "starting", "")})
		default:
			json.NewEncoder(w).Encode(map[string]any{"server": instance(serverID, "apps-3", []string{"paasout"}, "running", "192.0.2.42")})
		}
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return f, s
}

func testClient(t *testing.T) (*fake, providers.Client) {
	f, s := newFake(t)
	t.Setenv("SCW_SECRET_KEY", "test-secret")
	t.Setenv("SCW_DEFAULT_PROJECT_ID", project)
	c, err := Provider{BaseURL: s.URL}.Client()
	if err != nil {
		t.Fatal(err)
	}
	c.(*client).every = time.Millisecond
	return f, c
}

func TestMissingProject(t *testing.T) {
	t.Setenv("SCW_SECRET_KEY", "test-secret")
	t.Setenv("SCW_DEFAULT_PROJECT_ID", "")
	if _, err := (Provider{}).Client(); err == nil {
		t.Error("a secret key without a project must not make a client")
	}
}

func TestSizes(t *testing.T) {
	_, c := testClient(t)
	sizes, err := c.Sizes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := providers.FindSize(sizes, "DEV1-XL"); ok {
		t.Error("end-of-service type listed")
	}
	if s, _ := providers.FindSize(sizes, "POP2-2C-8G"); s.Shared {
		t.Error("POP2 is dedicated")
	}
	if s, _ := providers.FindSize(sizes, "COPARM1-2C-8G"); s.Arch != "arm64" {
		t.Errorf("arm type %+v", s)
	}
	if s, _ := providers.FindSize(sizes, "GP1-XS-BIG1"); s.DiskGB != 150 {
		t.Errorf("a type's minimum volume size wins over the default root volume: %+v", s)
	}
	m, _ := providers.FindSize(sizes, "DEV1-M")
	if m.MemoryMB != 4096 || m.VCPUs != 3 || m.DiskGB != RootVolumeGB || m.Currency != "EUR" || !m.Shared || m.Arch != "x86_64" ||
		m.PriceMonthly != 15.08 || strings.Join(m.Regions, ",") != "fr-par-1,nl-ams-1" {
		t.Errorf("DEV1-M %+v (want the highest zone price, 13 EUR = 15.08 USD)", m)
	}
	if s, ok := providers.PickSize(sizes, "fr-par-1", 3584); !ok || s.Slug != "DEV1-M" {
		t.Errorf("pick %+v", s)
	}
}

func TestBadKey(t *testing.T) {
	_, s := newFake(t)
	t.Setenv("SCW_SECRET_KEY", "wrong-secret")
	t.Setenv("SCW_DEFAULT_PROJECT_ID", project)
	c, _ := Provider{BaseURL: s.URL}.Client()
	_, err := c.Sizes(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refused the secret key") || strings.Contains(err.Error(), "wrong-secret") {
		t.Errorf("%v", err)
	}
}

func TestEnsureSSHKey(t *testing.T) {
	f, c := testClient(t)
	id, err := c.EnsureSSHKey(context.Background(), "paasout-laptop", existingKey)
	if err != nil || id != "key-1" || f.keyAdds != 0 {
		t.Errorf("existing key (skipping the disabled copy): %q %v adds=%d", id, err, f.keyAdds)
	}
	id, err = c.EnsureSSHKey(context.Background(), "paasout-laptop", newKey)
	if err != nil || id != "key-2" || f.keyAdds != 1 {
		t.Errorf("new key: %q %v adds=%d", id, err, f.keyAdds)
	}
}

func TestFindServer(t *testing.T) {
	_, c := testClient(t)
	s, err := c.FindServer(context.Background(), "apps-1", "")
	if err != nil || s == nil || s.ID != "nl-ams-1/s-2" || s.PublicIP != "203.0.113.8" {
		t.Errorf("want the tagged apps-1 (s-2): %+v %v", s, err)
	}
	if s, err := c.FindServer(context.Background(), "apps-9", ""); s != nil || err != nil {
		t.Errorf("apps-9: %+v %v", s, err)
	}
}

func TestCreateAndWait(t *testing.T) {
	f, c := testClient(t)
	s, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-3", Region: "fr-par-1", Size: "DEV1-M", SSHKeyID: "key-2",
		UserData: providers.CloudInit(true), VPC: "pn-0001", Tags: []string{"paasout"}})
	if err != nil || s.ID != "fr-par-1/"+serverID {
		t.Fatalf("%+v %v", s, err)
	}
	b := f.created
	vols, _ := b["volumes"].(map[string]any)
	root, _ := vols["0"].(map[string]any)
	tags, _ := b["tags"].([]any)
	if b["image"] != "ubuntu_noble" || b["commercial_type"] != "DEV1-M" || b["project"] != project || b["name"] != "apps-3" ||
		b["dynamic_ip_required"] != true || len(tags) != 1 || tags[0] != "paasout" ||
		root["volume_type"] != "sbs_volume" || root["size"] != float64(RootVolumeGB*gb) {
		t.Errorf("create body %v", b)
	}
	if f.userData != providers.CloudInit(true) || strings.Join(f.nics, ",") != "pn-0001" || strings.Join(f.actions, ",") != "poweron" {
		t.Errorf("user data %q, nics %v, actions %v", f.userData, f.nics, f.actions)
	}
	ready, err := c.WaitReady(context.Background(), s.ID)
	if err != nil || ready.PublicIP != "192.0.2.42" || ready.Status != "running" || f.polls != 2 {
		t.Errorf("%+v %v polls=%d", ready, err, f.polls)
	}
	if _, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "x", Region: "fr-par-1", Size: "NOPE-1"}); err == nil {
		t.Error("unknown type accepted")
	}
}

func TestHalfCreatedServer(t *testing.T) {
	f, c := testClient(t)
	f.failUserData = true
	_, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-3", Region: "fr-par-1", Size: "DEV1-M", SSHKeyID: "key-2", UserData: providers.CloudInit(true)})
	if err == nil || len(f.deleted) != 1 || !strings.Contains(err.Error(), "deleted the Instance") {
		t.Errorf("a failed setup must delete the Instance: %v, deleted %v", err, f.deleted)
	}
	f.alwaysStopped = true
	old := stoppedGrace
	stoppedGrace = 5 * time.Millisecond
	defer func() { stoppedGrace = old }()
	if _, err := c.WaitReady(context.Background(), "fr-par-1/"+serverID); err == nil || !strings.Contains(err.Error(), "stays stopped") {
		t.Errorf("a stopped Instance must fail fast: %v", err)
	}
}
