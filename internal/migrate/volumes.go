package migrate

import (
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
)

func init() {
	Features["volumes"] = "persistent volumes at the paths the app used on its platform"
}

// withoutVolumes is a copy of the app whose components mount no volumes (--skip volumes).
func withoutVolumes(app *model.App) *model.App {
	out := *app
	out.Components = append([]model.Component(nil), app.Components...)
	for i := range out.Components {
		out.Components[i].Volumes = nil
	}
	return &out
}

// volumeAction is the plan's step for the app's volumes (nil when it has none), and the size
// the platform gave them, in GB (0 when it didn't say). A volume shared by components counts once.
func volumeAction(app *model.App) (*Action, int) {
	var uses []string
	users := map[string][]string{}
	paths := map[string]string{}
	sizeGB := 0
	for _, c := range app.Components {
		for _, v := range c.Volumes {
			if _, seen := users[v.Name]; !seen {
				uses = append(uses, v.Name)
				paths[v.Name] = v.Path
				sizeGB += v.SizeGB
			}
			users[v.Name] = append(users[v.Name], c.Name)
		}
	}
	if len(uses) == 0 {
		return nil, 0
	}
	var parts []string
	for _, n := range uses {
		parts = append(parts, fmt.Sprintf("%s at %s (%s)", n, paths[n], strings.Join(users[n], ", ")))
	}
	return &Action{ID: "volumes", Effect: commands.EffectCreate,
		Title:  fmt.Sprintf("Mount %d persistent volume(s): %s", len(uses), strings.Join(parts, "; ")),
		Detail: "Kept across deploys and rollbacks. They start empty: the gotchas say how to copy the old data in. Leave them out with --skip volumes."}, sizeGB
}

// volumeDiskFinding warns when the volumes the platform sized are larger than the server's free
// disk (when known). Disk use isn't known in advance, so it's only a note.
func volumeDiskFinding(sizeGB, freeGB int) []gotchas.Finding {
	if sizeGB == 0 || freeGB == 0 || sizeGB <= freeGB {
		return nil
	}
	return []gotchas.Finding{{Rule: "volume-disk", Severity: gotchas.Warning, Title: "Volumes may not fit on the server's disk",
		Detail: fmt.Sprintf("The platform gave the app's volumes %d GB; the server has %d GB of disk free. What they really hold is usually less.", sizeGB, freeGB),
		Fix:    "Check how much the old volumes hold (du -sh on the old platform), and pick a bigger server size or add disk if it won't fit."}}
}
