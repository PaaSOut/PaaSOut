package cmds

import (
	"context"
	"fmt"
	"os"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/state"
)

type removeIn struct {
	App        string `json:"app" cli:"arg" jsonschema:"the app's name on the server (paasout servers inspect lists them)"`
	Server     string `json:"server" jsonschema:"the server's name, as paasout servers list shows it"`
	DeleteData bool   `json:"delete_data,omitempty" jsonschema:"also delete the app's data: its databases, volumes and backup dumps (by default they stay, and the result says where)"`
	EnvFile    string `json:"env_file,omitempty" jsonschema:"an env file with the runtime's settings, when the deploy used them (COOLIFY_URL, COOLIFY_API_TOKEN, DOKPLOY_URL, DOKPLOY_API_KEY); only PaaSOut and runtime settings are read"`
	Yes        bool   `json:"yes,omitempty" jsonschema:"CLI only: confirm without a prompt (for scripts run by a person). Ignored over MCP, where a person approves with paasout approve --remove"`
}

// approveRemoveIn are approve's flags for a removal.
type approveRemoveIn struct {
	Remove     string `json:"remove,omitempty" jsonschema:"approve taking this app off --server (paasout remove) instead of approving a plan"`
	Server     string `json:"server,omitempty" jsonschema:"with --remove: the server's name, as paasout servers list shows it"`
	DeleteData bool   `json:"delete_data,omitempty" jsonschema:"with --remove: approve deleting the app's data too (databases, volumes, backup dumps)"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "remove", Effect: commands.EffectDestructive,
		Summary: "Take an app off a server: its containers, routes, cron jobs and directory go; its data stays unless --delete-data",
		Description: "Removes only what PaaSOut set up for that app; other apps, the shared edge, the runtime and the server are untouched. " +
			"Databases, volumes and backup dumps stay by default, and the result lists where. Needs a person's approval each time " +
			"(`paasout approve --remove <app> --server <name>`, a terminal confirmation, or --yes on the CLI); an approval covers that server, app and --delete-data, and is used up when the removal succeeds.",
		Examples: []commands.Example{
			{Description: "Take an app off a server, keeping its data", CLI: "paasout remove shop --server apps-1"},
			{Description: "Remove it with its databases, volumes and backups", CLI: "paasout remove shop --server apps-1 --delete-data"},
		},
		Input: &removeIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*removeIn)
			app := compose.Slug(in.App)
			settings := map[string]string{}
			if in.EnvFile != "" {
				values, err := secrets.ReadEnvFile(in.EnvFile)
				if err != nil {
					return nil, commands.Errorf("ENV_FILE", commands.ExitUsage, "check the path and KEY=VALUE format", "cannot read the env file: %v", err)
				}
				for k, v := range values {
					if migrate.IsSetting(k) {
						settings[k] = v
					}
				}
			}
			approveCmd := "paasout approve --remove " + app + " --server " + quote(in.Server) + dataFlag(in.DeleteData)
			retry := "paasout remove " + app + " --server " + quote(in.Server) + dataFlag(in.DeleteData)
			release, err := oneRun("remove", "", in.Server, retry)
			if err != nil {
				return nil, err
			}
			defer release()
			approve := func(b migrate.Binding) error {
				return approvedOnce(e, oneShot{ID: migrate.RemoveKey(in.Server, app), Binding: b, Question: "Remove " + app + " from " + in.Server + " now?",
					Need:    fmt.Sprintf("removing %s from %s needs a person's approval: %s", app, in.Server, b.Summary),
					Changed: fmt.Sprintf("removing %s was approved for something else: the server's host, or --delete-data, differs (now: %s)", app, b.Summary),
					Hint:    "ask the person to run `" + approveCmd + "` in their terminal, then call remove again",
					Retry:   retry}, in.Yes && e.Via == commands.ViaCLI)
			}
			out, err := migrate.Remove(ctx, e, in.Server, app, in.DeleteData, settings, approve)
			if err != nil {
				return nil, err
			}
			return &commands.Result{OK: true, Summary: out.Text(), Data: out, Next: []commands.Next{
				{Why: "See what's left on the server", CLI: "paasout servers inspect " + quote(out.Server), Tool: "servers_inspect", Args: map[string]any{"name": out.Server}},
				{Why: "Point DNS back at the old platform if the app's domains point here", CLI: "paasout docs cutover", Tool: "docs", Args: map[string]any{"topic": "cutover"}},
			}}, nil
		},
	})
}

// approveRemove records a person's approval of one `paasout remove`.
func approveRemove(e *commands.Env, in *approveIn) (*commands.Result, error) {
	if in.Remove == "" || in.Server == "" || in.Plan != "" || in.Cutover {
		return nil, commands.Errorf("MISSING_INPUT", commands.ExitUsage, "see `paasout approve --help`",
			"approve needs a plan file, or --remove <app> --server <name>")
	}
	s, err := findServer(in.Server)
	if err != nil {
		return nil, err
	}
	app := compose.Slug(in.Remove)
	b := migrate.BindRemove(s, app, in.DeleteData)
	if !in.Yes {
		if !e.Interactive || e.Confirm == nil {
			return nil, commands.Errorf("NEEDS_TERMINAL", commands.ExitNeedsApproval, "run it in your own terminal, or pass --yes if you are the person approving", "approve needs a person to confirm, in a terminal")
		}
		fmt.Fprintln(os.Stderr, b.Summary)
		if !e.Confirm("Approve this removal?") {
			return nil, commands.Errorf("DECLINED", commands.ExitNeedsApproval, "run `paasout approve --remove "+app+" --server "+quote(s.Name)+dataFlag(in.DeleteData)+"` again when you're ready", "not approved: nothing changed")
		}
	}
	if err := state.ApproveBound(migrate.RemoveKey(s.Name, app), os.Getenv("USER"), b.Digest); err != nil {
		return nil, err
	}
	args := map[string]any{"app": app, "server": s.Name}
	if in.DeleteData {
		args["delete_data"] = true
	}
	return &commands.Result{OK: true, Summary: "Approved: " + b.Summary,
		Next: []commands.Next{{Why: "Run it (you or your agent)", CLI: "paasout remove " + app + " --server " + quote(s.Name) + dataFlag(in.DeleteData), Tool: "remove", Args: args}}}, nil
}

func dataFlag(deleteData bool) string {
	if deleteData {
		return " --delete-data"
	}
	return ""
}
