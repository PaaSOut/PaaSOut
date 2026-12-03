package gotchas

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// volumeArchive is the file a volume's data is copied through.
func volumeArchive(v model.Volume) string { return model.Slug(v.Name) + ".tgz" }

// serverVolume says where a volume lives on the server with the target runtime, and the command
// that restores its archive into it there.
func serverVolume(in Input, v model.Volume) (where, restore string) {
	dir, app := "", in.Name
	if app == "" {
		app = in.App.Name
	}
	switch in.Runtime {
	case "kamal":
		dir = "/opt/paasout/volumes/" + model.Slug(app) + "/" + model.Slug(v.Name)
	case "dokku":
		dir = "/var/lib/dokku/data/storage/" + model.VolumeName(app, v.Name)
	}
	if dir != "" {
		return "directory " + dir, "ssh root@<server> 'mkdir -p " + dir + " && tar xz -C " + dir + "' < " + volumeArchive(v)
	}
	name := model.VolumeName(app, v.Name) // compose, coolify and dokploy: a Docker volume
	return "Docker volume " + name, "ssh root@<server> 'docker run --rm -i -v " + name + ":/v alpine tar xz -C /v' < " + volumeArchive(v)
}

// volumeFindings are the findings for the volumes an app's components write to: where each is
// mounted on the server, that its data isn't copied (with the commands that copy it: export
// archives a volume on the old platform into volumeArchive), and which components run several
// instances on one volume. With --skip volumes, nothing is mounted: files written there are lost.
func volumeFindings(in Input, platform string, export func(c *model.Component, v model.Volume) string) []Finding {
	var comps, at, mounted, copies []string
	copied := map[string]bool{}
	for i := range in.App.Components {
		c := &in.App.Components[i]
		for _, v := range c.Volumes {
			comps = append(comps, c.Name)
			at = append(at, c.Name+": "+v.Path)
			where, restore := serverVolume(in, v)
			mounted = append(mounted, c.Name+": "+v.Path+" ("+where+")")
			if !copied[v.Name] {
				copied[v.Name] = true
				copies = append(copies, fmt.Sprintf("%s (%s, %s): `%s`, then `%s`", v.Name, c.Name, v.Path, export(c, v), restore))
			}
		}
	}
	if len(comps) == 0 {
		return nil
	}
	comps = dedupeStrings(comps)
	if slices.Contains(in.Skip, "volumes") {
		return []Finding{{Severity: Warning, Components: comps,
			Detail: "Components write to " + platform + " volumes (" + strings.Join(at, ", ") + "). With --skip volumes PaaSOut doesn't mount them, so files written there are lost on every redeploy, and the data on " + platform + " isn't copied.",
			Fix:    "Keep those files in object storage (S3, R2, Spaces) instead, or plan without --skip volumes."}}
	}
	out := []Finding{
		{Severity: Info, Handled: true, Components: comps, Title: "Volumes are mounted on the server",
			Detail: "Each volume is mounted at the same path on the server and kept across deploys and rollbacks; components that shared one share it there: " + strings.Join(mounted, "; ") + "."},
		{Severity: Warning, Components: comps, Title: "Volume data is NOT copied",
			Detail: "The volumes start empty on the server: the files in them (uploads, SQLite databases) stay on " + platform + ".",
			Fix:    "Copy each one across with writes stopped on " + platform + " (just before switching DNS): " + strings.Join(copies, "; ") + ". Skip this for files you moved to object storage."},
	}
	for _, c := range in.App.Components {
		if c.Instances > 1 && len(c.Volumes) > 0 {
			out = append(out, Finding{Severity: Warning, Components: []string{c.Name}, Title: c.Name + " runs several instances on one volume",
				Detail: fmt.Sprintf("%s runs %d instances, which share its volumes on the one server (on %s each instance may have had a disk of its own).", c.Name, c.Instances, platform),
				Fix:    "Fine for uploads. Files only one process may write (SQLite, lock files) need a single instance."})
		}
	}
	return out
}
