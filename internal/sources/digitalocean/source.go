package digitalocean

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
)

func init() { sources.Register(specFile{}) }

// specFile reads an App Platform spec file.
type specFile struct{}

func (specFile) Info() sources.Info {
	return sources.Info{
		Name:    "digitalocean-spec",
		Title:   "DigitalOcean App Platform (app spec file)",
		Status:  "available",
		Refs:    []string{".do/app.yaml", "path/to/repo (finds .do/app.yaml)", "app.yaml saved with: doctl apps spec get <app-id> > app.yaml"},
		Secrets: "Spec files never hold secret values (App Platform returns them encrypted), so supply them with --env-file.",
	}
}

func (specFile) Match(ref string) bool {
	ext := strings.ToLower(filepath.Ext(ref))
	if ext != ".yaml" && ext != ".yml" && ext != ".json" {
		return false
	}
	data, err := os.ReadFile(ref)
	if err != nil {
		return false
	}
	// An App Platform spec has a top-level name plus one of the component lists.
	for _, k := range []string{"services", "workers", "jobs", "static_sites"} {
		if bytes.Contains(data, []byte(k+":")) || bytes.Contains(data, []byte(`"`+k+`"`)) {
			return true
		}
	}
	return false
}

func (specFile) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	return ParseSpec(data, ref)
}
