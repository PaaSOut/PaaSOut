package cmds

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/secrets"

	_ "github.com/hillelcoren/paasout/internal/runtimes/compose"
	_ "github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

const parts = "../../testdata/digitalocean/acme-parts.yaml"

func runCmd(t *testing.T, name string, in any) (*commands.Result, error) {
	t.Helper()
	t.Setenv("PAASOUT_HOME", t.TempDir())
	c, ok := commands.Get(name)
	if !ok {
		t.Fatalf("no command %s", name)
	}
	return c.Run(context.Background(), &commands.Env{Via: commands.ViaMCP, Emit: func(commands.Event) {}, Redactor: &secrets.Redactor{}}, in)
}

// --keep is one registry input, so the CLI flag and the MCP schema both have it, as a list.
func TestKeepIsInEverySchema(t *testing.T) {
	for _, name := range []string{"analyze", "plan", "export"} {
		c, _ := commands.Get(name)
		s, err := c.Schema()
		if err != nil {
			t.Fatal(err)
		}
		p := s.Properties["keep"]
		if p == nil || !slices.Contains(p.Types, "array") || p.Items == nil || p.Items.Type != "string" || !strings.Contains(p.Description, "leave") {
			b, _ := json.Marshal(p)
			t.Errorf("%s: keep schema %s", name, b)
		}
	}
}

func TestAnalyzeWithKeep(t *testing.T) {
	res, err := runCmd(t, "analyze", &analyzeIn{Source: parts, Keep: []string{"ledger"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Summary, "ledger [service] image docker.io/acme/ledger:2.0: stays on App Platform (--keep)") ||
		!strings.Contains(res.Summary, "1 staying on App Platform") {
		t.Errorf("summary:\n%s", res.Summary)
	}
	data, _ := json.Marshal(res.Data)
	var r struct {
		Placement []migrate.Placement `json:"placement"`
		MemoryMB  int                 `json:"memory_mb"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	stays := map[string]bool{}
	for _, p := range r.Placement {
		stays[p.Name] = !p.Moves
	}
	if !stays["ledger"] || stays["web"] || !stays["db"] || len(r.Placement) != 7 {
		t.Errorf("placement %+v", r.Placement)
	}
	if r.MemoryMB != 1536 { // web 1 GB + queue 512 MB; ledger's 2 GB stays
		t.Errorf("memory %d", r.MemoryMB)
	}
	for _, n := range res.Next {
		if !strings.Contains(n.CLI, "--keep ledger") {
			t.Errorf("next step forgets --keep: %s", n.CLI)
		}
	}
	_, err = runCmd(t, "analyze", &analyzeIn{Source: parts, Keep: []string{"ledgr"}})
	if e := commands.AsError(err); err == nil || e.Code != "BAD_FLAG" || !strings.Contains(e.Hint, "web, ledger, queue, docs") {
		t.Errorf("unknown name: %v", err)
	}
}

func TestExportWithKeep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	if _, err := runCmd(t, "export", &exportIn{Source: parts, Out: dir, Keep: []string{"ledger"}}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) == 0 {
		t.Fatal("nothing exported")
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), "ledger") {
			t.Errorf("%s mentions the kept component", p)
		}
		return nil
	})
}

func TestToInputsTidiesKeep(t *testing.T) {
	in := toInputs(parts, targetFlags{Keep: []string{"queue", "docs,ledger", " docs "}})
	if strings.Join(in.Keep, ",") != "docs,ledger,queue" {
		t.Errorf("keep %v", in.Keep)
	}
}
