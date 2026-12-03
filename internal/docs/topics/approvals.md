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
