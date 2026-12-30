package dokku

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
)

// shq quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// word renders segments as one shell word: literals single-quoted, variables double-quoted.
func word(segs []seg) string {
	if len(segs) == 0 {
		return "''"
	}
	var b strings.Builder
	for _, s := range segs {
		if s.Var != "" {
			b.WriteString(`"${` + s.Var + `}"`)
		} else {
			b.WriteString(shq(s.Lit))
		}
	}
	return b.String()
}

// EnvFile is where deploy.sh keeps the app's secret values in Docker's env-file format when
// the installed Dokku has no `config:import` (older releases; v0.38.34 has it): Dokku passes it to the app's
// containers with `docker-options:add <app> deploy,run --env-file`.
func EnvFile(app string) string { return runtimes.AppDir(app) + "/dokku.env" }

// deployScript creates or updates the Dokku app and deploys the current commit. It's plain bash:
// read it, run it by hand on the server, or call it from CI.
func (g *gen) deployScript() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("#!/usr/bin/env bash")
	w("# PaaSOut deploy script for %s on Dokku. Safe to run again: it installs Dokku if missing,", g.name)
	w("# brings the app's settings up to date, fetches the branch and deploys it with `dokku git:sync`.")
	w("# Dokku keeps the running containers when a build, the predeploy task or a health check fails.")
	w("set -euo pipefail")
	w(`cd "$(dirname "$0")"`)
	w("umask 022")
	w("APP=%s", shq(g.name))
	w(`log() { printf '==> %%s\n' "$*"; }`)
	w(`fail() { printf 'paasout: %%s\n' "$*" >&2; exit 1; }`)
	w("")
	w("# secrets.env: the app's secret values; deploy.sh hands them to Dokku on stdin (or as a")
	w("# 0600 env file), never on a command line, and never prints them. paasout.env: PaaSOut's")
	w("# own settings (PAASOUT_*, DOKKU_*), read only here.")
	w("touch secrets.env paasout.env && chmod 600 secrets.env paasout.env")
	w(". ./paasout.env")
	w(`IP="${PAASOUT_SERVER_IP:-$(curl -fsS4 --max-time 5 https://ifconfig.me || hostname -I | awk '{print $1}')}"`)
	w(`PAASOUT_PREVIEW_DOMAIN="$APP.$IP.sslip.io"; PAASOUT_PREVIEW_URL="https://$PAASOUT_PREVIEW_DOMAIN"`)
	w("")
	w("if ! command -v dokku >/dev/null; then")
	w(`  log "installing Dokku %s (official bootstrap script)"`, Version)
	w(`  tmp=$(mktemp -d); curl -fsSL -o "$tmp/bootstrap.sh" https://dokku.com/install/%s/bootstrap.sh`, Version)
	w(`  DOKKU_TAG=%s bash "$tmp/bootstrap.sh"; rm -rf "$tmp"`, Version)
	w("fi")
	w(`plugin() { # name repo version`)
	w(`  dokku plugin:installed "$1" >/dev/null 2>&1 && return`)
	w(`  log "installing the Dokku $1 plugin"`)
	w(`  if [ -n "$3" ]; then dokku plugin:install "$2" --committish "$3" --name "$1"; else dokku plugin:install "$2" --name "$1"; fi`)
	w("}")
	w("")
	w(`log "configuring the Dokku app $APP"`)
	w(`dokku apps:exists "$APP" >/dev/null 2>&1 || dokku apps:create "$APP"`)
	g.writeBuilder(w)
	w("# Dokku reads app.json and the Procfile from the build; deploy.sh adds PaaSOut's versions")
	w("# as .paasout/ in the commit it deploys, so a repo's own files are left alone.")
	w(`dokku app-json:set "$APP" appjson-path .paasout/app.json >/dev/null`)
	w(`dokku ps:set "$APP" procfile-path .paasout/Procfile >/dev/null`)
	w("%s", strings.TrimSuffix(resumeCron(`"$APP"`, ""), "\n"))
	if web := g.web(); web != nil {
		var doms []string
		for _, d := range g.app.Domains {
			if !d.Wildcard && !strings.HasPrefix(d.Name, "*.") {
				doms = append(doms, shq(d.Name))
			}
		}
		doms = append(doms, `"$PAASOUT_PREVIEW_DOMAIN"`)
		w(`dokku domains:set "$APP" %s >/dev/null`, strings.Join(doms, " "))
		port := strconv.Itoa(web.HTTPPort)
		w("# HTTP on 80 to the app's port (kept as is when present, so Let's Encrypt's https:443 mapping stays).")
		w(`dokku ports:report "$APP" --ports-map 2>/dev/null | grep -qw 'http:80:%s' || dokku ports:set "$APP" http:80:%s >/dev/null`, port, port)
	} else {
		w(`dokku domains:disable "$APP" >/dev/null 2>&1 || true # no web process: nothing to route`)
	}
	var scale []string
	for _, p := range g.procs {
		scale = append(scale, p.Type+"="+strconv.Itoa(p.Count))
	}
	if len(scale) > 0 {
		w(`dokku ps:scale --skip-deploy "$APP" %s >/dev/null`, strings.Join(scale, " "))
	}
	if mounts := g.mounts(); len(mounts) > 0 {
		w("")
		w("# Persistent volumes: directories in Dokku's storage, mounted into every process of the app.")
		w("# Deploys and rollbacks keep them; the new containers of this deploy get the mounts.")
		for _, m := range mounts {
			dir, _, _ := strings.Cut(m, ":")
			w(`[ -d %s ] || dokku storage:ensure-directory %s >/dev/null`, shq(dir), shq(strings.TrimPrefix(dir, StorageDir+"/")))
			w(`dokku storage:list "$APP" | grep -qF -- %s || dokku storage:mount "$APP" %s >/dev/null`, shq(m), shq(m))
		}
	}
	g.writeDatabases(w)
	g.writeEnv(w)
	g.writeSource(w)
	w("")
	if g.web() != nil {
		w(`if [ -n "${DOKKU_LETSENCRYPT_EMAIL:-}" ]; then`)
		w(`  plugin letsencrypt https://github.com/dokku/dokku-letsencrypt.git ""`)
		w(`  dokku letsencrypt:set "$APP" email "$DOKKU_LETSENCRYPT_EMAIL" >/dev/null`)
		w("  # Every domain must already point here: the certificate covers them all, the sslip.io")
		w("  # preview included (sslip.io certificates are rate-limited by Let's Encrypt).")
		w(`  if dokku letsencrypt:enable "$APP"; then dokku letsencrypt:cron-job --add >/dev/null; else`)
		w(`    log "warning: no Let's Encrypt certificate yet; the app is served over HTTP. Run 'dokku letsencrypt:enable $APP' once DNS points here."`)
		w("  fi")
		w("fi")
	}
	w(`echo "$(date -u +%%FT%%TZ) $PAASOUT_COMMIT" >> releases.log`)
	if g.web() != nil {
		w(`log "deployed $APP. Preview: http://$PAASOUT_PREVIEW_DOMAIN"`)
	} else {
		w(`log "deployed $APP"`)
	}
	return b.String()
}

func (g *gen) writeBuilder(w func(string, ...any)) {
	bd := g.build
	switch {
	case bd.Image != nil:
		w(`dokku builder:set "$APP" selected dockerfile >/dev/null`)
		w(`dokku builder:set "$APP" build-dir >/dev/null`)
		w(`dokku builder-dockerfile:set "$APP" dockerfile-path >/dev/null`)
	case bd.Dockerfile != "":
		w(`dokku builder:set "$APP" selected dockerfile >/dev/null`)
		w(`dokku builder:set "$APP" build-dir %s >/dev/null`, g.buildDirArg())
		w(`dokku builder-dockerfile:set "$APP" dockerfile-path %s >/dev/null`, shq(g.dockerfilePath()))
	default:
		w("# No Dockerfile: Heroku buildpacks (herokuish) detect the language and build the app.")
		w(`dokku builder:set "$APP" selected herokuish >/dev/null`)
		w(`dokku builder:set "$APP" build-dir %s >/dev/null`, g.buildDirArg())
	}
}

func (g *gen) buildDirArg() string {
	if d := cleanDir(g.build.SourceDir); d != "" {
		return shq(d)
	}
	return "" // an empty value clears the property
}

// dockerfilePath is the Dockerfile relative to the build directory (Dokku's base search
// directory); the source has it relative to the repo root.
func (g *gen) dockerfilePath() string {
	df := strings.TrimPrefix(cleanDir(g.build.Dockerfile), "./")
	if d := cleanDir(g.build.SourceDir); d != "" && strings.HasPrefix(df, d+"/") {
		return strings.TrimPrefix(df, d+"/")
	}
	return df
}

// srcDir is where deploy.sh keeps the checkout Dokku syncs from.
func (g *gen) srcDir() string { return "src/" + g.name }

// buildRoot is the build directory inside the checkout, where .paasout/ goes.
func (g *gen) buildRoot() string {
	if d := cleanDir(g.build.SourceDir); d != "" && g.build.Image == nil {
		return g.srcDir() + "/" + d
	}
	return g.srcDir()
}

func (g *gen) writeDatabases(w func(string, ...any)) {
	if len(g.dbs) == 0 {
		return
	}
	w("")
	w("# Dev databases: official plugins, linked over a private Docker network. Their output (which")
	w("# includes the connection URL) is discarded so no password lands in a log. Service names are")
	w("# <app>-<database>, which two apps can share (blog + main-db, blog-main + db): a service is")
	w("# linked only when this app created it (listed in dokku-services) or already links it.")
	w(`dsn() { # prefix url: split a service URL into the parts the app's variables use`)
	w(`  local u=$2 rest cred hp hostport db`)
	w(`  rest=${u#*://}; cred=${rest%%%%@*}; hp=${rest#*@}; hostport=${hp%%%%/*}; db=${hp#*/}; [ "$db" = "$hp" ] && db=""`)
	w(`  case "$u" in postgres://*|postgresql://*) case "$u" in *sslmode=*) ;; *\?*) u="$u&sslmode=disable" ;; *) u="$u?sslmode=disable" ;; esac ;; esac # no TLS on the server's own database (Go's lib/pq requires it by default)`)
	w(`  printf -v "PAASOUT_$1_URL" '%%s' "$u"; printf -v "PAASOUT_$1_USER" '%%s' "${cred%%%%:*}"; printf -v "PAASOUT_$1_PASSWORD" '%%s' "${cred#*:}"`)
	w(`  printf -v "PAASOUT_$1_HOST" '%%s' "${hostport%%%%:*}"; printf -v "PAASOUT_$1_PORT" '%%s' "${hostport##*:}"; printf -v "PAASOUT_$1_NAME" '%%s' "${db%%%%\?*}"`)
	w("}")
	plugins := map[string]bool{}
	for _, s := range g.dbs {
		if !plugins[s.Plugin] {
			plugins[s.Plugin] = true
			w("plugin %s https://github.com/dokku/dokku-%s.git %s", s.Plugin, s.Plugin, PluginVersion)
		}
		create := "dokku " + s.Plugin + ":create " + shq(s.Service)
		if s.Image != "" {
			create += " --image " + shq(s.Image)
		}
		if s.Version != "" {
			create += " --image-version " + shq(s.Version)
		}
		link := "dokku " + s.Plugin + ":link " + shq(s.Service) + ` "$APP" --no-restart`
		if s.LinkVar != "" {
			link += " --env-var " + s.LinkVar
		} else {
			link += " --alias DOKKU_" + strings.ToUpper(s.Plugin) + "_" + envName(s.DB.Name)
		}
		w(`if ! dokku %s:exists %s >/dev/null 2>&1; then`, s.Plugin, shq(s.Service))
		w(`  log "creating the %s database %s"`, s.Plugin, s.Service)
		w(`  echo %s >> dokku-services`, shq(s.Plugin+" "+s.Service))
		w(`  %s >/dev/null 2>&1 || fail "creating %s failed; run '%s' on the server to see why"`, create, s.Service, strings.ReplaceAll(create, "'", ""))
		w("fi")
		w(`if ! dokku %s:linked %s "$APP" >/dev/null 2>&1; then`, s.Plugin, shq(s.Service))
		w(`  grep -qxF %s dokku-services 2>/dev/null || fail "Dokku's %s service %s already exists and this app didn't create it (another app's database?), so PaaSOut won't link it to $APP. Rename the database or the app (--name) and plan again."`, shq(s.Plugin+" "+s.Service), s.Plugin, s.Service)
		w(`  %s >/dev/null 2>&1 || fail "linking %s to $APP failed"`, link, s.Service)
		w("fi")
		w(`dsn %s "$(dokku %s:info %s --dsn)"`, s.Var, s.Plugin, shq(s.Service))
	}
}

func (g *gen) writeEnv(w func(string, ...any)) {
	w("")
	var plain, build []string
	for _, e := range g.env {
		if !e.Sensitive && !usesVar(e.Segs, "PAASOUT_COMMIT") { // the commit is set after the fetch
			plain = append(plain, e.Key+"="+word(e.Segs))
		}
		if e.Build {
			build = append(build, e.Key)
		}
	}
	for _, k := range g.secretKeys() {
		if g.buildSecret(k) {
			build = append(build, k)
		}
	}
	w(`log "setting the app's environment"`)
	w(`PAASOUT_COMMIT="${PAASOUT_COMMIT:-}"`)
	if len(plain) > 0 {
		w("# Plain values (no secrets) from the old platform's spec.")
		w(`dokku config:set --no-restart "$APP" \`)
		for i, p := range plain {
			sep := ` \`
			if i == len(plain)-1 {
				sep = " >/dev/null"
			}
			w("  %s%s", p, sep)
		}
	}
	keys := g.secretKeys()
	var sens []envEntry
	for _, e := range g.env {
		if e.Sensitive {
			sens = append(sens, e)
		}
	}
	if len(keys) > 0 || len(sens) > 0 {
		w("# Secret values (and values holding database passwords) never reach a command line.")
		w("SECRET_KEYS=(%s)", strings.Join(keys, " "))
		w(`emit() { # key value format`)
		w(`  case "$2" in *$'\n'*) fail "the value of $1 spans several lines; set it by hand: dokku config:set --encoded $APP $1=<base64>";; esac`)
		w(`  if [ "$3" = envfile ]; then case "$2" in *"'"*) fail "the value of $1 contains a single quote";; esac; printf "%%s='%%s'\n" "$1" "$2"; else printf '%%s=%%s\n' "$1" "$2"; fi`)
		w("}")
		w(`secret_env() { # format: every secret, in a subshell so the values stay out of this script`)
		w(`  ( set -a; . ./secrets.env; set +a`)
		w(`    for k in ${SECRET_KEYS[@]+"${SECRET_KEYS[@]}"}; do [ -n "${!k+x}" ] && emit "$k" "${!k}" "$1"; done`)
		for _, e := range sens {
			w(`    emit %s %s "$1"`, e.Key, word(e.Segs))
		}
		w("  )")
		w("}")
		w(`if dokku config:help 2>/dev/null | grep -q 'config:import'; then`)
		w(`  secret_env envfile | dokku config:import --no-restart "$APP" - >/dev/null`)
		w(`  dokku docker-options:remove "$APP" deploy,run "--env-file %s" >/dev/null 2>&1 || true`, EnvFile(g.name))
		w("else")
		w("  # an older Dokku without config:import: the values go in a 0600 file only Dokku reads,")
		w("  # passed to the app's containers by Docker (not visible in `dokku config`).")
		w(`  ( umask 077; secret_env docker > %s.new )`, EnvFile(g.name))
		w(`  chown dokku:dokku %s.new && chmod 600 %s.new && mv %s.new %s`, EnvFile(g.name), EnvFile(g.name), EnvFile(g.name), EnvFile(g.name))
		w(`  dokku docker-options:list "$APP" --phase deploy 2>/dev/null | grep -qF -- "--env-file %s" || dokku docker-options:add "$APP" deploy,run "--env-file %s" >/dev/null`, EnvFile(g.name), EnvFile(g.name))
		w("fi")
	}
	if g.build.Dockerfile != "" && len(build) > 0 {
		w("# Build-time variables: Dokku exports the app's config during `docker build`; each needs a --build-arg.")
		w(`for k in %s; do`, strings.Join(build, " "))
		w(`  dokku docker-options:list "$APP" --phase build 2>/dev/null | grep -qE -- "--build-arg $k( |\$)" || dokku docker-options:add "$APP" build "--build-arg $k" >/dev/null`)
		w("done")
	}
}

// buildSecret reports whether a secret key is needed at build time.
func (g *gen) buildSecret(key string) bool {
	for _, e := range g.envSources() {
		if e.Key == key {
			return e.InBuild()
		}
	}
	return false
}

func (g *gen) writeSource(w func(string, ...any)) {
	src := g.srcDir()
	root := g.buildRoot()
	w("")
	w("# The checkout Dokku syncs from: root runs git here (safe.directory: the tree belongs to the")
	w("# dokku user, which clones it). A private repo's token goes in an HTTP header through git's")
	w("# GIT_CONFIG_* environment, for the fetch only: never on a command line, never on disk.")
	w(`G() { git -c safe.directory='*' "$@"; }`)
	w(`mkdir -p src && [ -d %s/.git ] || G init -q %s`, src, src)
	bd := g.build
	if bd.Image != nil {
		ref := bd.Image.String()
		if host, _, _ := strings.Cut(bd.Image.Registry, "/"); bd.Image.Registry != "" && host != "docker.io" {
			w(`if [ -n "${PAASOUT_REGISTRY_USER:-}" ]; then`)
			w(`  printf '%%s' "${PAASOUT_REGISTRY_PASSWORD:-}" | dokku registry:login --password-stdin "$APP" %s "$PAASOUT_REGISTRY_USER" >/dev/null`, shq(host))
			w("fi")
		}
		w("# An image app: a one-line Dockerfile, so Dokku's Procfile and app.json support apply.")
		w(`printf 'FROM %%s\n' %s > %s/Dockerfile`, shq(ref), src)
		w(`PAASOUT_COMMIT=%s`, shq(imageTag(bd.Image)))
	} else {
		w(`log "fetching %s (%s)"`, bd.Git.Repo, bd.Git.Branch)
		w(`( if [ -n "${PAASOUT_GIT_TOKEN:-}" ]; then`)
		w(`    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=%s`, runtimes.GitHubHeaderKey)
		w(`    GIT_CONFIG_VALUE_0="Authorization: Basic $(printf 'x-access-token:%%s' "$PAASOUT_GIT_TOKEN" | base64 | tr -d '\n')"; export GIT_CONFIG_VALUE_0`)
		w(`  fi`)
		w(`  G -C %s fetch -q --depth 1 %s %s ) || fail "fetching %s failed (a private repo needs PAASOUT_GIT_TOKEN)"`, src, shq(bd.Git.URL), shq(bd.Git.Branch), bd.Git.Repo)
		w(`G -C %s checkout -qf --detach FETCH_HEAD`, src)
		w(`PAASOUT_COMMIT=$(G -C %s rev-parse --short=12 HEAD)`, src)
	}
	if root != src {
		w(`[ -d %s ] || fail "the source directory %s isn't in the repository"`, root, strings.TrimPrefix(root, src+"/"))
	}
	w(`rm -rf %s/.paasout && mkdir -p %s/.paasout && cp app.json %s/.paasout/`, root, root, root)
	g.writeProcfile(w, root)
	w(`G -C %s add -A -f . && G -C %s -c user.name=PaaSOut -c user.email=paasout@localhost commit -q --allow-empty -m "PaaSOut: Dokku app.json and Procfile for $PAASOUT_COMMIT"`, src, src)
	w(`G -C %s branch -f %s HEAD`, src, DeployBranch)
	w(`chown -R dokku:dokku %s`, src)
	if g.usesCommit() {
		w("# Variables holding the commit hash (${_self.COMMIT_HASH}), now that it's known.")
		w(`dokku config:set --no-restart "$APP" %s >/dev/null`, g.commitVars())
	}
	w(`log "building and deploying $APP ($PAASOUT_COMMIT)"`)
	w(`dokku git:sync --build "$APP" "$PWD/%s" %s`, src, DeployBranch)
}

// writeProcfile installs .paasout/Procfile. Dokku runs only the process types a Procfile names,
// so when the main service had no run command (it used the image's) and there are other
// process types, the web line is filled in here from the image's CMD (or the repo's own
// Procfile, for buildpack apps). Without other process types no Procfile is installed: Dokku
// then runs the image's CMD (or the buildpack's web process) as web.
func (g *gen) writeProcfile(w func(string, ...any), root string) {
	web := g.web()
	if web == nil || web.Command != "" {
		w(`cp Procfile %s/.paasout/Procfile`, root)
		return
	}
	w(`if grep -qE '^[a-z0-9-]+:' Procfile; then`)
	switch {
	case g.build.Image != nil:
		w(`  docker pull -q %s >/dev/null`, shq(g.build.Image.String()))
		w(`  cmd=$(docker image inspect -f '{{range .Config.Cmd}}{{printf "%%q " .}}{{end}}' %s)`, shq(g.build.Image.String()))
	case g.build.Dockerfile != "":
		w("  # The image's CMD becomes the web line: a quick build first (Dokku's own build reuses its layers).")
		w(`  img=$(docker build -q -f %s/%s %s) || fail "building the image to read its CMD failed; add a web line to .paasout/Procfile"`, root, g.dockerfilePath(), root)
		w(`  cmd=$(docker image inspect -f '{{range .Config.Cmd}}{{printf "%%q " .}}{{end}}' "$img")`)
	default:
		w(`  cmd=$(sed -n 's/^web:[[:space:]]*//p' %s/Procfile 2>/dev/null | head -1)`, root)
	}
	w(`  [ -n "$cmd" ] || fail "%s has no run command and its image has no CMD; Dokku needs a web line in .paasout/Procfile"`, web.Name)
	w(`  { cat Procfile; printf 'web: %%s\n' "$cmd"; } > %s/.paasout/Procfile`, root)
	w("fi")
}

// usesCommit reports whether a plain variable holds the commit hash (it's only known after the
// fetch, so it's set again once more just before the build).
func (g *gen) usesCommit() bool { return g.commitVars() != "" }

func (g *gen) commitVars() string {
	var out []string
	for _, e := range g.env {
		if !e.Sensitive && usesVar(e.Segs, "PAASOUT_COMMIT") {
			out = append(out, e.Key+"="+word(e.Segs))
		}
	}
	return strings.Join(out, " ")
}

func usesVar(segs []seg, name string) bool {
	for _, s := range segs {
		if s.Var == name {
			return true
		}
	}
	return false
}

func imageTag(i *model.ImageRef) string {
	if i.Digest != "" {
		return i.Digest
	}
	return orDefault(i.Tag, "latest")
}

func (g *gen) githubAction() string {
	any := false
	for _, c := range g.app.Components {
		if c.Build.Git != nil && c.Build.Git.DeployOnPush {
			any = true
		}
	}
	if !any || g.build.Git == nil {
		return ""
	}
	branch := orDefault(g.build.Git.Branch, "main")
	return `# Deploy on push, as the PaaS did. Copy to .github/workflows/paasout-deploy.yml in the app's repo
# and add two repository secrets: PAASOUT_HOST (user@server-ip) and PAASOUT_SSH_KEY (a private key
# whose public half is in the server's ~/.ssh/authorized_keys). deploy.sh fetches the branch on
# the server and runs ` + "`dokku git:sync --build`" + `; nothing is pushed from CI.
name: Deploy (PaaSOut, Dokku)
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
          ssh -i key -o StrictHostKeyChecking=accept-new "$HOST" ` + runtimes.AppDir(g.name) + `/deploy.sh
`
}

func (g *gen) readme(b *runtimes.Bundle) string {
	var s strings.Builder
	fmt.Fprintf(&s, "# %s on Dokku (generated by PaaSOut)\n\n", g.name)
	fmt.Fprintf(&s, "Source: `%s` (%s). These files live in `%s` on the server; the app itself is\n", g.app.Source.Ref, g.app.Source.Kind, b.Dir)
	fmt.Fprintf(&s, "the Dokku app `%s`, so every `dokku` command works on it.\n\n", g.name)
	s.WriteString("| File | What it is |\n|---|---|\n")
	s.WriteString("| `deploy.sh` | Installs Dokku if missing, configures the app, fetches the branch, `dokku git:sync --build`. Run it again to redeploy |\n")
	s.WriteString("| `app.json` | Predeploy/postdeploy tasks, cron, health checks (deployed as `.paasout/app.json`) |\n")
	s.WriteString("| `Procfile` | One process type per component (deployed as `.paasout/Procfile`) |\n")
	s.WriteString("| `secrets.env` | Secret values (0600), handed to Dokku on stdin. See `secrets.env.example` |\n")
	s.WriteString("| `paasout.json` | What this app is, so later migrations to the same server can plan around it |\n")
	if len(g.notes) > 0 {
		fmt.Fprintf(&s, "| `%s` | What wasn't carried over, and what to do instead |\n", NotesFile)
	}
	s.WriteString("\nEveryday commands on the server:\n\n```sh\n")
	fmt.Fprintf(&s, "%s/deploy.sh              # redeploy the branch\n", b.Dir)
	fmt.Fprintf(&s, "dokku ps:report %s          # what's running\ndokku logs %s -t\n", g.name, g.name)
	fmt.Fprintf(&s, "dokku run %s <command>      # a one-off command\n", g.name)
	s.WriteString("```\n\nNotes:\n\n")
	s.WriteString("- PaaSOut points Dokku at `.paasout/app.json` and `.paasout/Procfile`; an `app.json` or `Procfile` in\n  your repo is ignored while those properties are set (`dokku app-json:set` / `dokku ps:set`).\n")
	s.WriteString("- Secret values go to Dokku on stdin (`config:import`). On an older Dokku without it, secret values reach the containers through\n  `" + EnvFile(g.name) + "` (`docker-options`), so they aren't in `dokku config` and buildpack builds don't see them.\n")
	if len(g.pre) > 0 || len(g.post) > 0 {
		s.WriteString("- Dokku runs the predeploy/postdeploy tasks with `/bin/bash -c` inside the image: it needs bash\n  (Alpine and busybox images don't have it). A failing predeploy task stops the deploy.\n")
	}
	if g.web() != nil {
		s.WriteString("- HTTPS: set DOKKU_LETSENCRYPT_EMAIL in your env file and redeploy once DNS points here. The certificate\n  covers every domain, the sslip.io preview included (Let's Encrypt rate-limits sslip.io).\n")
	}
	return s.String()
}
