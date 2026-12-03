package gotchas

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// herokuKind is the Origin.Kind of apps read from Heroku (API or repo).
const herokuKind = "heroku"

func init() {
	on := []string{herokuKind}
	register(Rule{ID: "heroku-repo-unknown", Title: "Heroku doesn't say where the code lives", Sources: on, Check: checkHerokuRepo})
	register(Rule{ID: "heroku-release-phase", Title: "Heroku release phase", Sources: on, Check: checkHerokuRelease})
	register(Rule{ID: "heroku-ephemeral-filesystem", Title: "Dyno filesystems were ephemeral", Sources: on, Check: checkHerokuFilesystem})
	register(Rule{ID: "heroku-data-addons", Title: "Heroku Postgres and Key-Value Store stay at Heroku", Sources: on, Check: checkHerokuData})
	register(Rule{ID: "heroku-scheduler", Title: "Heroku Scheduler jobs aren't readable", Sources: on, Check: checkHerokuScheduler})
	register(Rule{ID: "heroku-eco-sleep", Title: "Eco dynos slept when idle", Sources: on, Check: checkHerokuEco})
	register(Rule{ID: "heroku-platform-vars", Title: "Heroku's dyno variables (DYNO, HEROKU_APP_NAME, ...)", Sources: on, Check: checkHerokuVars})
	register(Rule{ID: "heroku-postdeploy-once", Title: "app.json postdeploy ran once", Sources: on, Check: checkHerokuPostdeploy})
	register(Rule{ID: "heroku-addons", Title: "Other Heroku add-ons", Sources: on, Check: checkHerokuAddons})
	register(Rule{ID: "heroku-container-stack", Title: "heroku.yml isn't readable from the API", Sources: on, Check: checkHerokuContainer})
	register(Rule{ID: "heroku-optional-env", Title: "Optional app.json variables", Sources: on, Check: checkHerokuOptional})
	register(Rule{ID: "heroku-scaled-to-zero", Title: "Process types scaled to 0", Sources: on, Check: checkHerokuScaledToZero})
}

func checkHerokuScaledToZero(in Input) []Finding {
	list := in.App.Extra["scaled_to_zero"]
	if list == "" {
		return nil
	}
	return []Finding{{Severity: Info, Components: strings.Split(list, ","),
		Detail: "These process types were scaled to 0 on Heroku (" + strings.ReplaceAll(list, ",", ", ") + "), so they aren't migrated: nothing on the server runs them.",
		Fix:    "If one runs on demand (a console, a one-off task), run it in a fresh container: `docker compose run --rm web <command>` in the app's directory.",
	}}
}

func checkHerokuRepo(in Input) []Finding {
	if in.App.Extra["needs_repo"] == "" {
		return nil
	}
	return []Finding{{Severity: Blocker,
		Detail: "PaaSOut doesn't know which git repository to build from: Heroku's Platform API doesn't expose it (apps deploy by `git push heroku` or a GitHub integration), and the repo had no usable git remote or app.json repository.",
		Fix:    "Name the repo in the reference: heroku:<app>@<owner>/<repo>#<branch> for GitHub, or heroku:<app>@<clone-url>#<branch>. Or analyze your local checkout (the directory with app.json/Procfile); PaaSOut reads its origin remote and branch.",
	}}
}

func checkHerokuRelease(in Input) []Finding {
	var out []Finding
	for _, c := range in.App.ComponentsOf(model.KindJob) {
		if c.Trigger != model.TriggerPreDeploy || c.Name != "release" {
			continue
		}
		out = append(out, Finding{Severity: Info, Handled: true, Components: []string{c.Name},
			Detail: fmt.Sprintf("Heroku's release phase (%q) becomes a pre-deploy job: it runs after the build and before new containers start, and a failure keeps the old version running. Heroku also ran it after config var changes and add-on changes; the server runs it on deploys only.", c.Command)})
	}
	return out
}

func checkHerokuFilesystem(in Input) []Finding {
	if len(in.App.ComponentsOf(model.KindService, model.KindWorker)) == 0 {
		return nil
	}
	return []Finding{{Severity: Info,
		Detail: "Dyno filesystems were wiped on every restart and at least daily, so the app shouldn't keep files locally. Containers on the server keep files until the next deploy recreates them, and then lose them the same way.",
		Fix:    "Keep uploads and generated files in object storage (S3, Spaces, R2), as on Heroku.",
	}}
}

func checkHerokuData(in Input) []Finding {
	pg, kv := in.App.Extra["heroku_postgres"], in.App.Extra["heroku_redis"]
	if pg == "" && kv == "" {
		return nil
	}
	var detail []string
	if pg != "" {
		detail = append(detail, "Heroku Postgres ("+pg+") only accepts SSL connections from outside Heroku, and Heroku rotates its credentials during maintenance, so a DATABASE_URL copied at apply can stop working without notice.")
	}
	if kv != "" {
		detail = append(detail, "Heroku Key-Value Store ("+kv+") uses TLS (rediss://) with a self-signed certificate, so clients must skip certificate verification.")
	}
	detail = append(detail, "Deleting the Heroku app deletes its add-ons and their data.")
	return []Finding{{Severity: Warning,
		Detail: strings.Join(detail, " "),
		Fix:    "Make sure the app connects with SSL (e.g. ?sslmode=require, or PGSSLMODE=require) and accepts Heroku's certificates. Then move the data before you delete the Heroku app: pg_dump from Heroku and restore into a database on the server (or a managed one), and set DATABASE_URL/REDIS_URL in --env-file to the new database.",
	}}
}

func checkHerokuScheduler(in Input) []Finding {
	if in.App.Extra["scheduler"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app uses Heroku Scheduler. Its jobs can't be read through the Platform API or app.json, so none were migrated and they stop at cutover.",
		Fix:    "Open the Scheduler dashboard (`heroku addons:open scheduler`), note each command and frequency, and recreate them as cron entries on the server, e.g. `0 * * * * cd /opt/paasout/apps/<app> && docker compose run --rm <worker> <command>`. Scheduler ran in UTC, like a new server.",
	}}
}

func checkHerokuEco(in Input) []Finding {
	if in.App.Extra["eco"] == "" {
		return nil
	}
	return []Finding{{Severity: Info, Handled: true, Components: strings.Split(in.App.Extra["eco"], ","),
		Detail: "These ran on Eco dynos, whose web dynos slept after 30 minutes without traffic. On the server they run all the time, so the first request after a quiet spell is no longer slow, and anything timed around sleeping (a keep-alive ping, a clock that skipped while asleep) now runs continuously.",
	}}
}

var herokuVarRe = regexp.MustCompile(`\b(DYNO|HEROKU_APP_NAME|HEROKU_APP_ID|HEROKU_DYNO_ID|HEROKU_RELEASE_VERSION|HEROKU_RELEASE_CREATED_AT|HEROKU_SLUG_COMMIT|HEROKU_SLUG_DESCRIPTION|HEROKU_BUILD_COMMIT|SOURCE_VERSION)\b`)

func checkHerokuVars(in Input) []Finding {
	var where []string
	for _, e := range in.App.AllEnv() {
		if herokuVarRe.FindString(e.Key) == e.Key || herokuVarRe.MatchString(e.Value) {
			where = append(where, e.Key)
		}
	}
	if len(where) == 0 && in.RepoDir != "" {
		if f := grepRepo(in.RepoDir, herokuVarRe); f != "" {
			where = append(where, "the code ("+f+")")
		}
	}
	if len(where) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app reads variables Heroku sets on every dyno (" + strings.Join(where, ", ") + "). DYNO, HEROKU_APP_NAME, HEROKU_RELEASE_VERSION, HEROKU_SLUG_COMMIT and the like aren't set on the server; PORT is.",
		Fix:    "Set the ones the app needs in --env-file (e.g. HEROKU_APP_NAME=<app>), or change the code to use the server's own values (the deployed commit is PAASOUT_COMMIT in the deploy script).",
	}}
}

func checkHerokuPostdeploy(in Input) []Finding {
	if in.App.Extra["postdeploy"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning, Components: []string{"postdeploy"},
		Detail: "app.json's postdeploy script ran once, when the Heroku app was created (often to seed a database). PaaSOut keeps it as a manual job and never runs it on deploys.",
		Fix:    "If the new database needs it, run it once: `ssh <server> 'cd /opt/paasout/apps/<app> && docker compose run --rm postdeploy'`.",
	}}
}

func checkHerokuAddons(in Input) []Finding {
	list := in.App.Extra["addons"]
	if list == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "These add-ons were provisioned through Heroku: " + list + ". Their config vars are carried over, so the app keeps talking to them, but they're billed through and tied to the Heroku app: deleting it deletes them.",
		Fix:    "Sign up with each provider directly (or replace the add-on), put the new credentials in --env-file, and only then delete the Heroku app.",
	}}
}

func checkHerokuContainer(in Input) []Finding {
	if in.App.Extra["container_stack"] == "" || in.App.Extra["live"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app is built from heroku.yml (container stack), which the Platform API doesn't return. PaaSOut assumed a Dockerfile at the repo root and the Dockerfile's CMD for every process type.",
		Fix:    "Analyze the local checkout instead (the directory with heroku.yml): PaaSOut then reads the Dockerfiles, release command and run commands from it.",
	}}
}

func checkHerokuOptional(in Input) []Finding {
	list := in.App.Extra["optional_env"]
	if list == "" {
		return nil
	}
	return []Finding{{Severity: Info,
		Detail: "app.json lists optional variables with no default: " + strings.ReplaceAll(list, ",", ", ") + ". They aren't required to apply.",
		Fix:    "Put them in --env-file if the Heroku app had them set (`heroku config` shows which).",
	}}
}
