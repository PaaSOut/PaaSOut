# Using PaaSOut from an agent

Every command exists as an MCP tool (`paasout mcp`, stdio) and as a CLI command with `--json`.
Both are generated from one registry, so they always match. A tool's name is the command's with
underscores: `servers inspect` is `servers_inspect`.

    claude mcp add paasout -- paasout mcp

The server also offers every docs topic as a resource (`paasout://docs/<topic>`), the gotcha
catalog (`paasout://gotchas`), and a `migrate-app` prompt that walks through analyze, plan, a
person's approval, apply and verify.

Rules that make it safe and predictable:

- Read and plan tools run freely: `analyze`, `plan`, `export`, `verify`, `servers_list`,
  `servers_inspect`, `servers_add`, `servers_remove`, `sources`, `sources_apps`, `targets`,
  `gotchas`, `backup`, `savings`, `docs`, `commands`, `schema`, `version`.
- `apply` changes servers and may cost money. Over MCP it runs only after a person approves the
  plan in a terminal with `paasout approve <plan-file>`. An agent can't approve. If `apply`
  returns NEEDS_APPROVAL, show the person the plan summary and that command, then retry.
- `cutover` and `remove` need their own approval each time:
  `paasout approve <plan-file> --cutover` and `paasout approve --remove <app> --server <name>`.
- A plan has a `plan_id` (a content hash). `apply` recomputes it and refuses with PLAN_STALE if
  anything changed; run `plan` again.
- Secret values never appear in any result. Reports list secret names; values go from the env
  file straight to the server, and server output is redacted. Ask the person for the env file's
  path, never for the values.
- Every result has `summary` (short text), `data` (structured) and `next` (the logical next
  calls, with arguments; a step only a person can take is marked so). Errors have `code`,
  `message`, `hint` and often `retry_command`.
- CLI: off a terminal nothing ever prompts; a missing answer is an error naming the flag.
  `--events` streams NDJSON progress on stdout. `paasout schema <command>` prints a command's
  input JSON Schema.

`paasout mcp --approve=auto` lets the agent apply, cut over and remove without a person's
approval. Use it only where you mean that (`paasout docs approvals`).

## Typical flow

1. `analyze` the app.
2. The person supplies the env file with the secret values.
3. `plan`, and show the person the actions, the cost and the gotchas.
4. The person runs `paasout approve <plan-file>`.
5. `apply`, then `verify`: give the person the preview URL.
6. The person stops the old app's writes and runs `paasout approve <plan-file> --cutover`.
7. `cutover`, then `verify` after the person changes DNS.

`cutover` replaces the server's data with a final copy, so it needs its own approval.
