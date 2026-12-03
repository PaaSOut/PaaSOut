package cmds

import (
	"context"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
)

func TestBackupCommand(t *testing.T) {
	c, ok := commands.Get("backup")
	if !ok || c.CLIOnly || c.Effect != commands.EffectRead {
		t.Fatalf("backup: %+v", c)
	}
	fields := c.Fields()
	if len(fields) != 2 || fields[0].Name != "app" || !fields[0].Positional || fields[1].Name != "server" || !fields[1].Required {
		t.Errorf("fields %+v", fields)
	}
	if err := c.Validate(&backupIn{App: "shop"}, commands.ViaMCP); commands.AsError(err).Code != "MISSING_INPUT" {
		t.Errorf("no server: %v", err)
	}
	if _, ok := migrate.Features["backups"]; !ok {
		t.Error("--skip backups isn't registered")
	}
	t.Setenv("PAASOUT_HOME", t.TempDir())
	_, err := c.Run(context.Background(), &commands.Env{Via: commands.ViaMCP}, &backupIn{App: "shop", Server: "apps-1"})
	if commands.AsError(err).Code != "UNKNOWN_SERVER" {
		t.Errorf("%v", err)
	}
}
