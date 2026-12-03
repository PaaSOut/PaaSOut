# Approvals and plans

Every command has an effect: read, plan, local, create, costs-money, destructive. Anything that
creates, costs money or destroys runs only with a person's approval. `paasout commands` shows
each command's effect.

| Command | Effect | Needs approval |
|---|---|---|
| `analyze`, `verify`, `sources`, `sources apps`, `targets`, `gotchas`, `servers list`, `servers inspect`, `backup`, `savings`, `docs`, `commands`, `schema`, `version` | read | no |
| `plan` | plan (writes the plan file) | no |
| `export`, `servers add`, `servers remove` | local (writes local files only) | no |
| `apply` | costs-money | yes, the plan |
| `cutover` | destructive | yes, its own (`--cutover`) |
| `remove` | destructive | yes, its own (`--remove`) |

## Plans

`paasout plan ... -o plan.json` writes the plan: actions, cost of anything new, capacity,
gotchas, and its `plan_id` (default file name `paasout-plan-<app>.json`). Read it; nothing has
changed anywhere yet.

Approve it by one of:

- `paasout approve plan.json` (a person, in a terminal; shows the plan, asks, and records the
  approval in `~/.paasout/approvals`),
- answering yes when `paasout apply` asks in a terminal,
- `paasout apply plan.json --yes` (a person scripting it, e.g. CI),
- `paasout mcp --approve=auto` (explicit opt-in: the agent may apply without asking).

`apply` recomputes the plan from its inputs (source, env file keys, server state) and refuses
with PLAN_STALE if the `plan_id` changed. It also refuses a plan with blockers (BLOCKED) or with
secrets still missing (MISSING_SECRETS).

## What an approval covers, and for how long

- An approval is for **one successful apply** of that plan. A failed apply keeps it, so you can
  fix the problem and run `paasout apply` again; once it succeeds, a later apply of the same plan
  needs a new approval.
- The plan id covers the source, the target, the generated files, the env file's keys **and the
  values of PaaSOut's own settings** (COOLIFY_URL, DOKPLOY_URL, PAASOUT_GIT_TOKEN, registry
  credentials, ...), without storing them. Change one and the plan is stale. A new PaaSOut
  version also makes older plans stale (the generated files record it).
- A **cutover approval** (`paasout approve <plan> --cutover`) is bound to the server (its host and
  address), the databases being copied and where they come from, and the env file. If any of them
  changes, cutover refuses and asks for a new approval. It's used up when the cutover succeeds.
- A **removal** (`paasout approve --remove <app> --server <name> [--delete-data]`) is bound to the
  server (its host and address), the app and whether its data goes too. Approving one that keeps
  the data doesn't cover `--delete-data`. It's used up when `paasout remove` succeeds; a failed
  removal keeps it for the retry.
- `paasout servers add NAME --host ...` won't re-point an existing server name at a different host
  unless you pass `--replace` (a person's step: over MCP it's refused).
- If a new server was created by a plan whose apply then failed, re-running that same plan works:
  PaaSOut recognises the server it created (same plan, provider, region and size).

## Approval modes

`--approve=MODE` sets how approval works:

| Mode | Where | Meaning |
|---|---|---|
| `terminal` | CLI default | A person confirms in the terminal, or approved earlier with `paasout approve` |
| `plan-file` | MCP default | Only what a person approved with `paasout approve` runs |
| `auto` | opt-in | No approval step; for CI you control, or `paasout mcp --approve=auto` |

`--yes` on `apply`, `cutover` and `remove` is CLI only: over MCP it's ignored, and a person
approves with `paasout approve`. `approve` is never offered over MCP: approving is the step a
person keeps. Off a terminal, `approve` refuses (NEEDS_TERMINAL) unless you pass `--yes` as the
person approving.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | done |
| 1 | error |
| 2 | usage: a flag or input is wrong (the message names it) |
| 3 | needs a person's approval (NEEDS_APPROVAL), or approval declined |
| 4 | the plan is stale (PLAN_STALE): plan again |
| 5 | blocked: blockers, missing secrets, or data that doesn't match |
| 6 | the server or provider failed: read the log tail; retrying is safe |
