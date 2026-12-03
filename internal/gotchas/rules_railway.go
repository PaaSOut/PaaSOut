package gotchas

import (
	"regexp"
	"strings"
)

const railwayKind = "railway"

func init() {
	register(Rule{ID: "railway-internal-hosts", Title: "Railway private hostnames (*.railway.internal)", Sources: []string{railwayKind}, Check: checkRailwayInternal})
	register(Rule{ID: "railway-platform-env", Title: "RAILWAY_* variables Railway sets", Sources: []string{railwayKind}, Check: checkRailwayEnv})
	register(Rule{ID: "railway-volumes", Title: "Railway volumes hold data that must be moved", Sources: []string{railwayKind}, Check: checkRailwayVolumes})
	register(Rule{ID: "railway-builder", Title: "Nixpacks and Railpack builds", Sources: []string{railwayKind}, Check: checkRailwayBuilder})
	register(Rule{ID: "railway-database-access", Title: "Railway databases are private by default", Sources: []string{railwayKind}, Check: checkRailwayDB})
	register(Rule{ID: "railway-no-source", Title: "Services deployed from local files", Sources: []string{railwayKind}, Check: checkRailwayNoSource})
	register(Rule{ID: "railway-conflicting-variables", Title: "A variable set differently per service", Sources: []string{railwayKind}, Check: checkRailwayConflicts})
	register(Rule{ID: "railway-config-only", Title: "railway.json and railway.toml hold build settings only", Sources: []string{railwayKind}, Check: checkRailwayConfigOnly})
	register(Rule{ID: "railway-sleep", Title: "Serverless (app sleeping)", Sources: []string{railwayKind}, Check: checkRailwaySleep})
	register(Rule{ID: "railway-unrouted", Title: "Public services without a custom domain", Sources: []string{railwayKind}, Check: checkRailwayUnrouted})
	register(Rule{ID: "railway-multi-region", Title: "Replicas in several regions", Sources: []string{railwayKind}, Check: checkRailwayRegions})
}

func checkRailwayInternal(in Input) []Finding {
	keys := extraList(in.App, "railway_internal_hosts")
	if len(keys) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Variables " + strings.Join(keys, ", ") + " point at *.railway.internal hostnames, which only resolve on Railway's private network. References to this project's services and databases were rewritten; these weren't.",
		Fix:    "Set them in --env-file to the new hostnames: components are <app>-<component> on the server; databases that stay on Railway need their public TCP proxy address.",
	}}
}

var railwayEnvRe = regexp.MustCompile(`RAILWAY_[A-Z_]+`)

func checkRailwayEnv(in Input) []Finding {
	f := Finding{Severity: Info,
		Detail: "Railway sets RAILWAY_PUBLIC_DOMAIN, RAILWAY_PRIVATE_DOMAIN, RAILWAY_ENVIRONMENT_NAME, RAILWAY_GIT_COMMIT_SHA and other RAILWAY_* variables on every service. They aren't set on the server; references to the domains and commit were turned into PaaSOut's equivalents.",
		Fix:    "Code that reads them gets nothing on the server."}
	refs := extraList(in.App, "railway_platform_refs")
	if len(refs) > 0 {
		f.Severity = Warning
		f.Detail += " Variables " + strings.Join(refs, ", ") + " reference other RAILWAY_* values; they're read from Railway once at apply time and then frozen."
		f.Fix = "Check those values still make sense on the server, and override them in --env-file if not."
	}
	if in.RepoDir != "" {
		if file := grepRepo(in.RepoDir, railwayEnvRe); file != "" {
			f.Severity = Warning
			f.Detail += " The code reads RAILWAY_* variables (" + file + ")."
			f.Fix = "Set the ones it needs in --env-file (e.g. RAILWAY_PUBLIC_DOMAIN to your domain), or read PaaSOut-neutral names instead."
		}
	}
	return []Finding{f}
}

func checkRailwayVolumes(in Input) []Finding {
	vols := extraList(in.App, "volumes")
	if in.App.Extra["railway_volumes_unknown"] != "" {
		return []Finding{{Severity: Warning,
			Detail: "PaaSOut couldn't read the project's volumes, so it doesn't know whether a service writes to one.",
			Fix:    "Check the project canvas for volumes; any data on them must be copied to the server."}}
	}
	if len(vols) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Services write to Railway volumes (" + strings.Join(vols, ", ") + "). The data stays on Railway, and PaaSOut doesn't mount a volume for them, so files written there are lost on each redeploy.",
		Fix:    "Copy the data out before cutover (e.g. `railway ssh` and tar, or the volume's backup), add a volume for that path to the generated compose.yml, and restore it there.",
	}}
}

func checkRailwayBuilder(in Input) []Finding {
	b := extraList(in.App, "railway_builder")
	if len(b) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Railway built these services with " + strings.Join(b, " and ") + " (no Dockerfile). On the server they're built with Cloud Native Buildpacks, which detect the language the same way but can pick other versions or miss a custom Nixpacks/Railpack setting (nixpacks.toml, railpack.json, NIXPACKS_* variables). Railway also uses a Dockerfile at the root when there is one, whatever the builder says.",
		Fix:    "Check the build on the preview URL; pin versions (engines in package.json, .python-version, ...) or add a Dockerfile for full control.",
	}}
}

func checkRailwayDB(in Input) []Finding {
	var names []string
	for _, d := range in.App.Databases {
		if d.Managed {
			names = append(names, d.Name+" ("+string(d.Engine)+")")
		}
	}
	if len(names) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Databases " + strings.Join(names, ", ") + " stay on Railway, where they're private by default: the server can only reach them once public networking (a TCP proxy) is on, and traffic to them is billed as egress.",
		Fix:    "Turn on the database's TCP proxy and put its public URL (DATABASE_PUBLIC_URL, REDIS_PUBLIC_URL, ...) in --env-file under the names the app uses; or dump and restore the data onto the server (pg_dump, mysqldump, redis-cli --rdb) and drop the database from Railway after cutover.",
	}}
}

func checkRailwayNoSource(in Input) []Finding {
	comps := extraList(in.App, "railway_no_source")
	if len(comps) == 0 {
		return nil
	}
	return []Finding{{Severity: Blocker, Components: comps,
		Detail: "These services were deployed from local files (`railway up`), with no repository or image to rebuild them from.",
		Fix:    "Connect the service to its GitHub repository on Railway (or push an image) and analyze again; or analyze the repo's railway.json instead.",
	}}
}

func checkRailwayConflicts(in Input) []Finding {
	keys := extraList(in.App, "railway_conflicting_keys")
	if len(keys) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Services set " + strings.Join(keys, ", ") + " to different values. The server keeps one secrets file per app, so every component gets the same value (the first service's).",
		Fix:    "Rename the variable in one service, or set the component's value in the generated compose.yml.",
	}}
}

func checkRailwayConfigOnly(in Input) []Finding {
	if in.App.Extra["railway_config_file"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "This is one service's railway.json/railway.toml: variables, databases, other services and domains live in the Railway project and aren't in the file. Config as code is also deprecated on Railway.",
		Fix:    "Analyze railway:<project-id> (`paasout sources apps railway` lists them) to read the whole project, or supply the variables with --env-file.",
	}}
}

func checkRailwaySleep(in Input) []Finding {
	comps := extraList(in.App, "app_sleeping")
	if len(comps) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Components: comps,
		Detail: "These services slept when idle on Railway (serverless) and woke on the next request. On the server they run all the time.",
	}}
}

func checkRailwayUnrouted(in Input) []Finding {
	comps := extraList(in.App, "railway_unrouted")
	if len(comps) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning, Components: comps,
		Detail: "These services were public on a *.up.railway.app address only, while other services have custom domains, so PaaSOut has no hostname to route them on.",
		Fix:    "Give them a domain (add it to the app's Caddyfile.tmpl) or keep them private if only other services call them.",
	}}
}

func checkRailwayRegions(in Input) []Finding {
	regions := extraList(in.App, "regions")
	if len(regions) < 2 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Replicas ran in " + strings.Join(regions, ", ") + ". One server is in one region.",
		Fix:    "Pick the region nearest most users, and put a CDN in front for static assets.",
	}}
}
