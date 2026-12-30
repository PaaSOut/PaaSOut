package compose

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
)

// shq quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// deployScript is the one script that builds and (re)starts the app on the server. It's
// plain bash so anyone can read it, run it by hand, or call it from CI.
func (g *gen) deployScript() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("#!/usr/bin/env bash")
	w("# PaaSOut deploy script for %s. Safe to run again: fetches the branch, builds, runs the", g.name)
	w("# pre-deploy jobs, restarts the containers and reloads the server's Caddy.")
	w("set -euo pipefail")
	w(`cd "$(dirname "$0")"`)
	writeDeployLock(w)
	w("APP=%s", shq(g.name))
	w(`log() { printf '==> %%s\n' "$*"; }`)
	w(`fail() { printf 'paasout: %%s\n' "$*" >&2; exit 1; }`)
	w(`SUDO=""; [ "$(id -u)" = 0 ] || SUDO=sudo`)
	w("")
	w("# secrets.env: the app's secret values (given to its containers). paasout.env: PaaSOut's own")
	w("# settings such as PAASOUT_GIT_TOKEN (read only by this script). generated.env: values created")
	w("# here once and kept, such as database passwords.")
	w("touch secrets.env paasout.env generated.env && chmod 600 secrets.env paasout.env generated.env")
	w(`gen() { grep -q "^$1=" generated.env || echo "$1=$(openssl rand -hex 24)" >> generated.env; }`)
	for _, d := range g.app.Databases {
		if _, ok := g.dbSvc[d.Name]; ok && (d.Engine == model.EnginePostgres || d.Engine == model.EngineMySQL || d.Engine == model.EngineMongo) {
			w("gen %s", dbPasswordVar(d.Name))
			if d.Engine == model.EngineMySQL {
				w("gen %s", dbRootPasswordVar(d.Name))
			}
		}
	}
	w("set -a; . ./secrets.env; . ./paasout.env; . ./generated.env; set +a")
	w(`IP="${PAASOUT_SERVER_IP:-$(curl -fsS4 --max-time 5 https://ifconfig.me || hostname -I | awk '{print $1}')}"`)
	w(`[ -f %s/edge/compose.yml ] || fail "the server's edge isn't set up; run paasout apply"`, Root)
	w(`docker network inspect %s >/dev/null 2>&1 || docker network create %s >/dev/null`, Network, Network)
	w("")
	w(`PAASOUT_PREVIEW_DOMAIN="$APP.$IP.sslip.io"; PAASOUT_PREVIEW_URL="https://$PAASOUT_PREVIEW_DOMAIN"`)
	w("export PAASOUT_PREVIEW_DOMAIN PAASOUT_PREVIEW_URL")
	w("")
	w("# A private repo's token goes in an HTTP header through git's GIT_CONFIG_* environment, in a")
	w("# subshell: never on a command line, never on disk, and sent to github.com only.")
	w("fetch() { # dir url branch")
	w(`  local dir=$1 url=$2 branch=$3`)
	w("  (")
	gitTokenEnv(w, "    ")
	w(`    if [ -d "$dir/.git" ]; then git -C "$dir" fetch -q --depth 1 origin "$branch" && git -C "$dir" checkout -qf FETCH_HEAD`)
	w(`    else git clone -q --depth 1 --branch "$branch" "$url" "$dir"; fi )`)
	w("}")
	if regs := g.registries(); len(regs) > 0 {
		w("# Private registries: log in when PAASOUT_REGISTRY_USER and PAASOUT_REGISTRY_PASSWORD are set.")
		w(`if [ -n "${PAASOUT_REGISTRY_USER:-}" ]; then`)
		for _, r := range regs {
			w(`  printf '%%s' "${PAASOUT_REGISTRY_PASSWORD:-}" | docker login %s -u "$PAASOUT_REGISTRY_USER" --password-stdin >/dev/null`, shq(r))
		}
		w("fi")
	}
	if g.needsPack() {
		w("ensure_pack() {")
		w("  command -v pack >/dev/null && return")
		w(`  log "installing pack (Cloud Native Buildpacks)"`)
		w(`  local arch; arch=$(uname -m); [ "$arch" = aarch64 ] && arch=-arm64 || arch=""`)
		w(`  curl -fsSL "https://github.com/buildpacks/pack/releases/download/v0.38.2/pack-v0.38.2-linux${arch}.tgz" | $SUDO tar -xz -C /usr/local/bin pack`)
		w("}")
	}
	w("")
	w("COMMIT=\"\"")
	w(`TAG=$(date -u +%%Y%%m%%d%%H%%M%%S)`)
	for _, grp := range g.groups {
		g.writeBuild(w, grp)
	}
	for _, c := range g.app.ComponentsOf(model.KindStaticSite) {
		g.writeSiteBuild(w, c)
	}
	w("")
	w("# The new release: exported so Compose uses it for the jobs and containers below. It becomes")
	w("# the current one (.env, :current tags) only once everything has started.")
	w(`export PAASOUT_TAG=$TAG PAASOUT_COMMIT=${COMMIT:-$TAG}`)
	failed := g.jobs(model.TriggerFailedDeploy)
	w(`on_failure() { %s fail "$1"; }`, jobLoop(failed, "|| true"))
	edge := "docker compose -f " + Root + "/edge/compose.yml"
	dir := AppDir(g.name)
	w("# The new routes go in Caddyfile.new, checked by the edge's Caddy together with every other")
	w("# app's routes before anything changes: the edge loads every app's Caddyfile, so one it")
	w("# rejects would break every later reload or restart, for every app on the server.")
	w(`sed "s/%s/$IP/g" Caddyfile.tmpl > Caddyfile.new`, IPPlaceholder)
	w(`%s up -d >/dev/null`, edge)
	w(`{ grep -vxF %s %s/edge/Caddyfile || true; for f in %s/apps/*/Caddyfile; do if [ -f "$f" ] && [ "$f" != %s/Caddyfile ]; then echo "import $f"; fi; done; echo "import %s/Caddyfile.new"; } > Caddyfile.check`,
		shq("import "+Root+"/apps/*/Caddyfile"), Root, Root, dir, dir)
	w(`if ! out=$(%s exec -T caddy caddy validate --config %s/Caddyfile.check --adapter caddyfile 2>&1); then`, edge, dir)
	w(`  printf '%%s\n' "$out" | tail -n 5 >&2; rm -f Caddyfile.new Caddyfile.check`)
	w(`  on_failure "Caddy rejected the app's routes (Caddyfile.tmpl, or another app's Caddyfile); nothing was changed"`)
	w("fi")
	w("rm -f Caddyfile.check")
	if len(g.dbSvc) > 0 {
		var dbs []string
		for _, d := range g.app.Databases {
			if svc, ok := g.dbSvc[d.Name]; ok {
				dbs = append(dbs, svc)
			}
		}
		w(`log "starting databases"`)
		w("docker compose up -d --wait %s", strings.Join(dbs, " "))
	}
	for _, j := range g.jobs(model.TriggerPreDeploy) {
		w(`log "pre-deploy job %s"`, j)
		w(`docker compose run --rm %s || on_failure "pre-deploy job %s failed; the running version was left as it was"`, j, j)
	}
	if long := g.longRunning(); len(long) > 0 {
		svcs := strings.Join(long, " ")
		w("# The release that's running now, to go back to if the new one doesn't stay up.")
		w(`PREV_TAG=""; [ -f release/compose.yml ] && PREV_TAG=$(sed -n 's/^PAASOUT_TAG=//p' .env 2>/dev/null || true)`)
		w(`rollback() { # message`)
		w(`  if [ -n "$PREV_TAG" ]; then`)
		w(`    log "rolling back to the previous release ($PREV_TAG)"`)
		w("    # The previous release's own services (they may differ from the new release's).")
		w(`    prev=$(cat release/services 2>/dev/null || true)`)
		w(`    if PAASOUT_TAG=$PREV_TAG docker compose -f release/compose.yml --project-directory . up -d --remove-orphans --wait --wait-timeout 120 $prev; then`)
		w(`      on_failure "$1; rolled back to the previous release"`)
		w(`    fi`)
		w(`    on_failure "$1; the rollback to the previous release ALSO failed (see the output above): the app may be down"`)
		w(`  fi`)
		w(`  on_failure "$1"`)
		w(`}`)
		w(`log "starting %s"`, strings.Join(long, ", "))
		w(`docker compose up -d --remove-orphans --wait --wait-timeout 300 %s || rollback "the new containers didn't start; see: docker compose logs"`, svcs)
		w("# Compose counts a crash-looping container as running between crashes: make sure every")
		w("# container stays up, and every web service answers HTTP (any status: it's up).")
		w("sleep 8")
		w(`for c in $(docker compose ps -q %s); do`, svcs)
		w(`  st=$(docker inspect -f '{{.State.Status}} {{.RestartCount}}' "$c")`)
		w(`  case "$st" in "running 0") ;; *) docker compose logs --tail=30 %s || true; rollback "a container isn't staying up ($(docker inspect -f '{{.Name}}' "$c"): $st)";; esac`, svcs)
		w(`done`)
		for _, c := range g.app.ComponentsOf(model.KindService) {
			path := "/"
			if c.HealthCheck != nil && c.HealthCheck.Path != "" {
				path = c.HealthCheck.Path
			}
			url := fmt.Sprintf("http://%s:%d%s", g.edgeName(c.Name), c.HTTPPort, path)
			w(`ok=""; for i in $(seq 1 30); do if docker run --rm --network %s busybox:1.36 wget -q -T 5 -S -O /dev/null %s 2>&1 | grep -q "HTTP/"; then ok=1; break; fi; sleep 2; done`, Network, shq(url))
			w(`[ -n "$ok" ] || { docker compose logs --tail=30 %s || true; rollback "%s doesn't answer HTTP on port %d"; }`, Slug(c.Name), c.Name, c.HTTPPort)
		}
	}
	undo := "on_failure"
	if len(g.longRunning()) > 0 {
		undo = "rollback"
	}
	w("# The new routes go live; if Caddy won't load them after all, the previous ones come back")
	w("# and the release isn't promoted.")
	w(`if [ -f Caddyfile ]; then cp -p Caddyfile Caddyfile.prev; else rm -f Caddyfile.prev; fi`)
	w("mv Caddyfile.new Caddyfile")
	w(`if ! %s exec -T caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile; then`, edge)
	w(`  if [ -f Caddyfile.prev ]; then mv Caddyfile.prev Caddyfile; else rm -f Caddyfile; fi`)
	w(`  %s exec -T caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile || true`, edge)
	w(`  %s "Caddy rejected the routes in Caddyfile; the previous routes are still live"`, undo)
	w("fi")
	w("rm -f Caddyfile.prev")
	w("# Promote the release: later `docker compose` commands and cron jobs use it from now on.")
	w(`( umask 077; { cat generated.env; echo "PAASOUT_TAG=$TAG"; echo "PAASOUT_COMMIT=$PAASOUT_COMMIT"; echo "PAASOUT_PREVIEW_URL=$PAASOUT_PREVIEW_URL"; echo "PAASOUT_PREVIEW_DOMAIN=$PAASOUT_PREVIEW_DOMAIN"; } > .env )`)
	w("chmod 600 .env")
	w("# Keep this release's compose file: a later failed deploy rolls back to it, with its image.")
	w("mkdir -p release && cp compose.yml release/compose.yml")
	g.writeCommits(w)
	w("echo %s > release/services", shq(strings.Join(g.longRunning(), " ")))
	for _, grp := range g.groups {
		w(`docker tag %s:$TAG %s:current`, grp.Image, grp.Image)
	}
	if len(g.app.ComponentsOf(model.KindStaticSite)) > 0 {
		w(`for d in sites/*.new; do [ -d "$d" ] || continue; rm -rf "${d%%.new}" && mv "$d" "${d%%.new}"; done`)
	}
	for _, j := range g.jobs(model.TriggerPostDeploy) {
		w(`log "post-deploy job %s"`, j)
		w("docker compose run --rm %s", j)
	}
	w(`if [ -f crontab ]; then $SUDO install -m 644 crontab /etc/cron.d/paasout-$APP; else $SUDO rm -f /etc/cron.d/paasout-$APP; fi`)
	g.writeAutodeployCron(w)
	w("rm -f paasout-$APP.paused paasout-$APP--autodeploy.paused # left by a cutover that was cut off")
	w("")
	w("# Keep the two previous builds of each image for a quick rollback; remove older ones.")
	for _, grp := range g.groups {
		w(`docker image ls %s --format '{{.Tag}}' | grep -v -e '^current$' -e "^$TAG$" | sort -r | tail -n +3 | xargs -r -I{} docker image rm -f %s:{} >/dev/null 2>&1 || true`, grp.Image, grp.Image)
	}
	w(`echo "$(date -u +%%FT%%TZ) $TAG ${COMMIT:-}" >> releases.log`)
	w(`log "deployed $APP ($TAG). Preview: https://$APP.$IP.sslip.io"`)
	return b.String()
}

func (g *gen) writeBuild(w func(string, ...any), grp *group) {
	img := grp.Image
	switch {
	case grp.Build.Image != nil:
		ref := grp.Build.Image.String()
		w(`log "pulling %s"`, ref)
		w("docker pull -q %s", shq(ref))
		w(`docker tag %s %s:$TAG`, shq(ref), img)
	case grp.Build.Git != nil:
		dir := "src/" + grp.Name
		ctx := path.Join(dir, grp.Build.SourceDir)
		w(`log "fetching %s (%s)"`, grp.Build.Git.Repo, grp.Build.Git.Branch)
		w("fetch %s %s %s", dir, shq(grp.Build.Git.URL), shq(grp.Build.Git.Branch))
		w(`GC=$(git -C %s rev-parse --short=12 HEAD); [ -n "$COMMIT" ] || COMMIT=$GC`, dir)
		var args, exports []string
		for _, e := range grp.BuildArgs {
			flag := "--build-arg"
			if grp.Buildpack {
				flag = "--env"
			}
			switch {
			case e.Secret:
				args = append(args, flag+" "+e.Key)
			default:
				if v, ok := g.envValue(e.Value); !ok {
					args = append(args, flag+" "+e.Key)
				} else if holdsPassword(v) {
					exports = append(exports, shellBuildValue(e.Key, v))
					args = append(args, flag+" "+e.Key) // the value comes from the environment
				} else {
					args = append(args, flag+" "+shellBuildValue(e.Key, v))
				}
			}
		}
		if grp.Buildpack {
			w(`log "building %s with buildpacks"`, grp.Name)
			w("ensure_pack")
			w("%s", withEnv(exports, fmt.Sprintf(`pack build %s:$TAG --builder heroku/builder:24 --trust-builder --path %s %s`, img, ctx, strings.Join(args, " "))))
		} else {
			w(`log "building %s"`, grp.Name)
			w("%s", withEnv(exports, fmt.Sprintf(`docker build -q -t %s:$TAG -f %s %s %s >/dev/null`, img, path.Join(dir, grp.Build.Dockerfile), strings.Join(args, " "), ctx)))
		}
	}
}

func (g *gen) writeSiteBuild(w func(string, ...any), c *model.Component) {
	if c.Build.Git == nil {
		return
	}
	name := Slug(c.Name)
	dir := "src/site-" + name
	src := path.Join(dir, c.Build.SourceDir)
	w(`log "building static site %s"`, c.Name)
	w("fetch %s %s %s", dir, shq(c.Build.Git.URL), shq(c.Build.Git.Branch))
	w(`GC=$(git -C %s rev-parse --short=12 HEAD); [ -n "$COMMIT" ] || COMMIT=$GC`, dir)
	if c.Build.Command != "" {
		var envs, exports []string
		for _, e := range g.app.EffectiveEnv(c) {
			if !e.InBuild() {
				continue
			}
			v, ok := g.envValue(e.Value)
			switch {
			case !ok || e.Secret:
				envs = append(envs, "-e "+e.Key)
			case holdsPassword(v):
				exports = append(exports, shellBuildValue(e.Key, v))
				envs = append(envs, "-e "+e.Key)
			default:
				envs = append(envs, "-e "+shellBuildValue(e.Key, v))
			}
		}
		w("%s", withEnv(exports, fmt.Sprintf(`docker run --rm %s -v "$PWD/%s:/src" -w /src node:22 sh -c %s`, strings.Join(envs, " "), src, shq(c.Build.Command))))
	}
	out := c.OutputDir
	if out != "" {
		w("OUT=%s", shq(path.Join(src, out)))
	} else {
		w(`OUT=%s; for d in _static dist public build; do [ -d "%s/$d" ] && OUT="%s/$d" && break; done`, shq(src), src, src)
	}
	w(`[ -d "$OUT" ] || fail "static site %s: no output directory $OUT"`, c.Name)
	w("# Copy the built files, never version control or env files.")
	w(`rm -rf sites/%s.new && mkdir -p sites/%s.new && tar -C "$OUT" --exclude=.git --exclude=.hg --exclude=.svn --exclude='.env*' -cf - . | tar -C sites/%s.new -xf -`, name, name, name)
}

func (g *gen) needsPack() bool {
	for _, grp := range g.groups {
		if grp.Buildpack {
			return true
		}
	}
	return false
}

func (g *gen) jobs(t model.JobTrigger) []string {
	var out []string
	for _, c := range g.app.ComponentsOf(model.KindJob) {
		if c.Trigger == t {
			out = append(out, Slug(c.Name))
		}
	}
	return out
}

func (g *gen) longRunning() []string {
	var out []string
	for _, c := range g.app.ComponentsOf(model.KindService, model.KindWorker) {
		out = append(out, Slug(c.Name))
	}
	return out
}

func jobLoop(jobs []string, suffix string) string {
	var b strings.Builder
	for _, j := range jobs {
		fmt.Fprintf(&b, "docker compose run --rm %s %s; ", j, suffix)
	}
	return b.String()
}

func (g *gen) githubAction() string {
	any := false
	for _, c := range g.app.Components {
		if c.Build.Git != nil && c.Build.Git.DeployOnPush {
			any = true
		}
	}
	if !any {
		return ""
	}
	branch := "main"
	for _, c := range g.app.Components {
		if c.Build.Git != nil && c.Build.Git.Branch != "" {
			branch = c.Build.Git.Branch
			break
		}
	}
	return `# Deploy on push, as the PaaS did. Copy to .github/workflows/paasout-deploy.yml in the app's repo
# and add two repository secrets: PAASOUT_HOST (user@server-ip) and PAASOUT_SSH_KEY (a private key
# whose public half is in the server's ~/.ssh/authorized_keys).
name: Deploy (PaaSOut)
on:
  push:
    branches: [` + branch + `]
  workflow_dispatch: {}
concurrency: paasout-deploy-` + g.name + `
jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - name: Deploy over SSH
        env:
          HOST: ${{ secrets.PAASOUT_HOST }}
          KEY: ${{ secrets.PAASOUT_SSH_KEY }}
        run: |
          install -m 600 /dev/null key && printf '%s\n' "$KEY" > key
          ssh -i key -o StrictHostKeyChecking=accept-new "$HOST" ` + AppDir(g.name) + `/deploy.sh
`
}

func (g *gen) readme(b *runtimes.Bundle) string {
	var s strings.Builder
	fmt.Fprintf(&s, "# %s on Docker Compose (generated by PaaSOut)\n\n", g.name)
	fmt.Fprintf(&s, "Source: `%s` (%s). These files live in `%s` on the server.\n\n", g.app.Source.Ref, g.app.Source.Kind, b.Dir)
	s.WriteString("| File | What it is |\n|---|---|\n")
	s.WriteString("| `compose.yml` | Every component as a Compose service; jobs use the `jobs` profile |\n")
	s.WriteString("| `Caddyfile.tmpl` | The app's routes and domains (deploy.sh fills in the server IP for the preview hostname) |\n")
	s.WriteString("| `deploy.sh` | Build, run pre-deploy jobs, start, reload Caddy. Run it again to redeploy |\n")
	if b.AutoDeploy != "" {
		s.WriteString("| `autodeploy.sh` | Deploy on push: run every minute by `" + AutodeployCronFile(g.name) + "`; runs deploy.sh when the branch moves (log: `autodeploy.log`) |\n")
	}
	s.WriteString("| `secrets.env` | Secret values (0600). Not generated: copied from your --env-file. See `secrets.env.example` |\n")
	s.WriteString("| `paasout.json` | What this app is, so later migrations to the same server can plan around it |\n\n")
	s.WriteString("Everyday commands, run in this directory on the server:\n\n")
	s.WriteString("```sh\n./deploy.sh                    # redeploy the branch\ndocker compose ps              # what's running\ndocker compose logs -f --tail=100\n")
	if j := g.app.ComponentsOf(model.KindJob); len(j) > 0 {
		fmt.Fprintf(&s, "docker compose run --rm %s   # run a job by hand\n", Slug(j[0].Name))
	}
	s.WriteString("```\n")
	return s.String()
}

// holdsPassword reports whether a build value has a generated database password in it.
func holdsPassword(v string) bool { return strings.Contains(v, "${PAASOUT_DB_") }

// withEnv runs cmd in a subshell that exports the given KEY=value words first, so values holding
// generated database passwords reach a build through its environment (the command names the
// key alone), never through a command line that ps shows. A build argument the Dockerfile uses
// is still recorded in the image's history, as with any build argument; Dockerfiles that want
// to avoid that read the value as a BuildKit secret instead (not set up here: it needs the
// Dockerfile's RUN --mount=type=secret).
func withEnv(exports []string, cmd string) string {
	if len(exports) == 0 {
		return cmd
	}
	return "( export " + strings.Join(exports, " ") + "\n  " + cmd + " )"
}

var placeholderRe = regexp.MustCompile(`\$\{(PAASOUT_[A-Z0-9_]+)\}`)

// shellBuildValue quotes KEY=value for a build flag, turning the compose-style placeholders a
// binding may have produced (${PAASOUT_COMMIT}, ${PAASOUT_DB_*_PASSWORD}, ...) into the shell
// variables deploy.sh has at build time.
func shellBuildValue(key, v string) string {
	q := shq(key + "=" + strings.ReplaceAll(v, "$$", "$"))
	return placeholderRe.ReplaceAllStringFunc(q, func(m string) string {
		name := m[2 : len(m)-1]
		if name == "PAASOUT_COMMIT" {
			name = "GC" // the commit of the repo being built
		}
		return `'"$` + name + `"'`
	})
}

// registries lists the private registry hosts the app pulls images from.
func (g *gen) registries() []string {
	seen := map[string]bool{}
	var out []string
	for _, grp := range g.groups {
		if grp.Build.Image == nil || grp.Build.Image.Registry == "" {
			continue
		}
		host, _, _ := strings.Cut(grp.Build.Image.Registry, "/")
		if host == "docker.io" || seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, host)
	}
	return out
}
