package kamal

import (
	"fmt"
	"strings"

	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/compose"
)

// shq quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// EnvFile is where Kamal keeps a role's env file on the host (relative to root's home): it's
// written when the role boots, which tells deploy.sh whether this is the app's first deploy.
func EnvFile(app, role string) string {
	return "/root/.kamal/apps/" + app + "/env/roles/" + role + ".env"
}

func (g *gen) primary() string { return g.roles[0].Name }

// wrapper is bin/kamal: Kamal from its official image, on this server, against this server.
func (g *gen) wrapper() string {
	img := Image
	if g.buildpck {
		img = packImage()
	}
	return `#!/bin/sh
# Runs Kamal 2 on this server from its official image (` + Image + `), against this server:
# Kamal reaches it over ssh to itself with the key in ` + KeyDir + `, and builds and runs
# containers with this server's Docker. Usage (in ` + runtimes.AppDir(g.name) + `): bin/kamal app logs -f
set -e
cd "$(dirname "$0")/.."
IMAGE=` + img + `
[ -n "${VERSION:-}" ] || VERSION=$(cat .version 2>/dev/null || true)
TTY=""; if [ -t 0 ] && [ -t 1 ]; then TTY=-t; fi
mkdir -p /root/.docker
exec docker run --rm -i $TTY --network host \
  -v "$PWD:/workdir" -v /var/run/docker.sock:/var/run/docker.sock \
  -v ` + KeyDir + `:/root/.ssh -v /root/.docker:/root/.docker \
  --env-file kamal.env ${VERSION:+-e VERSION="$VERSION"} ${PAASOUT_FIRST_DEPLOY:+-e PAASOUT_FIRST_DEPLOY=1} \
  "$IMAGE" "$@"
`
}

func packImage() string {
	return "paasout/kamal-pack:" + strings.TrimPrefix(Image[strings.LastIndex(Image, ":")+1:], "v") + "-pack" + strings.TrimPrefix(PackVersion, "v")
}

// kamalDockerfile adds the pack CLI to Kamal's image: Kamal's buildpack builder runs `pack`.
func kamalDockerfile() string {
	return `# Kamal's image plus the Cloud Native Buildpacks CLI, for apps built without a Dockerfile.
FROM ` + Image + `
RUN apk add --no-cache curl \
 && case "$(uname -m)" in aarch64) s=-arm64;; *) s="";; esac \
 && curl -fsSL "https://github.com/buildpacks/pack/releases/download/` + PackVersion + `/pack-` + PackVersion + `-linux${s}.tgz" | tar -xz -C /usr/local/bin pack
`
}

// execLines runs jobs with `kamal app exec` in a new container of the version being deployed.
func (g *gen) execLines(b *strings.Builder, jobs []string, names []string) {
	for i, j := range jobs {
		fmt.Fprintf(b, "echo \"PaaSOut: running %s\"\n", names[i])
		fmt.Fprintf(b, "kamal app exec --roles %s --version \"$KAMAL_VERSION\" %s\n", g.primary(), shq(j))
	}
}

func (g *gen) preDeployHook() string {
	if len(g.pre) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# PaaSOut: the old platform's pre-deploy jobs. Kamal runs this hook after building the new\n")
	b.WriteString("# version and before booting it (https://kamal-deploy.org/docs/hooks/pre-deploy/); a failing job\n")
	b.WriteString("# stops the deploy and the running version stays live.\n")
	b.WriteString("set -e\n")
	b.WriteString("if [ -n \"${PAASOUT_FIRST_DEPLOY:-}\" ]; then\n")
	b.WriteString("  # `kamal app exec` uses the role's env file, which Kamal writes when it first boots the app.\n")
	b.WriteString("  echo \"PaaSOut: first deploy, so the pre-deploy jobs run from the post-deploy hook this once\"\n")
	b.WriteString("  exit 0\nfi\n")
	cmds, names := jobCommands(g.pre)
	g.execLines(&b, cmds, names)
	return b.String()
}

func (g *gen) postDeployHook() string {
	if len(g.pre) == 0 && len(g.post) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# PaaSOut: runs after the new version is live (https://kamal-deploy.org/docs/hooks/overview/).\n")
	b.WriteString("set -e\n")
	if len(g.pre) > 0 {
		b.WriteString("if [ -n \"${PAASOUT_FIRST_DEPLOY:-}\" ]; then\n")
		cmds, names := jobCommands(g.pre)
		var inner strings.Builder
		g.execLines(&inner, cmds, names)
		for _, l := range strings.Split(strings.TrimSuffix(inner.String(), "\n"), "\n") {
			b.WriteString("  " + l + "\n")
		}
		b.WriteString("fi\n")
	}
	cmds, names := jobCommands(g.post)
	g.execLines(&b, cmds, names)
	return b.String()
}

func jobCommands(cs []*model.Component) ([]string, []string) {
	var cmds, names []string
	for _, c := range cs {
		cmds = append(cmds, c.Command)
		names = append(names, c.Name)
	}
	return cmds, names
}

func (g *gen) crontab() string {
	if len(g.crons) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# PaaSOut: scheduled jobs for %s (installed as /etc/cron.d/paasout-%s, server time zone).\n", g.name, g.name)
	b.WriteString("# Each runs in a new container of the current version, with the app's environment.\n")
	b.WriteString("SHELL=/bin/sh\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n")
	for _, c := range g.crons {
		cmd := strings.ReplaceAll(shq(c.Command), "%", `\%`) // % ends a cron command
		fmt.Fprintf(&b, "%s root cd %s && bin/kamal app exec --roles %s %s >> /var/log/paasout-%s-%s.log 2>&1\n",
			c.Schedule, runtimes.AppDir(g.name), g.primary(), cmd, g.name, compose.Slug(c.Name))
	}
	return b.String()
}

// deployScript fetches the code and runs `kamal setup` (idempotent: accessories boot once, the
// app deploys every time). Plain bash: run it by hand on the server, or from CI over ssh.
func (g *gen) deployScript() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("#!/usr/bin/env bash")
	w("# PaaSOut deploy script for %s with Kamal 2. Safe to run again: fetches the branch and runs", g.name)
	w("# `kamal setup` from Kamal's image on this server. Kamal keeps the running version when the build,")
	w("# the pre-deploy hook or the health check fails.")
	w("set -euo pipefail")
	w(`cd "$(dirname "$0")"`)
	w("umask 022")
	w("APP=%s", shq(g.name))
	w(`log() { printf '==> %%s\n' "$*"; }`)
	w(`fail() { printf 'paasout: %%s\n' "$*" >&2; exit 1; }`)
	w("")
	w("# secrets.env: the app's secret values. paasout.env: PaaSOut's own settings (PAASOUT_*), read")
	w("# only here. generated.env: values made here once and kept (registry and database passwords).")
	w("touch secrets.env paasout.env generated.env && chmod 600 secrets.env paasout.env generated.env")
	w(". ./paasout.env")
	w(`gen() { grep -q "^$1=" generated.env || echo "$1=$(openssl rand -hex 24)" >> generated.env; }`)
	w("gen KAMAL_REGISTRY_PASSWORD")
	for _, v := range g.passwordVars() {
		w("gen %s", v)
	}
	w(`IP="${PAASOUT_SERVER_IP:-$(curl -fsS4 --max-time 5 https://ifconfig.me || hostname -I | awk '{print $1}')}"`)
	w(`case "$(uname -m)" in x86_64|amd64) ARCH=amd64;; aarch64|arm64) ARCH=arm64;; *) fail "Kamal builds for amd64 or arm64, not $(uname -m)";; esac`)
	w("command -v docker >/dev/null || fail \"Docker is missing (paasout apply installs it)\"")
	w("# Values deploy.yml reads through ERB (not secret).")
	w(`printf 'PAASOUT_SERVER_IP=%%s\nPAASOUT_ARCH=%%s\n' "$IP" "$ARCH" > kamal.env`)
	w("")
	w("# The server's own image registry, on loopback only (Kamal pushes to it and pulls from it).")
	w(`docker start paasout-registry >/dev/null 2>&1 || docker run -d --name paasout-registry --restart unless-stopped \`)
	w(`  -p %s:5000 -v paasout-registry:/var/lib/registry registry:3 >/dev/null`, Registry)
	w("")
	w("# Kamal reaches this server over ssh to itself, with a key made for that.")
	w(`install -d -m 700 %s /root/.ssh && touch /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys`, KeyDir)
	w(`[ -f %s/id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -C paasout-kamal -f %s/id_ed25519`, KeyDir, KeyDir)
	w(`grep -qF "$(cut -d' ' -f2 %s/id_ed25519.pub)" /root/.ssh/authorized_keys || cat %s/id_ed25519.pub >> /root/.ssh/authorized_keys`, KeyDir, KeyDir)
	w(`printf 'Host %%s\n  HostName 127.0.0.1\n  User root\n  IdentityFile /root/.ssh/id_ed25519\n' "$IP" > %s/config`, KeyDir)
	if g.buildpck {
		w(`docker image inspect %s >/dev/null 2>&1 || { log "adding the pack CLI to Kamal's image"; docker build -q -t %s - < kamal.Dockerfile >/dev/null; }`, packImage(), packImage())
	}
	w("")
	if g.build.Image != nil {
		if host, _, _ := strings.Cut(g.build.Image.Registry, "/"); g.build.Image.Registry != "" && host != "docker.io" {
			w(`if [ -n "${PAASOUT_REGISTRY_USER:-}" ]; then`)
			w(`  printf '%%s' "${PAASOUT_REGISTRY_PASSWORD:-}" | docker login %s -u "$PAASOUT_REGISTRY_USER" --password-stdin >/dev/null`, shq(host))
			w("fi")
		}
		w(`COMMIT=%s`, shq(imageVersion(g.build.Image.Tag, g.build.Image.Digest)))
	} else {
		src := g.srcDir()
		w("# A private repo's token goes in an HTTP header through git's GIT_CONFIG_* environment, for")
		w("# the fetch only: never on a command line, never on disk.")
		w(`log "fetching %s (%s)"`, g.build.Git.Repo, g.build.Git.Branch)
		w(`mkdir -p src && { [ -d %s/.git ] || git init -q %s; }`, src, src)
		w(`( if [ -n "${PAASOUT_GIT_TOKEN:-}" ]; then`)
		w(`    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=%s`, runtimes.GitHubHeaderKey)
		w(`    GIT_CONFIG_VALUE_0="Authorization: Basic $(printf 'x-access-token:%%s' "$PAASOUT_GIT_TOKEN" | base64 | tr -d '\n')"; export GIT_CONFIG_VALUE_0`)
		w(`  fi`)
		w(`  git -C %s fetch -q --depth 1 %s %s ) || fail "fetching %s failed (a private repo needs PAASOUT_GIT_TOKEN)"`, src, shq(g.build.Git.URL), shq(g.build.Git.Branch), g.build.Git.Repo)
		w(`git -C %s checkout -qf --detach FETCH_HEAD && git -C %s clean -qfdx`, src, src)
		w(`COMMIT=$(git -C %s rev-parse --short=12 HEAD)`, src)
	}
	w("")
	w("# .kamal/secrets with the values (0600): generated passwords, your secrets, and values built")
	w("# from them (dotenv ${VAR} references). Kamal reads it; it never leaves this server.")
	w(`mkdir -p .kamal && ( umask 077; { echo "# Written by deploy.sh; do not commit."; cat generated.env secrets.env secrets.derived; } > .kamal/secrets.new )`)
	w(`chmod 600 .kamal/secrets.new && mv .kamal/secrets.new .kamal/secrets`)
	if len(g.dbs) > 0 {
		var names []string
		for _, a := range g.dbs {
			names = append(names, a.Host)
		}
		w("")
		w("# Kamal names each database accessory's container <app>-<accessory>, which two apps can share")
		w("# (blog + main-db, blog-main + db), and doesn't boot an accessory whose container exists: never")
		w("# use a container another app made. Containers carry a %s label; older PaaSOut releases", LabelApp)
		w("# made unlabelled ones, which this app owns when it recorded them (accessories) or deployed")
		w("# before it kept that record.")
		w(`for c in %s; do`, strings.Join(names, " "))
		w(`  owner=$(docker inspect -f '{{index .Config.Labels "%s"}}' "$c" 2>/dev/null) || continue`, LabelApp)
		w(`  [ "$owner" = "$APP" ] && continue`)
		w(`  if [ -z "$owner" ] && { grep -qxF "$c" accessories 2>/dev/null || { [ -f .version ] && [ ! -f accessories ]; }; }; then continue; fi`)
		w(`  fail "a container named $c already exists and this app didn't make it (another app's database?), so Kamal would use it. Rename the database or the app (--name) and plan again."`)
		w("done")
		w(`printf '%%s\n' %s > accessories`, strings.Join(names, " "))
	}
	if dirs := g.volumeDirs(); len(dirs) > 0 {
		w("# Persistent volumes: host directories the containers mount, kept across deploys and rollbacks.")
		w("mkdir -p %s", strings.Join(dirs, " "))
	}
	w(`FIRST=""; [ -f %s ] || FIRST=1`, EnvFile(g.name, g.primary()))
	w(`log "deploying $APP $COMMIT with Kamal (kamal setup)"`)
	w(`VERSION="$COMMIT" PAASOUT_FIRST_DEPLOY="$FIRST" bin/kamal setup`)
	w("# Promote: bin/kamal (and cron jobs) use this version from now on.")
	w(`echo "$COMMIT" > .version`)
	w(`if [ -f crontab ]; then install -m 644 crontab /etc/cron.d/paasout-$APP; else rm -f /etc/cron.d/paasout-$APP; fi`)
	w("rm -f paasout-$APP.paused # left by a cutover that was cut off")
	w(`echo "$(date -u +%%FT%%TZ) $COMMIT" >> releases.log`)
	if g.main.Kind == model.KindService {
		w(`log "deployed $APP ($COMMIT). Preview: https://$APP.$IP.sslip.io"`)
	} else {
		w(`log "deployed $APP ($COMMIT)"`)
	}
	return b.String()
}

func imageVersion(tag, digest string) string {
	if d := strings.TrimPrefix(digest, "sha256:"); d != "" {
		if len(d) > 12 {
			d = d[:12]
		}
		return d
	}
	return orDefault(tag, "latest")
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
	return `# Deploy on push, as the PaaS did. Copy to .github/workflows/paasout-deploy.yml in the app's repo
# and add two repository secrets: PAASOUT_HOST (user@server-ip) and PAASOUT_SSH_KEY (a private key
# whose public half is in the server's ~/.ssh/authorized_keys). deploy.sh fetches the branch and
# runs Kamal on the server; CI needs neither Ruby nor a registry.
name: Deploy (PaaSOut, Kamal)
on:
  push:
    branches: [` + orDefault(g.build.Git.Branch, "main") + `]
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
	fmt.Fprintf(&s, "# %s with Kamal 2 (generated by PaaSOut)\n\n", g.name)
	fmt.Fprintf(&s, "Source: `%s` (%s). These files live in `%s` on the server, and form a normal\n", g.app.Source.Ref, g.app.Source.Kind, b.Dir)
	s.WriteString("Kamal project: copy `config/deploy.yml`, `.kamal/secrets` (the committed form reads values from\nthe environment) and `.kamal/hooks/` into your repo to run Kamal from a laptop or CI.\n\n")
	s.WriteString("| File | What it is |\n|---|---|\n")
	s.WriteString("| `config/deploy.yml` | The Kamal config: one role per long-running component, accessories for dev databases |\n")
	s.WriteString("| `.kamal/secrets` | On the server: the values (0600), written by deploy.sh. In the bundle: names only |\n")
	s.WriteString("| `.kamal/hooks/` | pre-deploy / post-deploy jobs, run with `kamal app exec` |\n")
	s.WriteString("| `bin/kamal` | Runs Kamal from its official image on this server, against this server |\n")
	s.WriteString("| `deploy.sh` | Fetch the branch, write `.kamal/secrets`, `kamal setup`. Run it again to redeploy |\n")
	s.WriteString("| `paasout.json` | What this app is, so later migrations to the same server can plan around it |\n")
	if len(g.notes) > 0 {
		fmt.Fprintf(&s, "| `%s` | What wasn't carried over, and what to do instead |\n", NotesFile)
	}
	s.WriteString("\nEveryday commands, in this directory on the server:\n\n```sh\n./deploy.sh                 # redeploy the branch\nbin/kamal details           # what's running\nbin/kamal app logs -f\n")
	fmt.Fprintf(&s, "bin/kamal app exec --roles %s -i 'sh'   # a shell in a new container\nbin/kamal rollback <version>  # versions are commit hashes (releases.log)\n```\n\n", g.primary())
	s.WriteString("How it runs:\n\n")
	s.WriteString("- Kamal runs here, from `" + Image + "`, and connects to this server over ssh to itself\n  (key and ssh config in `" + KeyDir + "`; root login by key must be allowed, as on Ubuntu by default).\n")
	s.WriteString("- Images go to a registry on this server (`registry:3`, container `paasout-registry`, bound to\n  `" + Registry + "`), not to Docker Hub. Kamal's own `localhost:5555` local registry forwards a port\n  from the deploying machine to each host, which can't work when they are the same machine.\n")
	s.WriteString("- kamal-proxy gets Let's Encrypt certificates for every host in `proxy.hosts`, the sslip.io preview\n  included, on the first HTTPS request to each (custom domains once DNS points here).\n")
	if len(g.pre) > 0 {
		s.WriteString("- Pre-deploy jobs run in the pre-deploy hook against the new version. On the very first deploy Kamal\n  has no env file for the app yet, so they run right after it boots instead (post-deploy hook).\n")
	}
	if len(g.crons) > 0 {
		s.WriteString("- Scheduled jobs: `/etc/cron.d/paasout-" + g.name + "` runs `bin/kamal app exec` (a new container each time).\n")
	}
	if g.main.HealthCheck == nil || g.main.HealthCheck.Path == "" {
		s.WriteString("- The old platform had no HTTP health check, so kamal-proxy checks `/`: it must answer 200.\n")
	}
	return s.String()
}
