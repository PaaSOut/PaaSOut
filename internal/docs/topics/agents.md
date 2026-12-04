# Using PaaSOut from an agent

This page is for AI agents that drive PaaSOut, and for the people who set them up. Every command
exists as an MCP tool (`paasout mcp`, over stdio) and as a CLI command with `--json`, except the
three a person runs (`approve`, `migrate` and `ui`, below). The tools and the CLI come from one
registry, so they always match.

## Why use PaaSOut from your agent

An agent can move an app on its own, but it improvises a new migration each time from what it
remembers, with a shell that holds the person's tokens. Through PaaSOut it runs the same tested
steps instead:

- every app is checked against the gotcha catalog (`paasout gotchas`): release commands, cron,
  workers, private database networks, buildpacks, proxy headers and the rest;
- every change and its cost goes into a plan a person approves; the agent can't approve, and a
  plan that changed since is refused (`PLAN_STALE`);
- secret values never appear in a result, so they never reach the agent;
- the data copy is checked table by table, and cutover lists each DNS record's old value;
- apply, cutover and remove take a lock per plan and per server, so two agents (or an agent and
  a person) can't run them at once (`RUN_IN_PROGRESS`).

When a move turns up something PaaSOut missed, tell the person and suggest an issue at
https://github.com/PaaSOut/PaaSOut/issues, so it can be fixed once, for everyone.

## Set it up

    claude mcp add paasout -- paasout mcp

The server also offers every docs topic as a resource (`paasout://docs/<topic>`), the gotcha
catalog (`paasout://gotchas`), and a `migrate-app` prompt that walks through analyze, plan, a
person's approval, apply and verify.

## Claude Code plugin

In Claude Code, the PaaSOut plugin adds the MCP server and a skill, `move-app-off-paas`, that
walks the whole move: analyze, the env file, plan, the person's approval, apply, verify, cutover,
DNS and rollback. In a Claude Code session:

    /plugin marketplace add paasout/paasout
    /plugin install paasout@paasout

Or from your shell: `claude plugin install paasout --marketplace paasout/paasout`.

The skill starts when someone asks to move an app off App Platform, Heroku, Render, Railway, Fly,
Vercel or Netlify, or to cut their hosting bill; `/paasout:migrate` starts it by hand. The plugin
runs `paasout mcp`, so the `paasout` binary must be on your `PATH` (`paasout docs install`). Use the
plugin or `claude mcp add`, not both.

## Inputs and results

- **Tool names** are the command names with underscores: `servers inspect` is `servers_inspect`.
- **Inputs** are the CLI's arguments and flags, with underscores for dashes: `--env-file` is
  `env_file`, the `<source>` argument is `source`. `paasout schema <command>` prints a command's
  input JSON Schema. `paasout commands` lists every command with its effect.
- **Results** have `summary` (short text), `data` (structured) and `next`: the logical next
  calls, with their arguments. A step only a person can take is marked so.
- **Errors** have `code`, `message`, `hint` and often `retry_command`. Every code and its fix:
  `paasout docs troubleshooting`.
- **On the CLI**, off a terminal nothing ever prompts: a missing answer is an error naming the
  flag. `--events` streams NDJSON progress on stdout.

## What needs a person

| Tools | Effect | Runs |
|---|---|---|
| `analyze`, `verify`, `sources`, `sources_apps`, `targets`, `gotchas`, `servers_list`, `servers_inspect`, `backup`, `savings`, `docs`, `commands`, `schema`, `version` | Read only | Freely |
| `plan`, `export`, `servers_add`, `servers_remove` | Write local files only | Freely |
| `apply` | Changes a server, may cost money | Only after a person runs `paasout approve <plan-file>` |
| `cutover` | Replaces the server's data | Only after a person runs `paasout approve <plan-file> --cutover` |
| `remove` | Takes an app off a server | Only after a person runs `paasout approve --remove <app> --server <name>` |

- `approve` is never an MCP tool. An agent can't approve, and `--yes` is ignored over MCP.
  Neither is `migrate` (a person's guided run that includes the approval): an agent calls
  `analyze`, `plan`, `apply` and `verify` one by one. Nor is `ui`, the browser UI, where a person
  moves an app and approves the plans the page makes. The plans you make, a person approves with
  `paasout approve`.
- If `apply`, `cutover` or `remove` returns `NEEDS_APPROVAL`, show the person the plan summary and
  the `approve` command from the hint. When they've run it, call the tool again.
- A plan has a `plan_id`, a hash of its inputs. `apply` recomputes it and refuses with `PLAN_STALE`
  if anything changed: run `plan` again, and the person approves the new plan.
- `servers_add` with `replace` is refused over MCP: re-pointing a server name is a person's step.

`paasout mcp --approve=auto` lets the agent apply, cut over and remove without a person's
approval. Use it only where you mean that (`paasout docs approvals`).

## Secrets

Secret values never appear in any result. Reports list secret names; values go from the env file
straight to the server, and server output is redacted. Ask the person for the env file's path,
never for the values.

## Typical flow

1. `analyze` the app, and show the person what moves, what needs them and which secrets to supply.
2. The person writes the env file with the secret values, and gives you its path.
3. `plan`, and show the person the actions, the cost and the gotchas.
4. The person runs `paasout approve <plan-file>`.
5. `apply`, then `verify`. Give the person the preview URL to try.
6. The person stops the old app's writes and runs `paasout approve <plan-file> --cutover`.
7. `cutover`. Show the person the DNS records to change.
8. After the person changes DNS, `verify` until each domain points at the server.
