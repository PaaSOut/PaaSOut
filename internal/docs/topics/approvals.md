# Approvals and plans

Commands have an effect: read, plan, local, create, costs-money, destructive. Anything that
creates, costs money or destroys runs only from an approved plan.

- `paasout plan ... -o plan.json` writes the plan: actions, cost of anything new, capacity,
  gotchas, and its `plan_id`.
- Approve it by one of:
  - `paasout approve plan.json` (a person, in a terminal; records the approval locally),
  - answering yes when `paasout apply` asks in a terminal,
  - `paasout apply plan.json --yes` (a person scripting it, e.g. CI),
  - `paasout mcp --approve=auto` (explicit opt-in: the agent may apply without asking).
- `apply` recomputes the plan from its inputs (source, env file keys, server state) and refuses
  if the `plan_id` changed.

## What an approval covers, and for how long

- An approval is for **one successful apply** of that plan. A failed apply keeps it, so you can
  fix the problem and run `paasout apply` again; once it succeeds, a later apply of the same plan
  needs a new approval.
- The plan id covers the source, the target, the generated files, the env file's keys **and the
  values of PaaSOut's own settings** (COOLIFY_URL, DOKPLOY_URL, PAASOUT_GIT_TOKEN, registry
  credentials, ...), without storing them. Change one and the plan is stale.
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
