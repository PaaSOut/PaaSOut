package compose_test

import (
	"path/filepath"
	"testing"

	_ "github.com/hillelcoren/paasout/internal/cmds" // every adapter, as in the binary
	"github.com/hillelcoren/paasout/internal/sources"
)

// TestRegistryPicksCompose checks that with every source registered, a compose file is read by
// this source and not by another that also accepts YAML with a services key.
func TestRegistryPicksCompose(t *testing.T) {
	for _, p := range []string{
		filepath.Join("..", "..", "..", "testdata", "compose", "acme-shop", "compose.yaml"),
		filepath.Join("..", "..", "..", "testdata", "compose", "images-only", "docker-compose.yml"),
	} {
		s := sources.For(p)
		if s == nil || s.Info().Name != "compose-file" {
			t.Errorf("%s: picked %v", p, s)
		}
	}
}
