package compose

import (
	"fmt"
	"path"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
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
		if _, ok := g.dbSvc[d.Name]; ok && (d.Engine == model.EnginePostgres || d.Engine == model.EngineMySQL) {
			w("gen %s", dbPasswordVar(d.Name))
		}
	}
	w("set -a; . ./secrets.env; . ./paasout.env; . ./generated.env; set +a")
	w(`IP="${PAASOUT_SERVER_IP:-$(curl -fsS4 --max-time 5 https://ifconfig.me || hostname -I | awk '{print $1}')}"`)
	w(`[ -f %s/edge/compose.yml ] || fail "the server's edge isn't set up; run paasout apply"`, Root)
	w(`docker network inspect %s >/dev/null 2>&1 || docker network create %s >/dev/null`, Network, Network)
	w("")
	w("fetch() { # dir url branch")
	w(`  local dir=$1 url=$2 branch=$3 auth=$2`)
	w(`  if [ -n "${PAASOUT_GIT_TOKEN:-}" ]; then auth=$(printf '%%s' "$url" | sed "s#^https://#https://x-access-token:${PAASOUT_GIT_TOKEN}@#"); fi`)
	w(`  if [ -d "$dir/.git" ]; then git -C "$dir" remote set-url origin "$auth"; git -C "$dir" fetch -q --depth 1 origin "$branch"; git -C "$dir" checkout -qf FETCH_HEAD`)
	w(`  else git clone -q --depth 1 --branch "$branch" "$auth" "$dir"; fi`)
	w(`  git -C "$dir" remote set-url origin "$url" # never leave a token on disk`)
	w("}")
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
	w("# Values Compose interpolates into compose.yml.")
	w(`{ cat generated.env; echo "PAASOUT_TAG=$TAG"; echo "PAASOUT_COMMIT=${COMMIT:-$TAG}"; echo "PAASOUT_PREVIEW_URL=https://$APP.$IP.sslip.io"; } > .env`)
	w("chmod 600 .env")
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
	failed := g.jobs(model.TriggerFailedDeploy)
	w(`on_failure() { %s fail "$1"; }`, jobLoop(failed, "|| true"))
	for _, j := range g.jobs(model.TriggerPreDeploy) {
		w(`log "pre-deploy job %s"`, j)
		w(`docker compose run --rm %s || on_failure "pre-deploy job %s failed; the running version was left as it was"`, j, j)
	}
	if long := g.longRunning(); len(long) > 0 {
		w(`log "starting %s"`, strings.Join(long, ", "))
		w(`docker compose up -d --remove-orphans --wait --wait-timeout 300 %s || on_failure "containers didn't start; see: docker compose logs"`, strings.Join(long, " "))
	}
	w(`sed "s/%s/$IP/g" Caddyfile.tmpl > Caddyfile`, IPPlaceholder)
	w(`docker compose -f %s/edge/compose.yml up -d >/dev/null`, Root)
	w(`docker compose -f %s/edge/compose.yml exec -T caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile || fail "Caddy rejected the routes in Caddyfile; the previous routes are still live"`, Root)
	for _, j := range g.jobs(model.TriggerPostDeploy) {
		w(`log "post-deploy job %s"`, j)
		w("docker compose run --rm %s", j)
	}
	w(`if [ -f crontab ]; then $SUDO install -m 644 crontab /etc/cron.d/paasout-$APP; else $SUDO rm -f /etc/cron.d/paasout-$APP; fi`)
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
	tag := func() { w(`docker tag %s:$TAG %s:current`, img, img) }
	switch {
	case grp.Build.Image != nil:
		ref := grp.Build.Image.String()
		w(`log "pulling %s"`, ref)
		w("docker pull -q %s", shq(ref))
		w(`docker tag %s %s:$TAG`, shq(ref), img)
		tag()
	case grp.Build.Git != nil:
		dir := "src/" + grp.Name
		ctx := path.Join(dir, grp.Build.SourceDir)
		w(`log "fetching %s (%s)"`, grp.Build.Git.Repo, grp.Build.Git.Branch)
		w("fetch %s %s %s", dir, shq(grp.Build.Git.URL), shq(grp.Build.Git.Branch))
		w(`GC=$(git -C %s rev-parse --short=12 HEAD); [ -n "$COMMIT" ] || COMMIT=$GC`, dir)
		var args []string
		for _, e := range grp.BuildArgs {
			flag := "--build-arg"
			if grp.Buildpack {
				flag = "--env"
			}
			switch {
			case e.Secret:
				args = append(args, flag+" "+e.Key)
			default:
				if v, ok := g.envValue(e.Value); ok {
					args = append(args, flag+" "+shellBuildValue(e.Key, v))
				} else {
					args = append(args, flag+" "+e.Key)
				}
			}
		}
		if grp.Buildpack {
			w(`log "building %s with buildpacks"`, grp.Name)
			w("ensure_pack")
			w(`pack build %s:$TAG --builder heroku/builder:24 --trust-builder --path %s %s`, img, ctx, strings.Join(args, " "))
		} else {
			w(`log "building %s"`, grp.Name)
			w(`docker build -q -t %s:$TAG -f %s %s %s >/dev/null`, img, path.Join(dir, grp.Build.Dockerfile), strings.Join(args, " "), ctx)
		}
		tag()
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
	if c.Build.Command != "" {
		w(`docker run --rm -v "$PWD/%s:/src" -w /src node:22 sh -c %s`, src, shq(c.Build.Command))
	}
	out := c.OutputDir
	if out != "" {
		w("OUT=%s", shq(path.Join(src, out)))
	} else {
		w(`OUT=%s; for d in _static dist public build; do [ -d "%s/$d" ] && OUT="%s/$d" && break; done`, shq(src), src, src)
	}
	w(`rm -rf sites/%s.new && mkdir -p sites/%s.new && cp -a "$OUT/." sites/%s.new/ && rm -rf sites/%s && mv sites/%s.new sites/%s`, name, name, name, name, name, name)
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

// shellBuildValue quotes KEY=value for a build flag, turning the compose-style placeholders a
// binding may have produced into the shell variables deploy.sh has at build time.
func shellBuildValue(key, v string) string {
	q := shq(key + "=" + strings.ReplaceAll(v, "$$", "$"))
	q = strings.ReplaceAll(q, "${PAASOUT_COMMIT}", `'"$GC"'`)
	q = strings.ReplaceAll(q, "${PAASOUT_PREVIEW_URL}", `'"https://$APP.$IP.sslip.io"'`)
	return q
}
