package digitalocean

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMatchSkipsComposeFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(p, []byte("services:\n  web:\n    image: nginx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if (specFile{}).Match(p) {
		t.Error("a compose file (services as a map) isn't an App Platform spec")
	}
	if !(specFile{}).Match(filepath.Join("..", "..", "..", "testdata", "digitalocean", "node-buildpack.yaml")) {
		t.Error("a spec must still match")
	}
}
