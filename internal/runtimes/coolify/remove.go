package coolify

import (
	"context"
	"fmt"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
)

// Remove deletes the app's applications from Coolify (their containers, routes and scheduled
// tasks) and, with deleteData, their persistent storages (delete_volumes), its databases and
// their volumes (runtimes.Remover). Only the
// resources the deploy record names, in the app's own project and environment, are touched;
// the project itself stays (it holds the kept databases), and so does Coolify.
func (Runtime) Remove(ctx context.Context, d *runtimes.Deployment, deleteData bool) ([]string, error) {
	if err := selfhosted.LoadRecord(ctx, d, RecordFile); err != nil {
		return nil, err
	}
	dp, flush, err := newDeployer(d)
	if err != nil {
		return nil, err
	}
	defer flush()
	if err := dp.connect(ctx); err != nil {
		return nil, err
	}
	if err := dp.project(ctx, false); err != nil {
		return nil, err
	}
	var apps []coolifyApp
	if err := dp.api.Do(ctx, "GET", "/applications", nil, &apps); err != nil {
		return nil, err
	}
	for _, a := range dp.spec.Applications {
		for _, x := range apps {
			if x.Name != a.Name || x.EnvironmentID != dp.envID {
				continue
			}
			dp.progress("remove", "deleting application %s", a.Name)
			path := fmt.Sprintf("/applications/%s?delete_volumes=%t&delete_connected_networks=false", x.UUID, deleteData)
			if err := dp.api.Do(ctx, "DELETE", path, nil, nil); err != nil {
				return nil, err
			}
		}
	}
	var dbs []coolifyDB
	if err := dp.api.Do(ctx, "GET", "/databases", nil, &dbs); err != nil {
		return nil, err
	}
	var kept []string
	if !deleteData {
		for _, a := range dp.spec.Applications {
			for _, v := range a.Volumes {
				kept = append(kept, fmt.Sprintf("Persistent storage %s of %s (mounted at %s), kept as a Docker volume (find it with: docker volume ls | grep %s)", v.Name, a.Name, v.Path, v.Name))
			}
		}
	}
	for _, db := range dp.spec.Databases {
		for _, x := range dbs {
			if x.Name != db.Name || x.EnvironmentID != dp.envID {
				continue
			}
			if !deleteData {
				kept = append(kept, fmt.Sprintf("Coolify database %s (%s) in project %s, still running with its volume (delete it in Coolify)", db.Name, x.UUID, dp.spec.Project))
				continue
			}
			dp.progress("remove", "deleting database %s and its volume", db.Name)
			if err := dp.api.Do(ctx, "DELETE", "/databases/"+x.UUID+"?delete_volumes=true&delete_connected_networks=false", nil, nil); err != nil {
				return nil, err
			}
		}
	}
	return kept, nil
}
