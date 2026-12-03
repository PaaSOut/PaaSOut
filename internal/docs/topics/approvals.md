# Approvals and plans

Nothing that changes a server runs until a person approves it. This page explains what a plan
is, the ways to approve one, and what an approval covers.

Every command has an effect: read, plan, local, create, costs-money or destructive. Anything that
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
| `migrate` | approve (CLI only: analyze, plan, your approval, apply, verify) | asks you, or `--yes` |
| `ui` | approve (CLI only: the browser UI, whose Approve step is your approval) | you click Approve |

## Plans and how to approve them

`paasout plan ... --out plan.json` writes the plan file: the actions, the cost of anything new,
the capacity check, the gotchas, and its `plan_id` (a hash of everything the plan depends on).
Without `--out` the file is `paasout-plan-<app>.json`. Read it: nothing has changed anywhere yet.

Approve it in one of these ways:

- `paasout approve plan.json` (a person, in a terminal; shows the plan, asks, and records the
  approval in `~/.paasout/approvals`),
- answering yes when `paasout apply` or `paasout migrate` asks in a terminal,
- the Approve step of `paasout ui` (the same approval, from the page the terminal signed in;
  `paasout docs ui`),
- `paasout apply plan.json --yes` (a person scripting it, e.g. CI),
- `paasout mcp --approve=auto` (explicit opt-in: the agent may apply without asking).

`apply` recomputes the plan from its inputs (source, env file keys, server state) and refuses
with [PLAN_STALE](/docs/troubleshooting/#plan-stale) if the `plan_id` changed. It also refuses a plan with blockers ([BLOCKED](/docs/troubleshooting/#blocked)) or with
secrets still missing ([MISSING_SECRETS](/docs/troubleshooting/#missing-secrets)).

## What an approval covers, and for how long

- An approval is for **one successful apply** of that plan. A failed apply keeps it, so you can
  fix the problem and run `paasout apply` again; once it succeeds, a later apply of the same plan
  needs a new approval.
- The plan id covers the source, the target, the generated files, the env file's keys **and the
  values of PaaSOut's own settings** (COOLIFY_URL, DOKPLOY_URL, PAASOUT_GIT_TOKEN, registry
  credentials, ...), without storing them. Change one and the plan is stale. A new PaaSOut
  version also makes older plans stale (the generated files record it).
- A **cutover approval** (`paasout approve <plan-file> --cutover`) is bound to the server (its host and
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
person keeps. Nor is `migrate`, which records the same approval as `approve` before it applies. Off a terminal, `approve` refuses ([NEEDS_TERMINAL](/docs/troubleshooting/#needs-terminal)) unless you pass `--yes` as the
person approving.

## When a command refuses

`apply`, `cutover` and `remove` refuse with an error code and exit code when an approval is
missing ([NEEDS_APPROVAL](/docs/troubleshooting/#needs-approval), exit 3), the plan changed ([PLAN_STALE](/docs/troubleshooting/#plan-stale), exit 4) or the plan is blocked
([BLOCKED](/docs/troubleshooting/#blocked) or [MISSING_SECRETS](/docs/troubleshooting/#missing-secrets), exit 5). Every code and its fix: `paasout docs troubleshooting`.
