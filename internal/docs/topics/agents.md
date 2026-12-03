# Using PaaSOut from an agent

This page is for AI agents that drive PaaSOut, and for the people who set them up. Every command
exists as an MCP tool (`paasout mcp`, over stdio) and as a CLI command with `--json`, except the
three a person runs (`approve`, `migrate` and `ui`, below). The tools and the CLI come from one
registry, so they always match.

## Set it up

    claude mcp add paasout -- paasout mcp

The server also offers every docs topic as a resource (`paasout://docs/<topic>`), the gotcha
catalog (`paasout://gotchas`), and a `migrate-app` prompt that walks through analyze, plan, a
person's approval, apply and verify.

## Claude Code plugin

In Claude Code, the PaaSOut plugin adds the MCP server and a skill, `move-app-off-paas`, that
walks the whole move: analyze, the env file, plan, the person's approval, apply, verify, cutover,
DNS and rollback. In a Claude Code session:

    /plugin marketplace add hillelcoren/paasout
    /plugin install paasout@paasout

Or from your shell: `claude plugin install paasout --marketplace hillelcoren/paasout`.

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
