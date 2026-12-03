package compose

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Remove takes the app off the server (runtimes.Remover): its routes leave the shared edge
// (checked by Caddy with every other app's routes before the reload, as deploy.sh does), then
// `docker compose down` removes its containers and network, and its own images go. Its volumes
// (databases, and persistent volumes named <app>--<volume>) stay unless deleteData: they are the
// volumes labelled with the app's Compose project, an exact match. The edge and other apps are
// untouched.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	if err := d.Server.Run(ctx, removeScript(d.Bundle.App, deleteData), d.Output); err != nil {
		return nil, err
	}
	if deleteData {
		return nil, nil
	}
	var out bytes.Buffer
	if err := d.Server.Run(ctx, "docker volume ls -q --filter label=com.docker.compose.project="+shq(project(d.Bundle.App))+"\n", &out); err != nil {
		return nil, err
	}
	var kept []string
	for _, v := range strings.Fields(out.String()) {
		kept = append(kept, fmt.Sprintf("Docker volume %s (delete it with: docker volume rm %s)", v, v))
	}
	return kept, nil
}

// project is the app's Compose project name (compose.yml's name).
func project(app string) string { return "paasout-" + app }

func removeScript(app string, deleteData bool) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	dir, edge := AppDir(app), "docker compose -f "+Root+"/edge/compose.yml"
	down := "docker compose -p " + shq(project(app)) + " down --remove-orphans"
	if deleteData {
		down += " -v"
	}
	w("set -euo pipefail")
	w(`fail() { printf 'paasout: %%s\n' "$*" >&2; exit 1; }`)
	w("cd %s", shq(dir))
	w("# The app's routes leave the edge first. Caddy checks the routes left (every other app's)")
	w("# before the reload; if it rejects them, the app's routes come back and nothing changes.")
	w("if [ -f Caddyfile ]; then")
	w("  mv Caddyfile Caddyfile.removed")
	w(`  if [ -n "$(%s ps -q caddy 2>/dev/null)" ]; then`, edge)
	w(`    if ! out=$(%s exec -T caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile 2>&1); then`, edge)
	w(`      mv Caddyfile.removed Caddyfile; printf '%%s\n' "$out" | tail -n 5 >&2`)
	w(`      fail "Caddy rejects the other apps' routes (see above), so the edge wasn't reloaded and nothing was removed"`)
	w("    fi")
	w(`    if ! %s exec -T caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile; then`, edge)
	w(`      mv Caddyfile.removed Caddyfile; %s exec -T caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile || true`, edge)
	w(`      fail "Caddy didn't reload without the app's routes; they are still live and nothing was removed"`)
	w("    fi")
	w("  fi")
	w("  rm -f Caddyfile.removed")
	w("fi")
	w("# The app's own images (paasout/%s--*), read from its compose file before it goes.", app)
	w(`imgs=""; if [ -f compose.yml ]; then imgs=$(docker compose config --images 2>/dev/null | grep '^paasout/' | sed 's/:[^:/]*$//' | sort -u || true); fi`)
	w("%s", down)
	if deleteData {
		w("docker volume ls -q --filter label=com.docker.compose.project=%s | xargs -r docker volume rm >/dev/null", shq(project(app)))
	}
	w(`for i in $imgs; do docker image ls -q "$i" | sort -u | xargs -r docker image rm -f >/dev/null 2>&1 || true; done`)
	return b.String()
}
