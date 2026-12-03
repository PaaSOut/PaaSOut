package gotchas

import (
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// renderKind is the Origin.Kind of apps read from Render (API or Blueprint).
const renderKind = "render"

func init() {
	on := []string{renderKind}
	register(Rule{ID: "render-repo-unknown", Title: "No repository to build from", Sources: on, Check: checkRenderRepo})
	register(Rule{ID: "render-persistent-disks", Title: "Render persistent disks", Sources: on, Check: checkRenderDisks})
	register(Rule{ID: "render-private-services", Title: "Private services on Render's private network", Sources: on, Check: checkRenderPrivate})
	register(Rule{ID: "render-unrouted-services", Title: "Web services without a custom domain", Sources: on, Check: checkRenderUnrouted})
	register(Rule{ID: "render-postgres", Title: "Render Postgres stays at Render", Sources: on, Check: checkRenderPostgres})
	register(Rule{ID: "render-preview-environments", Title: "Preview environments", Sources: on, Check: checkRenderPreviews})
	register(Rule{ID: "render-free-sleep", Title: "Free web services slept when idle", Sources: on, Check: checkRenderFree})
	register(Rule{ID: "render-cron-utc", Title: "Render cron jobs run in UTC", Sources: on, Check: checkRenderCron})
	register(Rule{ID: "render-initial-deploy-hook", Title: "Initial deploy hooks ran once", Sources: on, Check: checkRenderInitialHook})
	register(Rule{ID: "render-suspended", Title: "Suspended services", Sources: on, Check: checkRenderSuspended})
}

func renderList(in Input, key string) []string {
	if v := in.App.Extra[key]; v != "" {
		return strings.Split(v, ",")
	}
	return nil
}

func checkRenderRepo(in Input) []Finding {
	if in.App.Extra["needs_repo"] == "" {
		return nil
	}
	return []Finding{{Severity: Blocker,
		Detail: "render.yaml doesn't name a repo for some services, and its directory has no git remote PaaSOut could use instead.",
		Fix:    "Analyze a git checkout with an origin remote, or add `repo:` (and `branch:`) to each service in render.yaml.",
	}}
}

func checkRenderDisks(in Input) []Finding {
	disks := renderList(in, "disks")
	if len(disks) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "These services wrote to a Render persistent disk: " + strings.Join(disks, "; ") + ". Its files aren't copied, and the generated containers have no volume there, so files written to that path are lost on every deploy.",
		Fix:    "Add a named volume at the same mount path in the app's compose.yml (`paasout export` writes it), then copy the data over: from a Render shell, tar the mount path and restore it into the volume before cutover.",
	}}
}

func checkRenderPrivate(in Input) []Finding {
	ps := renderList(in, "private_services")
	if len(ps) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Handled: true, Components: ps,
		Detail: "Private services (" + strings.Join(ps, ", ") + ") were reachable only on Render's private network, as <name>:<port>. On the server they get no public route and answer at <app>-<component>:<port> on the app's Docker network; fromService host/hostport references are rewired to that.",
		Fix:    "Search the code and env values for Render internal hostnames (the service's slug, e.g. api-a1b2:10000) and replace them with the server's hostname for that component.",
	}}
}

func checkRenderUnrouted(in Input) []Finding {
	un := renderList(in, "unrouted")
	if len(un) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning, Components: un,
		Detail: "These web services had their own onrender.com URL and no custom domain. On the server one service takes the app's preview URL and unclaimed hosts, so these aren't reachable from outside.",
		Fix:    "Give each a custom domain (domains: in render.yaml, or on Render) and analyze again.",
	}}
}

func checkRenderPostgres(in Input) []Finding {
	dbs := renderList(in, "render_postgres")
	if len(dbs) == 0 {
		return nil
	}
	f := Finding{Severity: Warning,
		Detail: "Render Postgres (" + strings.Join(dbs, ", ") + ") stays at Render and keeps its data there; the new server connects to it over the internet. Free Render Postgres databases expire after 30 days.",
		Fix:    "Put the database's External Database URL (Render Dashboard > the database > Connect) in --env-file as the variables that referenced it. To move the data instead, pg_dump with that URL and restore into a database on the server.",
	}
	if private := renderList(in, "render_postgres_private"); len(private) > 0 {
		f.Detail += " " + strings.Join(private, ", ") + " only accept(s) connections from Render's private network (ipAllowList: [])."
		f.Fix = "Add the new server's IP to the database's Access Control (ipAllowList) first. " + f.Fix
	}
	return []Finding{f}
}

func checkRenderPreviews(in Input) []Finding {
	if in.App.Extra["previews"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Render created preview environments (or service previews) for pull requests. The server runs one copy of the app; there are no previews.",
		Fix:    "Keep previews on Render for now, or build them in CI (a second app name on the same server per branch).",
	}}
}

func checkRenderFree(in Input) []Finding {
	free := renderList(in, "free_plan")
	if len(free) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Handled: true, Components: free,
		Detail: "These ran on Render's free plan, which spins web services down after 15 minutes without traffic. On the server they stay up, so the first request after a quiet spell is no longer slow; anything that relied on the restart (e.g. clearing local files) no longer happens.",
	}}
}

func checkRenderCron(in Input) []Finding {
	var comps []string
	for _, c := range in.App.ComponentsOf(model.KindJob) {
		if c.Trigger == model.TriggerSchedule {
			comps = append(comps, c.Name)
		}
	}
	if len(comps) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Handled: true, Components: comps,
		Detail: "Render runs cron jobs in UTC. New servers use UTC too, so the schedules keep firing at the same times.",
		Fix:    "On an existing server, check `timedatectl`: if its time zone isn't UTC, shift the hours in the schedules (cron uses the server's time zone).",
	}}
}

func checkRenderInitialHook(in Input) []Finding {
	jobs := renderList(in, "initial_deploy_hook")
	if len(jobs) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning, Components: jobs,
		Detail: "initialDeployHook commands ran once, after the service's first deploy on Render (often to seed data). PaaSOut keeps them as manual jobs and never runs them on deploys.",
		Fix:    "If the new database needs it, run it once: `ssh <server> 'cd /opt/paasout/apps/<app> && docker compose run --rm <job>'`.",
	}}
}

func checkRenderSuspended(in Input) []Finding {
	s := renderList(in, "suspended")
	if len(s) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Components: s,
		Detail: "These services are suspended on Render. They're migrated like the others and will run on the server.",
		Fix:    "Leave them out of the reference if they shouldn't run.",
	}}
}
