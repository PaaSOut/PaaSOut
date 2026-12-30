---
name: move-app-off-paas
description: Move an app off a PaaS (DigitalOcean App Platform, Heroku, Render, Railway, Fly.io, Vercel, Netlify) onto a server the person controls (a VPS, Hetzner, a droplet, their own server) with PaaSOut, running on Docker Compose, Coolify, Dokploy, Kamal or Dokku. Use when someone asks to move, migrate or self-host their app off App Platform/Heroku/Render/Railway/Fly/Vercel/Netlify, to cut their hosting bill, or to migrate to Coolify, Dokploy, Kamal or Dokku.
when_to_use: Examples - "move my App Platform app to Hetzner", "get my Heroku app onto my VPS", "migrate my Render service to Coolify", "our Railway bill is too high", "put this Fly app on my own server with Kamal", "self-host my Vercel project with Dokploy", "move my Netlify site to a VPS".
---

# Move an app off its PaaS with PaaSOut

PaaSOut reads the app from its platform, writes a plan (every action and its cost), and after a
person approves it, deploys the app on a server and switches over. You drive it; the person
approves. Follow these steps in order and don't skip the stops marked **Person**.

## Rules that always hold

- **Never handle secret values.** Ask for the path of an env file, never for values. Don't read,
  print, cat or grep that file, don't echo tokens, and don't put a value in a command line.
  PaaSOut's results carry secret names only; keep it that way in what you write.
- **Never approve.** Don't run `paasout approve`, and never pass `--yes` to `apply`, `cutover`,
  `remove` or `approve`. Approving is the person's step, in their own terminal. Over MCP there is
  no approve tool and `--yes` is ignored; on the CLI the flag exists for people scripting their
  own runs, not for you.
- **Never use `--approve=auto`** unless the person explicitly asks for it and understands it lets
  you change servers without them.
- PaaSOut never deletes or changes anything on the old platform, and never changes DNS. Say so
  when the person worries.

## Tools: MCP first, CLI otherwise

This plugin starts the PaaSOut MCP server (`paasout mcp`). Its tools are the command names with
underscores (`analyze`, `plan`, `apply`, `verify`, `cutover`, `servers_list`, `docs`, ...),
listed as `mcp__plugin_paasout_paasout__<name>` (or `mcp__paasout__<name>` if the person added
the server with `claude mcp add`). Inputs are the CLI flags with underscores (`--env-file` is
`env_file`). Every result has `summary`, `data` and `next`; follow `next`.

If the tools aren't there, use the CLI with `--json` (nothing prompts off a terminal; a missing
answer is an error naming the flag). Errors carry `code`, `hint` and often `retry_command`; read
the hint before retrying (`paasout docs troubleshooting`).

## 1. Check PaaSOut is installed

Run `paasout version`. If it's missing, ask the person before installing, offering one of:

    curl -fsSL https://PaaSOut.com/install.sh | sh
    brew install paasout/tap/paasout
    go install github.com/paasout/paasout/cmd/paasout@latest

After installing, the MCP server starts with the next session (or reconnect it in `/mcp`). Until
then, use the CLI.

## 2. Find the app and analyze it

Work out the source: a platform app (`do:<app>`, `heroku:<app>`, `render:<service>`,
`railway:<project-id>`, `fly:<app>`, `vercel:<project>`, `netlify:<site>`), a spec file
(`.do/app.yaml`, `render.yaml`, `fly.toml`, ...) or the repo directory. API sources need a read-only
token in the environment Claude Code was started from (`DIGITALOCEAN_TOKEN`, `HEROKU_API_KEY`,
`RENDER_API_KEY`, `RAILWAY_API_TOKEN`, `FLY_API_TOKEN`, `VERCEL_TOKEN`, `NETLIFY_AUTH_TOKEN`); if
it's missing, tell the person which one to export and to restart, and never ask them to paste it.
`sources_apps` (`paasout sources apps do`) lists an account's apps. Details: `paasout docs sources`.

Call `analyze` (add `current_cost` with their monthly bill in USD if they told you, since only
App Platform prices are known otherwise). Summarise for the person, briefly:

- **Components** (web, workers, jobs, static sites) and **databases**, each marked as moving or
  staying where it is. File storage (Spaces, S3, R2) always stays.
- **Secrets** they must supply: names only.
- **Gotchas**: every blocker and warning, each with its fix. A blocker must be fixed before apply.
- **Today's cost**, if known.

Ask what should stay behind (`keep`, e.g. a docs site) and whether databases should move
(`databases: move` copies the data onto the server; the default `attach` leaves the managed
database where it is). Ask where the app goes: a new server (`new`, with `provider`, `region`,
`size`: DigitalOcean, Hetzner, Vultr, Linode, Lightsail, Scaleway; needs that provider's token),
a server they already run (`host: root@<address>`), or next to an app they've moved
(`server`, see `servers_list`). And which runtime: `compose` (default), `coolify`, `dokploy`, `kamal` or `dokku`.

## 3. The env file (Person)

Ask the person for the path of an env file holding the secret values, one `KEY=VALUE` per line.
`export` writes `secrets.env.example` with every key the app needs, which they can copy and fill
in themselves. With `databases: move`, the env file holds the old database's connection. Then
call `analyze` again with `env_file` to confirm no key is missing (it reports names, not values).

## 4. Plan

Call `plan` with the source, the target choices, the env file, and any `keep` / `skip`
(`skip`: `backups`, `deploy-on-push`, `security-updates`, `volumes`). It writes
`paasout-plan-<app>.json` (or `out`). Nothing has changed anywhere yet. Show the person:

- the actions, in order;
- the server: size, region and monthly price (or $0 on a server they already pay for);
- **cost before and after, and the yearly saving**;
- the **capacity** line (does everything fit in the server's memory);
- the preview URL it will use;
- every gotcha with its fix, and anything that stays behind.

If it has blockers, fix what each says (or tell the person what they must do) and plan again.

## 5. Approval (Person)

Ask the person to run this in their own terminal:

    paasout approve paasout-plan-<app>.json

Explain why you can't: PaaSOut keeps approval as the one step only a person takes, because apply
creates servers that cost money and changes what runs there. The approval covers exactly this
plan; if anything changes (source, env file keys, server, PaaSOut's settings), the plan goes stale
and needs a new plan and approval. Wait until they say it's done.

## 6. Apply and verify

Call `apply` with the plan file. If it returns NEEDS_APPROVAL, the person hasn't approved yet:
show the `approve` command from the hint again. PLAN_STALE: plan again, and the person approves
the new plan. A failed apply is safe to repeat after fixing the cause, and keeps its approval.

Apply creates or prepares the server, deploys the app, makes a test copy of moved databases
(row counts checked per table; small differences are expected while the old app still writes)
and installs nightly backups. Then call `verify` (`paasout verify <app> --server <name>`) and
give the person the **preview URL** to try. The old app keeps running and serving users.

If the app has scheduled jobs, they now run on both sides. Before apply, ask which ones aren't safe
to run twice; `paasout docs cutover` says how to turn those off on the server and when to turn them
on again.

## 7. Cutover (Person approves first)

Only when the person is happy with the preview. Tell them to:

1. lower the TTL of the app's DNS records (ideally a day ahead);
2. stop the old app's writes (maintenance mode, or scale to zero), its workers and scheduled jobs
   included;
3. run `paasout approve paasout-plan-<app>.json --cutover` in their terminal.

Then call `cutover` with the plan file. It stops the app on the server, makes the final copy of
moved databases, checks every table's row count, restarts the app and lists the DNS records.
Show each record: name, type, the new value and the current (old) value. **Keep the old values:
they are the rollback.** DATA_MISMATCH means the old app is still writing: they stop it, and you
run cutover again. Cutover never touches DNS or the old platform.

After they change DNS, call `verify` until each domain points at the server. Tell them the
saving (`savings` prints a short text they can share).

**Rollback:** if databases moved, data written on the server since cutover isn't in the old
database. Before anything else, the old app stays in maintenance, the app on the server is stopped,
and they copy the data back (`paasout docs cutover` has the commands; it replaces the old database,
it doesn't merge). Then take the old app out of maintenance and point each DNS record back to the
old value cutover listed.

## Backups

Moved Postgres and MySQL databases get a nightly dump on the server, 7 kept. Without
`PAASOUT_BACKUP_S3_*` set the dumps stay only on the server, and the plan warns: suggest a bucket.
`backup` (`paasout backup <app> --server <name>`) takes one now and lists the dumps; suggest it
before risky changes. Restoring: `paasout docs backups`.

## Docs

https://paasout.com/docs, or `paasout docs <topic>` (the `docs` tool over MCP): `getting-started`,
`sources`, `servers`, `runtimes`, `databases`, `keep-and-skip`, `secrets`, `gotchas`,
`approvals`, `cutover`, `backups`, `volumes`, `deploy-on-push`, `remove`, `troubleshooting`,
`agents`. Read the relevant one before guessing at a flag; `paasout schema <command>` prints a
command's inputs.
