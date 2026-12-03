package dokploy

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
)

type bashServer struct{ path string }

func (s bashServer) Run(_ context.Context, script string, out io.Writer) error {
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+s.path+":"+os.Getenv("PATH"))
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}
func (bashServer) Upload(context.Context, string, []byte, uint32) error { return nil }
func (bashServer) Host() string                                         { return "root@localhost" }

// Finding: Dokploy reports a deploy done once it has updated the Swarm service, before the
// rollout, and the job ran in `docker ps ... | head -1`: the old version's container.
func TestHookRunsInTheNewContainer(t *testing.T) {
	dir := t.TempDir()
	// The rollout: the first listing still shows only the old container, then the new one.
	stub := `#!/bin/sh
case "$1" in
ps) n=$(cat ` + dir + `/n 2>/dev/null || echo 0); echo $((n+1)) > ` + dir + `/n
    if [ "$n" = 0 ]; then echo oldcontainer; else printf 'newcontainer\noldcontainer\n'; fi;;
exec) echo "ran in $2";;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	dp := &deployer{d: &runtimes.Deployment{Server: bashServer{dir}, Progress: func(string, string) {}}, out: &out,
		apps: map[string]*app{"web": {AppName: "acme-web-x1y2z3"}}}
	if err := dp.hook(context.Background(), selfhosted.Hook{RunsIn: "web", Trigger: model.TriggerPreDeploy, Command: "migrate"}, []string{"oldcontainer"}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "ran in newcontainer") {
		t.Errorf("the job didn't run in the new container:\n%s", out.String())
	}
}
