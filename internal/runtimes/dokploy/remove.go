package dokploy

import (
	"context"
	"fmt"

	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
)

// Remove deletes the app's applications from Dokploy (application.delete: their services,
// routes and schedules) and, with deleteData, its databases (<type>.remove) (runtimes.Remover).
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
	var kept []string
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
