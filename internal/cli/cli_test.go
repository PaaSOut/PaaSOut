package cli

import (
	"reflect"

	"bytes"
	"context"
	"encoding/json"
	"github.com/hillelcoren/paasout/internal/commands"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/hillelcoren/paasout/internal/cmds"
)

const fixture = "../../testdata/digitalocean/laravel-multi.yaml"

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("PAASOUT_HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := Run(context.Background(), args, IO{In: strings.NewReader(""), Out: &out, Err: &errb})
	return code, out.String(), errb.String()
}

func TestAnalyzeJSON(t *testing.T) {
	code, out, _ := run(t, "analyze", fixture, "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var res struct {
		SchemaVersion string `json:"schema_version"`
		OK            bool
		Command       string
		Data          struct {
			App        string   `json:"app"`
			SecretKeys []string `json:"secret_keys"`
		}
		Next []struct{ CLI, Tool string }
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if !res.OK || res.SchemaVersion != "1" || res.Command != "analyze" || res.Data.App != "acme-shop" || len(res.Data.SecretKeys) != 4 || len(res.Next) == 0 {
		t.Errorf("%+v", res)
	}
}

func TestErrorsAreStructured(t *testing.T) {
	code, out, _ := run(t, "plan", fixture, "--json")
	var res struct {
		OK    bool
		Error struct{ Code, Message, Hint string }
	}
	_ = json.Unmarshal([]byte(out), &res)
	if code != 2 || res.OK || res.Error.Code != "MISSING_TARGET" || res.Error.Hint == "" {
		t.Errorf("exit %d: %s", code, out)
	}
	code, _, errText := run(t, "plan", "--bogus")
	if code != 2 || !strings.Contains(errText, "unknown flag --bogus") || !strings.Contains(errText, "--env-file") {
		t.Errorf("exit %d: %s", code, errText)
	}
	code, _, errText = run(t, "plan")
	if code != 2 || !strings.Contains(errText, "<source>") {
		t.Errorf("missing positional: exit %d: %s", code, errText)
	}
	code, _, _ = run(t, "nonsense")
	if code != 2 {
		t.Errorf("unknown command exit %d", code)
	}
}

func TestHelpAndTwoWordCommands(t *testing.T) {
	_, out, _ := run(t, "plan", "--help")
	for _, want := range []string{"--new", "--host", "--server", "Effect: plan", "MCP tool: plan", "Examples:"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan help lacks %q", want)
		}
	}
	code, out, _ := run(t, "servers", "list")
	if code != 0 || !strings.Contains(out, "No servers yet") {
		t.Errorf("servers list: %d %s", code, out)
	}
	_, out, _ = run(t, "help", "servers", "add")
	if !strings.Contains(out, "MCP tool: servers_add") {
		t.Errorf("help servers add: %s", out)
	}
}

func TestApproveNeedsAPerson(t *testing.T) {
	// Non-interactive approve without --yes must refuse, never hang.
	dir := t.TempDir()
	plan := filepath.Join(dir, "p.json")
	_ = os.WriteFile(plan, []byte(`{"plan_id":"plan_x","inputs":{"source":"`+fixture+`"}}`), 0o644)
	code, _, errText := run(t, "approve", plan)
	if code == 0 {
		t.Errorf("approve succeeded without a person: %s", errText)
	}
}

func TestEventsStream(t *testing.T) {
	code, out, _ := run(t, "export", fixture, "--out", t.TempDir()+"/x", "--events")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last["type"] != "result" {
		t.Errorf("last NDJSON line: %s", lines[len(lines)-1])
	}
}

// TestEveryFlagTypeParses guards against a flag being silently ignored: every input field of
// every command must have a type the CLI can set.
func TestEveryFlagTypeParses(t *testing.T) {
	for _, c := range commands.All() {
		for _, f := range c.Fields() {
			switch f.Type {
			case "string", "bool", "int", "float64", "[]string":
			default:
				t.Errorf("%s --%s has type %s, which the CLI can't set", c.Name, f.Flag, f.Type)
			}
		}
	}
	in, _, err := parseFlags(mustGet(t, "plan"), []string{"x.yaml", "--current-cost", "$40.15"}, &Globals{})
	if err != nil {
		t.Fatal(err)
	}
	if got := reflect.ValueOf(in).Elem().FieldByName("CurrentCost").Float(); got != 40.15 {
		t.Errorf("--current-cost parsed as %v", got)
	}
	// Infinity and NaN parse as floats, but no JSON can hold them: the plan file couldn't be
	// written and its id would hash nothing.
	for _, v := range []string{"inf", "Infinity", "NaN"} {
		if _, _, err := parseFlags(mustGet(t, "plan"), []string{"x.yaml", "--current-cost", v}, &Globals{}); err == nil {
			t.Errorf("--current-cost %s accepted", v)
		}
	}
}

// A list flag repeats: --keep a --keep=b collects both.
func TestRepeatedListFlag(t *testing.T) {
	for _, name := range []string{"plan", "analyze", "export"} {
		in, _, err := parseFlags(mustGet(t, name), []string{"x.yaml", "--keep", "docs", "--keep=cache"}, &Globals{})
		if err != nil {
			t.Fatal(err)
		}
		if got := reflect.ValueOf(in).Elem().FieldByName("Keep").Interface().([]string); !reflect.DeepEqual(got, []string{"docs", "cache"}) {
			t.Errorf("%s --keep parsed as %v", name, got)
		}
	}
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
	for _, mode := range [][]string{nil, {"--json"}, {"--events"}} {
		code, out, errText := run(t, append([]string{"test", "leak"}, mode...)...)
		if code != commands.ExitRemote || strings.Contains(out+errText, leaked) || !strings.Contains(out+errText, "[redacted]") {
			t.Errorf("%v: exit %d, a secret reached the error output:\n%s%s", mode, code, out, errText)
		}
	}
}

func mustGet(t *testing.T, name string) *commands.Command {
	c, ok := commands.Get(name)
	if !ok {
		t.Fatalf("no command %s", name)
	}
	return c
}
