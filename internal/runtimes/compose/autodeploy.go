package compose

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Deploy on push: the PaaS redeployed on every push to the branch. On the server a cron job
// asks the git host for the branch's head every minute (git ls-remote: no webhook, no open
// port, no new key) and runs deploy.sh when it moved.

// AutodeployCronFile is the cron file that runs an app's deploy-on-push check. App names never
// contain "--", so it is never another app's file (scheduled jobs are /etc/cron.d/paasout-<app>).
func AutodeployCronFile(app string) string { return "/etc/cron.d/paasout-" + app + "--autodeploy" }

type pushSource struct{ URL, Branch string }

// pushSources are the repos and branches whose pushes redeploy the app: those the platform
// deployed on push, unless the plan skips deploy-on-push.
func (g *gen) pushSources() []pushSource {
	if g.opts.Skipped(runtimes.FeatureDeployOnPush) {
		return nil
	}
	seen := map[pushSource]bool{}
	var out []pushSource
	for _, c := range g.app.Components {
		gs := c.Build.Git
		if gs == nil || !gs.DeployOnPush || gs.URL == "" || gs.Branch == "" {
			continue
		}
		s := pushSource{gs.URL, gs.Branch}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// autoDeployTitle is the plan's line for deploy on push.
func autoDeployTitle(srcs []pushSource) string {
	var branches []string
	for _, s := range srcs {
		if !slices.Contains(branches, s.Branch) {
			branches = append(branches, s.Branch)
		}
	}
	return "Redeploy on push to " + strings.Join(branches, ", ") + ", checked every minute"
}

// gitTokenEnv is the shell that hands PAASOUT_GIT_TOKEN to git in an HTTP header through git's
// GIT_CONFIG_* environment: never on a command line, never on disk, and for github.com only.
// Use it inside a subshell, so the settings end with it.
func gitTokenEnv(w func(string, ...any), indent string) {
	w(`%sif [ -n "${PAASOUT_GIT_TOKEN:-}" ]; then`, indent)
	w(`%s  export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=%s`, indent, runtimes.GitHubHeaderKey)
	w(`%s  GIT_CONFIG_VALUE_0="Authorization: Basic $(printf 'x-access-token:%%s' "$PAASOUT_GIT_TOKEN" | base64 | tr -d '\n')"; export GIT_CONFIG_VALUE_0`, indent)
	w(`%sfi`, indent)
}

// autodeployScript checks the branches and runs deploy.sh when one moved. A commit whose deploy
// failed (autodeploy.failed) isn't tried again until a branch moves on.
func (g *gen) autodeployScript(srcs []pushSource) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("#!/usr/bin/env bash")
	w("# PaaSOut deploy on push for %s: %s runs this every minute.", g.name, AutodeployCronFile(g.name))
	w("# It asks the git host for the head of each branch (git ls-remote) and runs deploy.sh when one")
	w("# differs from the deployed commit (release/commits, written by deploy.sh). A commit whose deploy")
	w("# failed isn't tried again until the branch moves on. Output goes to autodeploy.log. To turn it")
	w("# off, apply again with --skip deploy-on-push, or delete the cron file.")
	w("set -uo pipefail")
	w(`cd "$(dirname "$0")"`)
	w("LOG=autodeploy.log")
	w(`log() { printf '%%s %%s\n' "$(date -u +%%FT%%TZ)" "$*" >> "$LOG"; }`)
	w("# Keep the log small: past 1 MB, only its last 256 KB stay.")
	w(`if [ -f "$LOG" ] && [ "$(wc -c < "$LOG")" -gt 1048576 ]; then tail -c 262144 "$LOG" > "$LOG.tmp" && mv "$LOG.tmp" "$LOG"; fi`)
	w("# PaaSOut's own settings (PAASOUT_GIT_TOKEN for a private repo), not exported.")
	w("PAASOUT_GIT_TOKEN=\"\"; [ ! -f paasout.env ] || . ./paasout.env")
	w("heads() { # url branch: the branch's head commit")
	w("  ( export GIT_TERMINAL_PROMPT=0 GIT_HTTP_LOW_SPEED_LIMIT=1000 GIT_HTTP_LOW_SPEED_TIME=30")
	gitTokenEnv(w, "    ")
	w(`    git ls-remote "$1" "refs/heads/$2" ) | awk 'NR == 1 { print $1 }'`)
	w("}")
	w(`WANT=""; MOVED=""`)
	w("check() { # url branch")
	w(`  local head have`)
	w(`  head=$(heads "$1" "$2") && [ -n "$head" ] || { log "can't read the head of $2 from $1; trying again next minute"; exit 1; }`)
	w(`  have=$(awk -v u="$1" -v b="$2" '$2 == u && $3 == b { print $1; exit }' release/commits 2>/dev/null)`)
	w(`  WANT="$WANT $head"`)
	w(`  [ "$head" = "$have" ] || MOVED="$MOVED $2@${head:0:12}"`)
	w("}")
	for _, s := range srcs {
		w("check %s %s", shq(s.URL), shq(s.Branch))
	}
	w(`if [ -z "$MOVED" ]; then rm -f autodeploy.failed; exit 0; fi`)
	w(`[ "$WANT" != "$(cat autodeploy.failed 2>/dev/null)" ] || exit 0 # its deploy failed: wait for the next push`)
	w("# A deploy in progress (this check's, or one run by hand) holds deploy.lock: try next minute.")
	w("# Held on fd 9 for the whole deploy (deploy.sh inherits it); works with util-linux and BusyBox flock.")
	w("exec 9> deploy.lock")
	w("flock -n 9 || exit 0")
	w("# Turned off while this check ran (paasout remove, or --skip deploy-on-push): don't deploy.")
	w("[ -f %s ] || exit 0", AutodeployCronFile(g.name))
	w(`log "new commit:$MOVED; deploying"`)
	w(`PAASOUT_DEPLOY_LOCKED=1 ./deploy.sh >> "$LOG" 2>&1`)
	w("rc=$?")
	w(`if [ "$rc" = 0 ]; then rm -f autodeploy.failed; log "deployed"; else echo "$WANT" > autodeploy.failed; log "the deploy failed (exit $rc); this commit isn't tried again until the next push"; fi`)
	return b.String()
}

// autodeployCron is the cron file that runs autodeploy.sh every minute.
func (g *gen) autodeployCron() string {
	dir := AppDir(g.name)
	return "# PaaSOut: deploy on push for " + g.name + " (installed as " + AutodeployCronFile(g.name) + ").\n" +
		"SHELL=/bin/sh\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n" +
		"* * * * * root " + dir + "/autodeploy.sh >> " + dir + "/autodeploy.log 2>&1\n"
}

// writeDeployLock makes deploy.sh run one at a time: a second one waits for the first.
// autodeploy.sh takes the lock itself (without waiting) and says so with PAASOUT_DEPLOY_LOCKED.
func writeDeployLock(w func(string, ...any)) {
	w("# One deploy at a time: wait for one in progress (deploy on push runs this script too).")
	w(`if [ -z "${PAASOUT_DEPLOY_LOCKED:-}" ] && command -v flock >/dev/null; then`)
	w(`  flock -n deploy.lock true || echo "==> waiting for the deploy in progress"`)
	w(`  PAASOUT_DEPLOY_LOCKED=1 exec flock deploy.lock "$PWD/deploy.sh" "$@"`)
	w("fi")
}

// writeCommits records the commit of every repo the release was built from, for deploy on push.
func (g *gen) writeCommits(w func(string, ...any)) {
	var lines []string
	add := func(dir string, gs *model.GitSource) {
		lines = append(lines, fmt.Sprintf(`printf '%%s %%s %%s\n' "$(git -C %s rev-parse HEAD)" %s %s`, dir, shq(gs.URL), shq(gs.Branch)))
	}
	for _, grp := range g.groups {
		if grp.Build.Git != nil {
			add("src/"+grp.Name, grp.Build.Git)
		}
	}
	for _, c := range g.app.ComponentsOf(model.KindStaticSite) {
		if c.Build.Git != nil {
			add("src/site-"+Slug(c.Name), c.Build.Git)
		}
	}
	if len(lines) == 0 {
		return
	}
	w("# The commits this release was built from: deploy on push compares the branches with them.")
	w("{ %s; } > release/commits", strings.Join(lines, "; "))
}

// writeAutodeployCron installs (or removes) the deploy-on-push cron file.
func (g *gen) writeAutodeployCron(w func(string, ...any)) {
	if len(g.pushSources()) > 0 {
		w(`$SUDO install -m 644 autodeploy.cron %s`, AutodeployCronFile("$APP"))
	} else {
		w(`$SUDO rm -f %s`, AutodeployCronFile("$APP"))
	}
}
