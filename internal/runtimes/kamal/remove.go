package kamal

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/paasout/paasout/internal/runtimes"
)

// Remove takes the app off the server (runtimes.Remover): `kamal app remove` takes its routes
// off kamal-proxy and removes its containers and images, then its database accessories go:
// with deleteData through `kamal accessory remove all` (containers, images and data
// directories) and its persistent volumes' directory (VolumeDir) with them; otherwise only the
// accessories' containers, leaving every data directory. The accessories are the containers
// deploy.sh recorded in the app's accessories file (it checked their paasout.app label).
// kamal-proxy, the registry and other apps are untouched.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	dir := shq(d.Bundle.Dir)
	volumes := path.Dir(VolumeDir(d.Bundle.App, "x")) // the app's own: /opt/paasout/volumes/<app>
	// Where each accessory and volume keeps its data, read before anything goes.
	var found bytes.Buffer
	if err := d.Server.Run(ctx, "cd "+dir+" && if [ -s accessories ]; then for c in $(cat accessories); do "+
		`docker inspect -f '{{range .Mounts}}PAASOUT_DATA={{.Source}}{{println}}{{end}}' "$c" 2>/dev/null || true; done; fi`+"\n"+
		"if [ -d "+shq(volumes)+" ]; then for v in "+shq(volumes)+"/*; do [ -d \"$v\" ] && echo \"PAASOUT_VOLUME=$v\"; done; fi; true\n", &found); err != nil {
		return nil, err
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("set -euo pipefail")
	w("cd %s", dir)
	// </dev/null: this script arrives on stdin and bin/kamal reads stdin (docker run -i), so without
	// it kamal swallows the lines below.
	w("bin/kamal app remove </dev/null")
	if deleteData {
		w("if [ -s accessories ]; then bin/kamal accessory remove all -y </dev/null; fi")
		w("rm -rf %s", shq(volumes))
	} else {
		w(`if [ -s accessories ]; then for c in $(cat accessories); do docker rm -f "$c" >/dev/null 2>&1 || true; done; fi`)
	}
	if err := d.Server.Run(ctx, b.String(), d.Output); err != nil {
		return nil, err
	}
	if deleteData {
		return nil, nil
	}
	var kept []string
	for _, line := range strings.Split(found.String(), "\n") {
		line = strings.TrimSpace(line)
		if p, ok := strings.CutPrefix(line, "PAASOUT_DATA="); ok && p != "" {
			kept = append(kept, fmt.Sprintf("Database files in %s (delete them with: rm -rf %s)", p, shq(p)))
		}
		if p, ok := strings.CutPrefix(line, "PAASOUT_VOLUME="); ok && p != "" {
			kept = append(kept, fmt.Sprintf("Persistent volume %s (delete it with: rm -rf %s)", p, shq(p)))
		}
	}
	return kept, nil
}
