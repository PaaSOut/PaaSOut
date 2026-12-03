package kamal

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Remove takes the app off the server (runtimes.Remover): `kamal app remove` takes its routes
// off kamal-proxy and removes its containers and images, then its database accessories go:
// with deleteData through `kamal accessory remove all` (containers, images and data
// directories), otherwise only their containers, leaving the data directories. The accessories
// are the containers deploy.sh recorded in the app's accessories file (it checked their
// paasout.app label). kamal-proxy, the registry and other apps are untouched.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	dir := shq(d.Bundle.Dir)
	// Where each accessory keeps its data, read before anything goes.
	var mounts bytes.Buffer
	if err := d.Server.Run(ctx, "cd "+dir+" && if [ -s accessories ]; then for c in $(cat accessories); do "+
		`docker inspect -f '{{range .Mounts}}PAASOUT_DATA={{.Source}}{{println}}{{end}}' "$c" 2>/dev/null || true; done; fi`+"\n", &mounts); err != nil {
		return nil, err
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("set -euo pipefail")
	w("cd %s", dir)
	w("bin/kamal app remove")
	if deleteData {
		w("if [ -s accessories ]; then bin/kamal accessory remove all -y; fi")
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
	for _, line := range strings.Split(mounts.String(), "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "PAASOUT_DATA="); ok && p != "" {
			kept = append(kept, fmt.Sprintf("Database files in %s (delete them with: rm -rf %s)", p, shq(p)))
		}
	}
	return kept, nil
}
