package ui_test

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
	"github.com/hillelcoren/paasout/internal/providers/digitalocean"
	"github.com/hillelcoren/paasout/internal/state"
)

// The Approve step approves the plan the page showed. If the plan file was rewritten meanwhile
// (an agent planning again to the same default path), the click must not approve the new plan.
func TestApproveIsForThePlanThePageShowed(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/sizes" {
			http.NotFound(w, r)
			return
		}
		regions := []string{"nyc1", "nyc3", "sfo3", "ams3", "fra1", "lon1", "sgp1", "tor1", "blr1", "syd1"}
		_ = json.NewEncoder(w).Encode(map[string]any{"sizes": []map[string]any{
			{"slug": "s-2vcpu-4gb", "memory": 4096, "vcpus": 2, "disk": 80, "price_monthly": 24, "available": true, "regions": regions},
			{"slug": "s-4vcpu-8gb", "memory": 8192, "vcpus": 4, "disk": 160, "price_monthly": 48, "available": true, "regions": regions}}})
	}))
	defer api.Close()
	providers.Register(digitalocean.Provider{BaseURL: api.URL})
	defer providers.Register(digitalocean.Provider{})
	s := newServer(t, false)
	t.Setenv("DIGITALOCEAN_TOKEN", "test-token")
	dir := t.TempDir()
	key := filepath.Join(dir, "id_ed25519.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestTestTestTestTestTestTestTestTestTest test\n"), 0o600)
	planFile := filepath.Join(dir, "paasout-plan-acme-shop.json")
	planArgs := map[string]any{"source": fixture, "new": true, "server": "apps-1", "region": "nyc1", "size": "s-2vcpu-4gb", "ssh_key": key, "out": planFile}

	body, _ := json.Marshal(planArgs)
	rec := do(t, s, "POST", "/api/run/plan", string(body), nil)
	var res struct {
		Data struct {
			Plan struct {
				PlanID string `json:"plan_id"`
			} `json:"plan"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	shown := res.Data.Plan.PlanID
	if shown == "" {
		t.Fatalf("plan: %s", rec.Body)
	}

	// Meanwhile an agent plans again, bigger, to the same file.
	c, _ := commands.Get("plan")
	in := c.NewInput()
	planArgs["size"] = "s-4vcpu-8gb"
	body, _ = json.Marshal(planArgs)
	_ = json.Unmarshal(body, in)
	r, err := c.Run(context.Background(), &commands.Env{Via: commands.ViaMCP, Emit: func(commands.Event) {}}, in)
	if err != nil {
		t.Fatal(err)
	}
	other := r.Data.(map[string]any)["plan"]
	otherID := ""
	if data, _ := json.Marshal(other); true {
		var p struct {
			PlanID string `json:"plan_id"`
		}
		_ = json.Unmarshal(data, &p)
		otherID = p.PlanID
	}
	if otherID == "" || otherID == shown {
		t.Fatalf("plan ids %q %q", shown, otherID)
	}

	// The person clicks Approve on the plan the page showed.
	body, _ = json.Marshal(map[string]any{"plan": planFile, "plan_id": shown})
	rec = do(t, s, "POST", "/api/run/approve", string(body), nil)
	if state.Approved(otherID) {
		t.Errorf("the click approved %s, a plan the page never showed", otherID)
	}
	if !strings.Contains(rec.Body.String(), `"ok":false`) || !strings.Contains(rec.Body.String(), shown) {
		t.Errorf("approve: %s", rec.Body)
	}
}
