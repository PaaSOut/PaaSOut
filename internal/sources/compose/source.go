package compose

import (
	"context"
	"os"
	"path/filepath"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/sources/gitinfo"
)

// FileNames are the compose file names Compose itself looks for, in its order of preference.
var FileNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

func init() {
	sources.Register(file{})
	for _, n := range FileNames {
		sources.RegisterSpecFile(n)
	}
}

type file struct{}

func (file) Info() sources.Info {
	return sources.Info{
		Kind:  Kind,
		Name:  "compose-file",
		Title: "Docker Compose file (an already containerised app)",
		Refs:  []string{"compose.yaml", "docker-compose.yml", "path/to/repo (finds compose.yaml or docker-compose.yml)"},
		Secrets: "Compose files rarely hold real secrets: variables whose names look like credentials (PASSWORD, SECRET, TOKEN, KEY), " +
			"values with credentials in a URL, values interpolated from your shell (${VAR}) and env_file keys are read as names only; supply their values with --env-file.",
	}
}

func (file) Match(ref string) bool {
	base := filepath.Base(ref)
	for _, n := range FileNames {
		if base == n {
			return true
		}
	}
	return false
}

func (file) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	repo, _ := gitinfo.Find(filepath.Dir(ref))
	return Parse(data, ref, repo)
}
