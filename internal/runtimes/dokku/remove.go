package dokku

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Remove takes the app off the server (runtimes.Remover): the database services it created
// (listed in its dokku-services file) are unlinked, the app is destroyed (`dokku apps:destroy
// --force`: its containers, routes and settings), and with deleteData those services are
// destroyed too, and its persistent volumes' directories (the app's own storage mounts in
// StorageDir) deleted. Services the app didn't create, Dokku itself and other apps are untouched.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	app := shq(d.Bundle.App)
	var list bytes.Buffer
	if err := d.Server.Run(ctx, "cat "+shq(d.Bundle.Dir+"/dokku-services")+" 2>/dev/null || true\necho PAASOUT_STORAGE\n"+
		"if dokku apps:exists "+app+" >/dev/null 2>&1; then dokku storage:list "+app+"; fi\n", &list); err != nil {
		return nil, err
	}
	services, storage, _ := strings.Cut(list.String(), "PAASOUT_STORAGE")
	type service struct{ plugin, name string }
	var svcs []service
	for _, line := range strings.Split(services, "\n") {
		// "<plugin> <service>", as deploy.sh writes it (a plugin name is lowercase letters).
		if f := strings.Fields(line); len(f) == 2 && f[0] != "" && strings.Trim(f[0], "abcdefghijklmnopqrstuvwxyz") == "" {
			svcs = append(svcs, service{f[0], f[1]})
		}
	}
	// The app's volumes: its storage mounts of directories PaaSOut named <app>--<volume>.
	var volumes []string
	own := StorageDir + "/" + model.VolumeName(d.Bundle.App, "")
	for _, line := range strings.Split(storage, "\n") {
		host, _, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.HasPrefix(host, own) && !strings.ContainsAny(host[len(StorageDir)+1:], "/ ") {
			volumes = append(volumes, host)
		}
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("set -euo pipefail")
	for _, s := range svcs {
		w(`if dokku %s:linked %s %s >/dev/null 2>&1; then dokku %s:unlink %s %s; fi`, s.plugin, shq(s.name), app, s.plugin, shq(s.name), app)
	}
	w("if dokku apps:exists %s >/dev/null 2>&1; then dokku apps:destroy %s --force; fi", app, app)
	if deleteData {
		for _, s := range svcs {
			w(`if dokku %s:exists %s >/dev/null 2>&1; then dokku %s:destroy %s --force; fi`, s.plugin, shq(s.name), s.plugin, shq(s.name))
		}
		for _, v := range volumes {
			w("rm -rf %s", shq(v))
		}
	}
	if err := d.Server.Run(ctx, b.String(), d.Output); err != nil {
		return nil, err
	}
	if deleteData {
		return nil, nil
	}
	var kept []string
	for _, s := range svcs {
		kept = append(kept, fmt.Sprintf("Dokku %s service %s, still running, data in /var/lib/dokku/services/%s/%s (delete it with: dokku %s:destroy %s)",
			s.plugin, s.name, s.plugin, s.name, s.plugin, s.name))
	}
	for _, v := range volumes {
		kept = append(kept, fmt.Sprintf("Persistent volume %s (delete it with: rm -rf %s)", v, v))
	}
	return kept, nil
}
