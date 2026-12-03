package dokploy

import (
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
)

// Remove deletes the app's applications from Dokploy (application.delete: their services,
// routes and schedules) and, with deleteData, their volume mounts' Docker volumes and its
// databases (<type>.remove) (runtimes.Remover).
// Only the resources the deploy record names, in the app's own project and environment, are
// touched; the project stays (it holds the kept databases), and so does Dokploy.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	if err := selfhosted.LoadRecord(ctx, d, RecordFile); err != nil {
		return nil, err
	}
	dp, flush, err := newDeployer(d)
	if err != nil {
		return nil, err
	}
	defer flush()
	if err := dp.connect(ctx, false); err != nil {
		return nil, err
	}
	for _, a := range dp.spec.Applications {
		for _, x := range dp.env.Applications {
			if x.Name != a.Name {
				continue
			}
			dp.progress("remove", "deleting application %s", a.Name)
			if err := dp.api.Do(ctx, "POST", "/application.delete", map[string]any{"applicationId": x.ApplicationID}, nil); err != nil {
				return nil, err
			}
		}
	}
	// The applications' volume mounts are Docker volumes named model.VolumeName. They go by
	// exact name, once their services have stopped using them (Swarm removes tasks in the
	// background); a volume that's already gone is fine.
	var kept []string
	var vols strings.Builder
	for _, a := range dp.spec.Applications {
		for _, v := range a.Volumes {
			if !deleteData {
				kept = append(kept, fmt.Sprintf("Docker volume %s of %s, mounted at %s (delete it with: docker volume rm %s)", v.Name, a.Name, v.Path, v.Name))
				continue
			}
			n := selfhosted.Shq(v.Name)
			fmt.Fprintf(&vols, "for i in $(seq 1 40); do docker volume inspect %s >/dev/null 2>&1 || break; docker volume rm %s >/dev/null 2>&1 || sleep 3; done\n", n, n)
			fmt.Fprintf(&vols, "if docker volume inspect %s >/dev/null 2>&1; then echo \"paasout: volume %s is still in use\" >&2; exit 1; fi\n", n, v.Name)
		}
	}
	if vols.Len() > 0 {
		dp.progress("remove", "deleting the applications' volumes")
		if err := d.Server.Run(ctx, vols.String(), dp.out); err != nil {
			return nil, err
		}
	}
	for _, db := range dp.spec.Databases {
		id := dp.existingDB(db)
		if id == "" {
			continue
		}
		if !deleteData {
			kept = append(kept, fmt.Sprintf("Dokploy database %s in project %s, still running with its data (delete it in Dokploy)", db.Name, dp.spec.Project))
			continue
		}
		prefix, idField := dbKind(db.Engine)
		dp.progress("remove", "deleting database %s", db.Name)
		if err := dp.api.Do(ctx, "POST", "/"+prefix+".remove", map[string]any{idField: id}, nil); err != nil {
			return nil, err
		}
	}
	return kept, nil
}
