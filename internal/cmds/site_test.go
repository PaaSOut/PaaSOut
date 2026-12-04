package cmds

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/sources"
)

var updateSite = flag.Bool("update-site", false, "rewrite site/docs/*.json from the registry")

// TestSiteDocsJSON keeps the website's command and gotcha references, and its comparison pages'
// lists of sources, runtimes and providers (site/compare.json is checked against them by
// site/build.py), in step with the CLI.
// The site is built without Go (Cloudflare Pages runs python3 site/build.py), so it reads these
// committed files. After changing a command or a gotcha rule, regenerate them with:
//
//	go test ./internal/cmds -run TestSiteDocsJSON -update-site
func TestSiteDocsJSON(t *testing.T) {
	for _, tc := range []struct{ file, command string }{
		{"commands.json", "commands"},
		{"gotchas.json", "gotchas"},
		{"sources.json", "sources"},
		{"targets.json", "targets"},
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

// TestSourceKinds checks every source names its platform (site/build.py groups sources by it for
// the comparison pages) and every gotcha rule names a platform a source reads.
func TestSourceKinds(t *testing.T) {
	kinds := map[string]bool{}
	for _, s := range sources.All() {
		if s.Kind == "" {
			t.Errorf("source %s has no Kind", s.Name)
		}
		kinds[s.Kind] = true
	}
	for _, r := range gotchas.Catalog() {
		for _, k := range r.Sources {
			if !kinds[k] {
				t.Errorf("gotcha %s applies to %q, which no source reads", r.ID, k)
			}
		}
	}
}

// TestPluginNamesEveryPlatform keeps the Claude Code plugin in step with the sources: its skill
// (whose description decides when Claude uses it) and the marketplace entry name every
// platform with an API source, and the skill gives its reference form and token variable.
func TestPluginNamesEveryPlatform(t *testing.T) {
	read := func(parts ...string) string {
		b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	skill := read("plugin", "skills", "move-app-off-paas", "SKILL.md")
	desc, _, _ := strings.Cut(skill[strings.Index(skill, "description:"):], "\n")
	market := read(".claude-plugin", "marketplace.json")
	for _, s := range sources.All() {
		if s.Prefix == "" {
			continue
		}
		platform, _, _ := strings.Cut(s.Title, " (")
		short := strings.TrimSuffix(strings.TrimPrefix(platform, "DigitalOcean "), ".io")
		if !strings.Contains(desc, platform) {
			t.Errorf("the skill's description doesn't name %s", platform)
		}
		if !strings.Contains(market, short) {
			t.Errorf("marketplace.json doesn't name %s", short)
		}
		if !strings.Contains(skill, "`"+s.Prefix+":<") || !strings.Contains(skill, s.TokenEnv[0]) {
			t.Errorf("the skill doesn't give %s:<...> or %s", s.Prefix, s.TokenEnv[0])
		}
	}
}
