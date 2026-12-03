package cmds

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
)

var updateSite = flag.Bool("update-site", false, "rewrite site/docs/*.json from the registry")

// TestSiteDocsJSON keeps the website's command and gotcha references in step with the CLI.
// The site is built without Go (Cloudflare Pages runs python3 site/build.py), so it reads these
// committed files. After changing a command or a gotcha rule, regenerate them with:
//
//	go test ./internal/cmds -run TestSiteDocsJSON -update-site
func TestSiteDocsJSON(t *testing.T) {
	for _, tc := range []struct{ file, command string }{
		{"commands.json", "commands"},
		{"gotchas.json", "gotchas"},
	} {
		c, _ := commands.Get(tc.command)
		res, err := c.Run(context.Background(), &commands.Env{Via: commands.ViaCLI}, c.NewInput())
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.MarshalIndent(res.Data, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, '\n')
		path := filepath.Join("..", "..", "site", "docs", tc.file)
		if *updateSite {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("site/docs/%s is out of date: run go test ./internal/cmds -run TestSiteDocsJSON -update-site", tc.file)
		}
	}
}
