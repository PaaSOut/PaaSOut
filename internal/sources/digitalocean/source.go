package digitalocean

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources"
	"gopkg.in/yaml.v3"
)

func init() { sources.Register(specFile{}) }

// specFile reads an App Platform spec file.
type specFile struct{}

func (specFile) Info() sources.Info {
	return sources.Info{
		Kind:    Kind,
		Name:    "digitalocean-spec",
		Title:   "DigitalOcean App Platform (app spec file)",
		Refs:    []string{".do/app.yaml", "path/to/repo (finds .do/app.yaml)", "app.yaml saved with: doctl apps spec get <app-id> > app.yaml"},
		Secrets: "Spec files never hold secret values (App Platform returns them encrypted), so supply them with --env-file.",
	}
}

func (specFile) Match(ref string) bool {
	ext := strings.ToLower(filepath.Ext(ref))
	if ext != ".yaml" && ext != ".yml" && ext != ".json" {
		return false
	}
	if b := strings.ToLower(filepath.Base(ref)); b == "render.yaml" || b == "render.yml" {
		return false // a Render Blueprint also has services:
	}
	data, err := os.ReadFile(ref)
	if err != nil || renderTypeRe.Match(data) {
		return false
	}
	// An App Platform spec has a top-level name plus one of the component lists.
	found := false
	for _, k := range []string{"services", "workers", "jobs", "static_sites"} {
		if bytes.Contains(data, []byte(k+":")) || bytes.Contains(data, []byte(`"`+k+`"`)) {
			found = true
		}
	}
	if !found {
		return false
	}
	// They're lists: a map of services is another format (a Docker Compose file).
	var top map[string]any
	if yaml.Unmarshal(data, &top) == nil {
		for _, k := range []string{"services", "workers", "jobs", "static_sites"} {
			if _, isMap := top[k].(map[string]any); isMap {
				return false
			}
		}
	}
	return true
}

// renderTypeRe matches a Render Blueprint service type line, which App Platform specs never have.
var renderTypeRe = regexp.MustCompile(`(?m)^\s*-?\s*type:\s*["']?(web|pserv|worker|cron|keyvalue|redis)["']?\s*$`)

func (specFile) Load(_ context.Context, ref string) (*model.App, error) {
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, err
	}
	return ParseSpec(data, ref)
}
