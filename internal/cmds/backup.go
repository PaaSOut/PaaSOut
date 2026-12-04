package cmds

import (
	"context"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
)

type backupIn struct {
	App    string `json:"app" cli:"arg" jsonschema:"the app's name on the server"`
	Server string `json:"server" jsonschema:"the server's name, as paasout servers list shows it"`
}

func init() {
	commands.Register(&commands.Command{
		// Effect read, not create: it runs the nightly job an approved apply installed, ahead of
		// time. It adds one more dump of the kind cron writes every night and changes nothing the
		// app or its databases use; a create effect would ask for a plan's approval, and there is
		// no plan here, nor anything new to approve.
		Name: "backup", Effect: commands.EffectRead,
		Summary: "Back up an app's databases on its server now (the nightly backup) and list the dumps kept there",
		Description: "Runs the nightly backup that apply installs for Postgres and MySQL the app runs on the server: one more gzipped dump per database, " +
			"copied to the bucket too when PAASOUT_BACKUP_S3_* is set. It changes nothing the app uses and removes no dump newer than 7 days, so it needs no approval. " +
			"Restoring is by hand: see paasout docs backups.",
		Examples: []commands.Example{{Description: "Back up before a risky change", CLI: "paasout backup shop --server apps-1"}},
		Input:    &backupIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*backupIn)
			out, err := migrate.Backup(ctx, e, in.Server, compose.Slug(in.App))
			if err != nil {
				return nil, err
			}
			return &commands.Result{OK: true, Summary: out.Text(), Data: out, Next: []commands.Next{
				{Why: "Restore a dump (by hand, on the server)", CLI: "paasout docs backups"},
			}}, nil
		},
	})
}
