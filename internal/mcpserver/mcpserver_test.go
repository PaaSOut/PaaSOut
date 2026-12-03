package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/hillelcoren/paasout/internal/cmds"
	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const fixture = "../../testdata/digitalocean/laravel-multi.yaml"

func connect(t *testing.T, mode commands.ApproveMode) *mcp.ClientSession {
	t.Helper()
	t.Setenv("PAASOUT_HOME", t.TempDir())
	s, err := New(mode)
	if err != nil {
		t.Fatal(err)
	}
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestToolsMirrorRegistry(t *testing.T) {
	cs := connect(t, commands.ApprovePlanFile)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
	}
	for _, c := range commands.All() {
		if got[c.Tool()] == c.CLIOnly {
			t.Errorf("%s: tool present=%v, CLI-only=%v", c.Name, got[c.Tool()], c.CLIOnly)
		}
	}
	if got["approve"] {
		t.Error("agents must not be able to approve")
	}
}

func TestAnalyzeTool(t *testing.T) {
	cs := connect(t, commands.ApprovePlanFile)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "analyze", Arguments: map[string]any{"source": fixture}})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError || !strings.Contains(text, "acme-shop") || !strings.Contains(text, "Next:") {
		t.Errorf("%s", text)
	}
	data, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(data), `"secret_keys"`) {
		t.Errorf("structured: %s", data)
	}
}

func TestBadInputAndMissingInput(t *testing.T) {
	cs := connect(t, commands.ApprovePlanFile)
	res, _ := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "analyze", Arguments: map[string]any{"sauce": "x"}})
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "BAD_INPUT") {
		t.Errorf("unknown field accepted: %+v", res)
	}
	res, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "analyze", Arguments: map[string]any{}})
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "MISSING_INPUT") {
		t.Errorf("missing source accepted: %+v", res)
	}
}

func TestApplyNeedsApproval(t *testing.T) {
	cs := connect(t, commands.ApprovePlanFile)
	// A plan whose recomputation fails can't be applied either; the approval gate is tested in
	// the migrate package. Here: an unreadable plan gives a structured error, not a crash.
	res, _ := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "apply", Arguments: map[string]any{"plan": filepath.Join(t.TempDir(), "none.json")}})
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "PLAN_UNREADABLE") {
		t.Errorf("%+v", res.Content[0])
	}
	_ = os.Remove("none.json")
}

const leaked = "s3cr3t-db-password"

type leakIn struct{}

func init() {
	// A command whose error quotes a secret value it registered with the redactor, as a
	// remote failure quoting a connection string would.
	commands.Register(&commands.Command{Name: "test leak", Effect: commands.EffectRead, Summary: "test only", Input: &leakIn{},
		Run: func(_ context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			e.Redactor.Add(leaked)
			return nil, &commands.Error{Code: "REMOTE_FAILED", Exit: commands.ExitRemote, Message: "connect to mysql://u:" + leaked + "@db failed",
				Hint: "check " + leaked, RetryCommand: "paasout apply --pw " + leaked}
		}})
}

func TestErrorsAreRedacted(t *testing.T) {
	cs := connect(t, commands.ApprovePlanFile)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "test_leak", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	structured, _ := json.Marshal(res.StructuredContent)
	all := res.Content[0].(*mcp.TextContent).Text + string(structured)
	if !res.IsError || strings.Contains(all, leaked) || !strings.Contains(all, "[redacted]") {
		t.Errorf("a secret reached the error result:\n%s", all)
	}
}

func TestResourcesAndPrompt(t *testing.T) {
	cs := connect(t, commands.ApprovePlanFile)
	ctx := context.Background()
	rs, err := cs.ListResources(ctx, nil)
	if err != nil || len(rs.Resources) < 5 {
		t.Fatalf("resources: %v %d", err, len(rs.Resources))
	}
	r, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "paasout://docs/agents"})
	if err != nil || !strings.Contains(r.Contents[0].Text, "approve") {
		t.Errorf("agents doc: %v", err)
	}
	p, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "migrate-app", Arguments: map[string]string{"source": "app.yaml"}})
	if err != nil || !strings.Contains(p.Messages[0].Content.(*mcp.TextContent).Text, "paasout approve") {
		t.Errorf("prompt: %v", err)
	}
}
