package dokku

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Remove takes the app off the server (runtimes.Remover): the database services it created
// (listed in its dokku-services file) are unlinked, the app is destroyed (`dokku apps:destroy
// --force`: its containers, routes and settings), and with deleteData those services are
// destroyed too. Services the app didn't create, Dokku itself and other apps are untouched.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	app := shq(d.Bundle.App)
	var list bytes.Buffer
	if err := d.Server.Run(ctx, "cat "+shq(d.Bundle.Dir+"/dokku-services")+" 2>/dev/null || true\n", &list); err != nil {
		return nil, err
	}
	type service struct{ plugin, name string }
	var services []service
	for _, line := range strings.Split(list.String(), "\n") {
		// "<plugin> <service>", as deploy.sh writes it (a plugin name is lowercase letters).
		if f := strings.Fields(line); len(f) == 2 && f[0] != "" && strings.Trim(f[0], "abcdefghijklmnopqrstuvwxyz") == "" {
			services = append(services, service{f[0], f[1]})
		}
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("set -euo pipefail")
	for _, s := range services {
		w(`if dokku %s:linked %s %s >/dev/null 2>&1; then dokku %s:unlink %s %s; fi`, s.plugin, shq(s.name), app, s.plugin, shq(s.name), app)
	}
	w("if dokku apps:exists %s >/dev/null 2>&1; then dokku apps:destroy %s --force; fi", app, app)
	if deleteData {
		for _, s := range services {
			w(`if dokku %s:exists %s >/dev/null 2>&1; then dokku %s:destroy %s --force; fi`, s.plugin, shq(s.name), s.plugin, shq(s.name))
		}
	}
	if err := d.Server.Run(ctx, b.String(), d.Output); err != nil {
		return nil, err
	}
	if deleteData {
		return nil, nil
	}
	var kept []string
	for _, s := range services {
		kept = append(kept, fmt.Sprintf("Dokku %s service %s, still running, data in /var/lib/dokku/services/%s/%s (delete it with: dokku %s:destroy %s)",
			s.plugin, s.name, s.plugin, s.name, s.plugin, s.name))
	}
	return kept, nil
}
