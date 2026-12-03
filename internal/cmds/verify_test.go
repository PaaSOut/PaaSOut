package cmds

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// An app on Coolify, Dokploy, Kamal or Dokku has a paasout.json but no compose.yml in its
// directory: verify must still read the manifest instead of failing on `docker compose ps`.
func TestVerifyScriptWithoutCompose(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "paasout.json"), []byte(`{"app":"shop","runtime":"coolify"}`), 0o644)
	out, err := exec.Command("bash", "-c", verifyScript(dir)).CombinedOutput()
	if err != nil {
		t.Fatalf("verify fails for an app without compose.yml: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"runtime":"coolify"`) {
		t.Errorf("manifest not read: %s", out)
	}
	if got := (verifyResult{App: "shop", Server: "apps-1", Runtime: "coolify"}).text(); !strings.Contains(got, "containers run by coolify") {
		t.Errorf("text: %s", got)
	}
}
