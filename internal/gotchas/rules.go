package gotchas

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/paasout/paasout/internal/bindings"
	"github.com/paasout/paasout/internal/model"
)

const doKind = "digitalocean-app-platform"

func init() {
	register(Rule{ID: "bindable-variables", Title: "Platform-provided variables", Check: checkBindings})
	register(Rule{ID: "secrets-required", Title: "Secret values must be supplied", Check: checkSecrets})
	register(Rule{ID: "release-jobs", Title: "Pre-deploy and post-deploy jobs", Check: checkReleaseJobs})
	register(Rule{ID: "scheduled-jobs", Title: "Scheduled jobs", Check: checkScheduled})
	register(Rule{ID: "deploy-on-push", Title: "Automatic deploys on git push", Check: checkDeployOnPush})
	register(Rule{ID: "private-repo-access", Title: "The server needs access to the repository", Check: checkRepoAccess})
	register(Rule{ID: "buildpack-build", Title: "Built without a Dockerfile (buildpack)", Check: checkBuildpack})
	register(Rule{ID: "private-registry", Title: "Image in a private registry", Check: checkRegistry})
	register(Rule{ID: "scaling", Title: "Instances and autoscaling", Check: checkScaling})
	register(Rule{ID: "managed-database", Title: "Managed database", Check: checkManagedDB})
	register(Rule{ID: "vpc-private-network", Title: "App uses a private network (VPC)", Sources: []string{doKind}, Check: checkVPC})
	register(Rule{ID: "app-calls-paas-api", Title: "The app calls the PaaS's own API", Check: checkPaaSAPI})
	register(Rule{ID: "real-ip-header", Title: "Visitor IP header set by the platform", Check: checkRealIP})
	register(Rule{ID: "domains-cutover", Title: "Custom domains move with a DNS change", Check: checkDomains})
	register(Rule{ID: "static-sites", Title: "Static sites", Check: checkStatic})
	register(Rule{ID: "platform-extras", Title: "Platform features with no direct equivalent", Check: checkExtras})
	register(Rule{ID: "health-checks", Title: "Health checks", Check: checkHealth})
	register(Rule{ID: "deploy-downtime", Title: "Deploys restart containers", Check: checkDowntime})
	register(Rule{ID: "repo-spec-may-be-stale", Title: "A repo's spec file can miss console changes", Sources: []string{doKind}, Check: checkRepoSpec})
	register(Rule{ID: "unmapped-settings", Title: "Settings PaaSOut didn't recognise", Check: checkUnmapped})
}

func checkBindings(in Input) []Finding {
	handled, unknown, vars := map[string]bool{}, map[string]bool{}, map[string]bool{}
	managed, managedVars := map[string]bool{}, map[string]bool{}
	for _, e := range in.App.AllEnv() {
		for _, b := range e.Bindings {
			if bindings.FromManagedDB(in.App, b) {
				managed[b] = true
				managedVars[e.Key] = true
			} else if bindings.Known(in.App, b) {
				handled[b] = true
			} else {
				unknown[b] = true
				vars[e.Key] = true
			}
		}
	}
	var out []Finding
	if len(handled) > 0 {
		out = append(out, Finding{
			Severity: Info, Handled: true,
			Detail: "These ${...} variables are filled in on the new server: " + join(handled) + ". ${_self.COMMIT_HASH} becomes the deployed git commit; component URLs become private hostnames on the server's Docker network.",
		})
	}
	if len(managed) > 0 {
		out = append(out, Finding{
			Severity: Warning, Title: "Managed database variables come from you",
			Detail: "These ${...} variables point at a managed database that stays where it is: " + join(managed) + ". The new server can't compute them.",
			Fix:    "Set " + join(managedVars) + " in your --env-file with the cluster's connection values (from its Connection Details).",
		})
	}
	if len(unknown) > 0 {
		out = append(out, Finding{
			Severity: Warning, Title: "Variables PaaSOut can't fill in",
			Detail: "These ${...} references don't match a component, database or known platform variable: " + join(unknown) + ".",
			Fix:    "Set " + join(vars) + " in your --env-file: PaaSOut treats them as secrets the app needs.",
		})
	}
	return out
}

func checkSecrets(in Input) []Finding {
	names := in.App.SecretNames()
	if len(names) == 0 {
		return nil
	}
	return []Finding{{
		Severity: Info,
		Detail:   fmt.Sprintf("%d secret(s) were set on the platform: %s. Their values are never read into reports or shown to agents.", len(names), strings.Join(names, ", ")),
		Fix:      "Put their values in a .env file and pass --env-file when you apply; the values go straight to the server.",
	}}
}

func checkReleaseJobs(in Input) []Finding {
	var out []Finding
	for _, c := range in.App.ComponentsOf(model.KindJob) {
		switch c.Trigger {
		case model.TriggerPreDeploy:
			out = append(out, Finding{Severity: Info, Handled: true, Components: []string{c.Name},
				Detail: fmt.Sprintf("Job %q runs before each deploy (e.g. migrations). PaaSOut runs it after the build and before new containers start; if it fails, the old version keeps running.", c.Name)})
		case model.TriggerPostDeploy:
			out = append(out, Finding{Severity: Info, Handled: true, Components: []string{c.Name},
				Detail: fmt.Sprintf("Job %q runs after each successful deploy; PaaSOut does the same.", c.Name)})
		case model.TriggerFailedDeploy:
			out = append(out, Finding{Severity: Info, Handled: true, Components: []string{c.Name},
				Detail: fmt.Sprintf("Job %q runs when a deploy fails; PaaSOut runs it when the pre-deploy step or startup fails.", c.Name)})
		}
	}
	return out
}

func checkScheduled(in Input) []Finding {
	var out []Finding
	var jobs []string
	for _, c := range in.App.ComponentsOf(model.KindJob) {
		if c.Trigger != model.TriggerSchedule {
			continue
		}
		if c.Schedule != "" {
			jobs = append(jobs, c.Name)
		}
		out = append(out, Finding{Severity: Info, Handled: true, Components: []string{c.Name},
			Detail: fmt.Sprintf("Job %q runs on the schedule %q. PaaSOut adds a cron entry on the server (/etc/cron.d) that runs it in a fresh container.", c.Name, c.Schedule)})
		if tz := c.TimeZone; tz != "" && tz != "UTC" && tz != "Etc/UTC" {
			out = append(out, Finding{Severity: Warning, Title: "Scheduled job time zone", Components: []string{c.Name},
				Detail: fmt.Sprintf("Job %q is scheduled in %s; cron on the server uses the server's time zone (UTC on new servers).", c.Name, tz),
				Fix:    "Shift the hour in the schedule to UTC, or set the server's time zone (timedatectl set-timezone " + tz + ") if every app on it agrees."})
		}
	}
	if len(jobs) > 0 {
		out = append(out, Finding{Severity: Warning, Title: "Scheduled jobs run on both sides until the old app stops", Components: jobs,
			Detail: "Apply turns these jobs on, and the old app still runs them too: " + strings.Join(jobs, ", ") + ". With a database that stays where it is, both runs change the same data. With one that moves, the server's run works on the test copy, but can still send emails or charge cards.",
			Fix: "If a job isn't safe to run twice, turn it off on the server right after apply, and on again once the old app's jobs are stopped and cutover is done: " + pauseJobs(in) +
				" If even one double run would hurt, stop the job on the old platform before apply. Steps: `paasout docs cutover`."})
	}
	return out
}

// pauseJobs says how to turn an app's scheduled jobs off and on again on the server.
func pauseJobs(in Input) string {
	app := in.Name
	if app == "" && in.App != nil {
		app = in.App.Name
	}
	app = model.Slug(app)
	switch in.Runtime {
	case "compose", "kamal":
		return fmt.Sprintf("`rm /etc/cron.d/paasout-%[1]s` turns them off, `install -m 644 /opt/paasout/apps/%[1]s/crontab /etc/cron.d/paasout-%[1]s` turns them on (so does any deploy).", app)
	case "coolify":
		return "disable and enable each one under the application's Scheduled Tasks in Coolify."
	case "dokploy":
		return "disable and enable each one under the application's Schedules in Dokploy (applying again enables them)."
	case "dokku":
		return fmt.Sprintf("`dokku cron:set %[1]s maintenance true` turns them off, `dokku cron:set %[1]s maintenance false` turns them on.", app)
	}
	return "how depends on the runtime."
}

func checkDeployOnPush(in Input) []Finding {
	var comps, branches, unknown []string
	for _, c := range in.App.Components {
		switch g := c.Build.Git; {
		case g == nil:
		case g.DeployOnPush:
			comps = append(comps, c.Name)
			if !slices.Contains(branches, g.Branch) {
				branches = append(branches, g.Branch)
			}
		case g.DeployOnPushUnknown:
			unknown = append(unknown, c.Name)
		}
	}
	var out []Finding
	if len(unknown) > 0 {
		out = append(out, Finding{Severity: Warning, Title: "Deploy on push is off", Components: unknown,
			Detail: "The source doesn't say whether a push to the branch deployed the app (Heroku's API and railway.json don't record it), so PaaSOut leaves deploy on push off.",
			Fix:    "Redeploy after a push: " + redeployHow(in.Runtime) + "."})
	}
	if len(comps) == 0 {
		return out
	}
	was := "On the platform, every push to " + strings.Join(branches, ", ") + " deployed automatically."
	skipped := slices.Contains(in.Skip, "deploy-on-push")
	switch {
	case in.Runtime == "coolify" || in.Runtime == "dokploy":
		return out // the runtime turns on its own auto-deploy, and its plan says how to connect the webhook
	case (in.Runtime == "" || in.Runtime == "compose") && !skipped:
		return append(out, Finding{Severity: Info, Handled: true, Components: comps,
			Detail: was + " On the server, a cron job checks the branch every minute (git ls-remote: no webhook, open port or new key) and runs deploy.sh when it moves; a commit whose deploy fails isn't retried until the next push. Log: /opt/paasout/apps/<app>/autodeploy.log.",
			Fix:    "To leave it out, plan with --skip deploy-on-push."})
	}
	f := Finding{Severity: Warning, Components: comps, Detail: was}
	switch in.Runtime {
	case "kamal":
		f.Detail += " Kamal deploys only when it's run."
	case "dokku":
		f.Detail += " Dokku deploys on a `git push` to the server, but nothing watches your repo."
	default:
		f.Detail += " --skip deploy-on-push leaves it off."
	}
	f.Fix = "Redeploy after a push: " + redeployHow(in.Runtime) + "; or add the generated GitHub Action (extras/github-actions-deploy.yml in the app's files; `paasout export` writes it)."
	if in.Runtime == "kamal" || in.Runtime == "dokku" {
		f.Fix += " The compose runtime checks the branch every minute and redeploys by itself."
	}
	return append(out, f)
}

// redeployHow says how to redeploy an app by hand on a runtime.
func redeployHow(runtime string) string {
	const script = "`ssh <server> /opt/paasout/apps/<app>/deploy.sh`"
	switch runtime {
	case "kamal":
		return "`kamal deploy` from your checkout (with the generated config/deploy.yml and .kamal/ copied in), or " + script
	case "dokku":
		return script + ", which fetches the branch and hands it to Dokku with the generated app.json and Procfile (a plain `git push dokku` from your checkout deploys too, but without them)"
	case "coolify", "dokploy":
		return "turn on auto-deploy for the app in " + strings.ToUpper(runtime[:1]) + runtime[1:] + ", or press Redeploy there"
	}
	return script
}

func checkRepoAccess(in Input) []Finding {
	repos := map[string]bool{}
	for _, c := range in.App.Components {
		if c.Build.Git != nil {
			repos[c.Build.Git.Repo] = true
		}
	}
	if len(repos) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The server clones " + join(repos) + " to build the app. The PaaS had access through its GitHub app; the server doesn't yet.",
		Fix:    repoAccessFix(in.Runtime),
	}}
}

// repoAccessFix says which PAASOUT_GIT_TOKEN a private repo needs on a runtime, and where the
// token ends up (paasout docs deploy-on-push, "Private repositories", is the long version).
func repoAccessFix(runtime string) string {
	const contents = "a GitHub fine-grained token for the repo with Contents: Read"
	const admin = "a GitHub fine-grained token for the repo with Administration: Read and write (and Contents: Read)"
	const check = " Apply checks the token can do that before it creates or changes anything."
	switch runtime {
	case "compose", "dokku", "kamal":
		return "For a private repo, put a read-only token in your --env-file as PAASOUT_GIT_TOKEN: " + contents + ". It's kept on the server in the app's paasout.env (mode 0600) and handed to git in an HTTP header for github.com only, never on a command line or in git config."
	case "coolify":
		return "For a private repo, put a token in your --env-file as PAASOUT_GIT_TOKEN. On GitHub, PaaSOut makes a deploy key on the server, gives it to Coolify and adds it to the repo read-only, which needs admin rights on the repo: " + admin + "." + check + " On GitLab or Bitbucket, the token is given to Coolify as HTTPS credentials."
	case "dokploy":
		return "For a private GitHub repo, put a token in your --env-file as PAASOUT_GIT_TOKEN. PaaSOut makes a deploy key on the server, gives it to Dokploy and adds it to the repo read-only, which needs admin rights on the repo: " + admin + "." + check
	}
	return "For a private repo, put a GitHub token in your --env-file as PAASOUT_GIT_TOKEN. compose (the default), dokku and kamal need only Contents: Read, and keep the token on the server in the app's paasout.env (mode 0600). coolify and dokploy add a read-only deploy key to the repo instead, so their token needs Administration: Read and write (and Contents: Read). `paasout docs deploy-on-push` has the details."
}

func checkBuildpack(in Input) []Finding {
	var comps, custom []string
	for _, c := range in.App.Components {
		if c.Build.Git != nil && c.Build.Dockerfile == "" && c.Kind != model.KindStaticSite {
			comps = append(comps, c.Name)
			if c.Build.Command != "" {
				custom = append(custom, c.Name)
			}
		}
	}
	if len(comps) == 0 {
		return nil
	}
	detail := "These components were built by the platform's buildpack, with no Dockerfile. PaaSOut builds them with Cloud Native Buildpacks (heroku/builder:24, the closest match), which can pick different language versions or extensions."
	if len(custom) > 0 {
		detail += " The custom build command of " + strings.Join(custom, ", ") + " isn't run: buildpacks run the language's standard build (e.g. npm run build)."
	}
	return []Finding{{Severity: Warning, Components: comps,
		Detail: detail,
		Fix:    "Check the build output on the preview URL. For full control, add a Dockerfile to the repo and set dockerfile_path.",
	}}
}

func checkRegistry(in Input) []Finding {
	var out []Finding
	for _, c := range in.App.Components {
		if c.Build.Image == nil {
			continue
		}
		if strings.HasPrefix(c.Build.Image.Registry, "registry.digitalocean.com") || strings.HasPrefix(c.Build.Image.Registry, "ghcr.io") {
			out = append(out, Finding{Severity: Warning, Components: []string{c.Name},
				Detail: fmt.Sprintf("%q pulls %s from a private registry the platform had access to.", c.Name, c.Build.Image.String()),
				Fix:    "Log the server in to the registry (`docker login`), or put registry credentials in --env-file as PAASOUT_REGISTRY_USER and PAASOUT_REGISTRY_PASSWORD."})
		}
	}
	return out
}

func checkScaling(in Input) []Finding {
	var out []Finding
	for _, c := range in.App.Components {
		if c.Autoscale != nil {
			out = append(out, Finding{Severity: Warning, Components: []string{c.Name},
				Detail: fmt.Sprintf("%q autoscaled between %d and %d instances. One server runs a fixed number.", c.Name, c.Autoscale.Min, c.Autoscale.Max),
				Fix:    "PaaSOut runs the minimum. Size the server for your peak, and raise instances later if you need to."})
		}
		if c.Instances > 1 && c.Kind == model.KindService {
			out = append(out, Finding{Severity: Info, Handled: true, Components: []string{c.Name},
				Detail: fmt.Sprintf("%q ran %d instances. PaaSOut runs as many containers on the server and load-balances them; anything kept per instance (a file cache, local uploads, in-memory rate limits) is not shared between them.", c.Name, c.Instances)})
		}
	}
	return out
}

var dbEnvKeys = []string{"DATABASE_URL", "DB_HOST", "DB_URL", "POSTGRES_URL", "MYSQL_URL", "PGHOST", "REDIS_URL", "REDIS_HOST"}

func checkManagedDB(in Input) []Finding {
	var out []Finding
	for _, d := range in.App.Databases {
		if !d.Managed && d.Engine == model.EngineOther {
			out = append(out, Finding{Severity: Blocker, Title: "Database engine not supported on the server",
				Detail: fmt.Sprintf("%q is a dev database of an engine PaaSOut doesn't run (e.g. Kafka or OpenSearch).", d.Name),
				Fix:    "Keep it hosted (or move it to a hosted service) and put its connection values in --env-file; then mark it production/managed in the spec."})
			continue
		}
		if d.Moved {
			out = append(out, Finding{Severity: Info, Handled: true,
				Detail: fmt.Sprintf("Database %q (%s) moves onto the server: PaaSOut creates it there, points the app at it, and copies the data (a test copy now, the final one at `paasout cutover`).", d.Name, d.Engine),
				Fix:    "The old database must accept connections from the server during the copy (add the server to its trusted sources)."})
			continue
		}
		if d.Managed && d.Kept {
			out = append(out, Finding{Severity: Warning,
				Detail: fmt.Sprintf("Database %q (%s) stays where it is (--keep) and the new server connects to it.", d.Name, d.Engine),
				Fix:    "Add the server to its trusted sources (or the same VPC) and put its connection values in --env-file."})
			continue
		}
		if d.Managed {
			what := fmt.Sprintf("Database %q (%s, cluster %q) is a managed cluster outside the app.", d.Name, d.Engine, d.ClusterName)
			if d.Inferred {
				what = fmt.Sprintf("The app connects to %s through %s, set outside the spec (likely a managed cluster).", engineName(d.Engine), strings.Join(envKeyList(d.EnvKeys), ", "))
			}
			out = append(out, Finding{Severity: Warning,
				Detail: what + " By default it stays where it is and the new server connects to it.",
				Fix:    "Either keep it: add the server to its trusted sources (or the same VPC) and put its connection values in --env-file; or plan with --databases move to recreate it on the server and copy the data."})
		} else if slices.Contains(extraList(in.App, "databases_with_data"), d.Name) {
			out = append(out, Finding{Severity: Warning,
				Detail: fmt.Sprintf("Database %q (%s) is recreated on the server, with its data on a Docker volume, and ${%s.*} is wired to it. Its data is NOT copied: it starts empty, and the old one may hold real data.", d.Name, d.Engine, d.Name),
				Fix:    "If it holds data you need, dump and restore it before cutover (pg_dump | psql, mysqldump | mysql, or redis-cli --rdb), with writes stopped on the old one. A cache needs nothing."})
		} else {
			out = append(out, Finding{Severity: Info, Handled: true,
				Detail: fmt.Sprintf("Database %q (%s) was a dev database. PaaSOut runs %s on the server, with its data on a Docker volume, and wires ${%s.*} to it. It starts empty: dev databases hold no data worth moving.", d.Name, d.Engine, d.Engine, d.Name)})
		}
	}
	if len(in.App.Databases) == 0 {
		var keys []string
		for _, k := range dbEnvKeys {
			if in.App.HasEnv(k) {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			out = append(out, Finding{Severity: Warning,
				Detail: "The app connects to a database through " + strings.Join(keys, ", ") + ", set outside the spec (likely a managed cluster). It stays where it is.",
				Fix:    "Allow the new server in the database's trusted sources or firewall (or put the server in the same VPC and use the private host), and check any CA certificate setting still points at a valid file."})
		}
	}
	return out
}

func checkVPC(in Input) []Finding {
	if in.App.Extra["vpc"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app is attached to a VPC, so it may reach databases or services by private address only.",
		Fix:    "When PaaSOut creates the droplet it joins the same VPC automatically (or pass --vpc <id>); for an existing server, put it in that VPC or switch to public hosts with trusted sources.",
	}}
}

var paasAPIKeys = map[string]string{
	"DO_API_TOKEN": "DigitalOcean", "DIGITALOCEAN_TOKEN": "DigitalOcean", "DIGITALOCEAN_ACCESS_TOKEN": "DigitalOcean", "DO_APP_ID": "DigitalOcean",
	"HEROKU_API_KEY": "Heroku", "RENDER_API_KEY": "Render", "RAILWAY_TOKEN": "Railway", "FLY_API_TOKEN": "Fly.io", "VERCEL_TOKEN": "Vercel",
	"NETLIFY_AUTH_TOKEN": "Netlify",
}

func checkPaaSAPI(in Input) []Finding {
	found := map[string]bool{}
	for _, e := range in.App.AllEnv() {
		if p, ok := paasAPIKeys[e.Key]; ok {
			found[p+" ("+e.Key+")"] = true
		}
	}
	if len(found) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app holds an API token for " + join(found) + ", so it probably changes the platform itself (e.g. adds custom domains to the app spec). On the new server those calls do nothing useful.",
		Fix:    "Point that code at the new runtime instead: with Compose, domains are lines in the app's Caddyfile; Coolify has a REST API for domains. Check what the token is used for before cutover.",
	}}
}

var realIPRe = regexp.MustCompile(`(?i)do-connecting-ip|x-railway-|render-proxy|fly-client-ip`)

func checkRealIP(in Input) []Finding {
	hit := in.App.HasEnv("BEHIND_APP_PLATFORM")
	where := "BEHIND_APP_PLATFORM is set"
	if !hit && in.RepoDir != "" {
		if f := grepRepo(in.RepoDir, realIPRe); f != "" {
			hit, where = true, "the code reads a platform header ("+f+")"
		}
	}
	if !hit {
		return nil
	}
	return []Finding{{Severity: Info, Handled: true,
		Detail: "The app relies on the platform's proxy for the visitor's IP (" + where + "). PaaSOut's Caddy sets X-Forwarded-For and also sends do-connecting-ip, so code that reads it keeps working.",
		Fix:    "If Cloudflare sits in front, make sure the app trusts the server's proxy and reads CF-Connecting-IP where it should.",
	}}
}

func checkDomains(in Input) []Finding {
	if len(in.App.Domains) == 0 {
		return []Finding{{Severity: Info, Handled: true,
			Detail: "No custom domains: the app gets a preview URL on the server (https://<app>.<ip>.sslip.io)."}}
	}
	var names []string
	wildcard := false
	for _, d := range in.App.Domains {
		names = append(names, d.Name)
		wildcard = wildcard || d.Wildcard || strings.HasPrefix(d.Name, "*.")
	}
	out := []Finding{{Severity: Info, Handled: true,
		Detail: "Domains " + strings.Join(names, ", ") + " are served by Caddy with automatic HTTPS once DNS points at the server. Until cutover, test on the preview URL.",
		Fix:    "Lower the DNS TTL a day ahead; switch the records at cutover; keep the old app paused (not deleted) until you're sure.",
	}}
	if wildcard {
		out = append(out, Finding{Severity: Warning,
			Detail: "A wildcard domain needs a DNS-01 certificate, which needs API access to your DNS provider.",
			Fix:    "List the subdomains you use as separate domains in the spec before migrating; wildcard certificates aren't automated yet."})
	}
	return out
}

func checkStatic(in Input) []Finding {
	var comps []string
	for _, c := range in.App.ComponentsOf(model.KindStaticSite) {
		comps = append(comps, c.Name)
	}
	if len(comps) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Handled: true, Components: comps,
		Detail: "Static sites are built in a container and served by Caddy. The platform's CDN is gone: put Cloudflare in front if you relied on edge caching."}}
}

func checkExtras(in Input) []Finding {
	var out []Finding
	if n := in.App.Extra["functions"]; n != "" {
		out = append(out, Finding{Severity: Blocker,
			Detail: "The app has serverless functions, which need a function runtime.",
			Fix:    "Rewrite them as routes in a service, or keep them on the platform and migrate the rest."})
	}
	if in.App.Extra["log_destinations"] != "" {
		out = append(out, Finding{Severity: Warning,
			Detail: "Logs were forwarded to an external service.",
			Fix:    "Logs stay on the server (docker logs, rotated). Add a log shipper (e.g. Vector) if you need them elsewhere."})
	}
	if in.App.Extra["alerts"] != "" {
		out = append(out, Finding{Severity: Warning,
			Detail: "Platform alerts (deploy failed, high CPU, ...) aren't migrated.",
			Fix:    "Add an uptime monitor for the app's health URL, and the provider's droplet monitoring alerts."})
	}
	if in.App.Extra["cors"] != "" {
		out = append(out, Finding{Severity: Warning,
			Detail: "CORS headers were set by the platform's edge.",
			Fix:    "Set them in the app, or add a header block to the app's Caddyfile."})
	}
	if in.App.Extra["egress"] != "" {
		out = append(out, Finding{Severity: Warning,
			Detail: "The app had a dedicated egress IP, which partners may have allowlisted.",
			Fix:    "Give partners the new server's IP (or a reserved IP) before cutover."})
	}
	return out
}

func checkDowntime(in Input) []Finding {
	if in.Runtime != "compose" && in.Runtime != "" {
		return nil
	}
	return []Finding{{Severity: Info,
		Detail: "With plain Docker Compose, a deploy restarts each service's containers, which can mean a few seconds of errors. The platform did rolling deploys.",
		Fix:    "Fine for most apps. For zero-downtime deploys choose the coolify runtime, or run 2+ instances of web services."}}
}

func checkUnmapped(in Input) []Finding {
	if len(in.App.Unmapped) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "These settings were read but have no equivalent yet: " + strings.Join(in.App.Unmapped, ", ") + ".",
		Fix:    "Check whether the app depends on them; open an issue if PaaSOut should support one."}}
}

func envKeyList(m map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range m {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func join(m map[string]bool) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// grepRepo returns the first file (relative) under dir whose content matches re, skipping
// vendored and generated directories. It reads at most a few thousand files.
func grepRepo(dir string, re *regexp.Regexp) string {
	return grepFiles(dir, re, ".php", ".js", ".ts", ".py", ".rb", ".go", ".conf")
}

// grepFiles returns the first file (relative to dir) with one of exts that matches re.
func grepFiles(dir string, re *regexp.Regexp, exts ...string) string {
	found, n := "", 0
	skip := map[string]bool{".git": true, "node_modules": true, "vendor": true, "storage": true, "dist": true, "build": true}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if n++; n > 5000 {
			return filepath.SkipAll
		}
		if !slices.Contains(exts, filepath.Ext(p)) {
			return nil
		}
		data, err := os.ReadFile(p)
		if err == nil && len(data) < 2<<20 && re.Match(data) {
			found, _ = filepath.Rel(dir, p)
		}
		return nil
	})
	return found
}

func checkRepoSpec(in Input) []Finding {
	if in.App.Extra["live"] != "" {
		return nil
	}
	ref := strings.ReplaceAll(in.App.Source.Ref, "\\", "/")
	if !strings.Contains(ref, ".do/") {
		return nil // a spec saved from doctl, presumably live
	}
	return []Finding{{Severity: Warning,
		Detail: "This spec comes from the repo. Variables, secrets, domains and the VPC set in the App Platform console aren't in it, so PaaSOut can't see them.",
		Fix:    "Analyze the live spec instead: `doctl apps list` for the id, then `doctl apps spec get <app-id> > live.yaml` (secret values stay encrypted; only their names are read).",
	}}
}

// engineName names a database engine in a sentence.
func engineName(e model.Engine) string {
	switch e {
	case model.EnginePostgres:
		return "a Postgres database"
	case model.EngineMySQL:
		return "a MySQL database"
	case model.EngineRedis:
		return "a Redis database"
	case model.EngineValkey:
		return "a Valkey database"
	case model.EngineMongo:
		return "a MongoDB database"
	}
	return "a database (MySQL or Postgres: pass an env file with its values, or --db-engine)"
}
