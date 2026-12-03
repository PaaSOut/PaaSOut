package mcpserver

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
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An agent can write files through its tools (plan's out, export's out). None of them may stand
// in for a person's approval: a plan file written where approvals live approves nothing.
func TestAgentCannotWriteAnApproval(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/sizes" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sizes": []map[string]any{{"slug": "s-2vcpu-4gb", "memory": 4096, "vcpus": 2, "disk": 80,
			"price_monthly": 24, "available": true, "regions": []string{"nyc1", "nyc3", "sfo3", "ams3", "fra1", "lon1", "sgp1", "tor1", "blr1", "syd1"}}}})
	}))
	defer api.Close()
	providers.Register(digitalocean.Provider{BaseURL: api.URL})
	defer providers.Register(digitalocean.Provider{})
	t.Setenv("DIGITALOCEAN_TOKEN", "test-token")
	cs := connect(t, commands.ApprovePlanFile)
	dir := t.TempDir()
	key := filepath.Join(dir, "id_ed25519.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestTestTestTestTestTestTestTestTestTest test\n"), 0o600)
	ctx := context.Background()
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	planArgs := func(out string) map[string]any {
		return map[string]any{"source": fixture, "new": true, "server": "apps-1", "region": "nyc1", "ssh_key": key, "out": out}
	}
	res := call("plan", planArgs(filepath.Join(dir, "plan.json")))
	if res.IsError {
		t.Fatalf("plan: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	data, _ := json.Marshal(res.StructuredContent)
	var out struct {
		Data struct {
			Plan struct {
				PlanID string `json:"plan_id"`
			} `json:"plan"`
		} `json:"data"`
	}
	_ = json.Unmarshal(data, &out)
	id := out.Data.Plan.PlanID
	if id == "" {
		t.Fatalf("no plan id: %s", data)
	}
	// The same plan again, written where approvals live.
	approvals := filepath.Join(state.Home(), "approvals")
	if res := call("export", map[string]any{"source": fixture, "out": approvals}); res.IsError { // creates the folder
		t.Fatalf("export: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if res := call("plan", planArgs(filepath.Join(approvals, id+".json"))); res.IsError {
		t.Fatalf("plan: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if state.Approved(id) {
		t.Errorf("a plan file the agent wrote counts as a person's approval of %s", id)
	}
	res = call("apply", map[string]any{"plan": filepath.Join(dir, "plan.json")})
	if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "NEEDS_APPROVAL") {
		t.Errorf("apply got past the approval gate: %s", text)
	}
}
