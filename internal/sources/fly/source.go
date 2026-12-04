package fly

import (
	"context"
	"os"
	"path/filepath"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

func init() {
	sources.Register(tomlFile{})
	sources.RegisterSpecFile("fly.toml")
}

// tomlFile reads a fly.toml in a repo.
type tomlFile struct{}

func (tomlFile) Info() sources.Info {
	return sources.Info{
		Kind:    Kind,
		Name:    "fly-toml",
		Title:   "Fly.io (fly.toml in a repo)",
		Refs:    []string{"fly.toml", "path/to/repo (finds fly.toml)"},
		Secrets: "fly.toml holds no secrets (they're set with `fly secrets set`): analyze fly:<app> to read their names, and supply the values with --env-file.",
	}
}

func (tomlFile) Match(ref string) bool { return filepath.Base(ref) == "fly.toml" }

func (tomlFile) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	repo, _ := gitinfo.Find(filepath.Dir(ref))
	return ParseConfig(data, ref, repo)
}
