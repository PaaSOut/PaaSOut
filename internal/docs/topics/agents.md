# Using PaaSOut from an agent

Every command exists as an MCP tool (`paasout mcp`, stdio) and as a CLI command with `--json`.
Both are generated from one registry, so they always match.

    claude mcp add paasout -- paasout mcp

Rules that make it safe and predictable:

- Read and plan tools run freely: `analyze`, `plan`, `export`, `verify`, `servers_list`,
  `servers_inspect`, `sources`, `targets`, `gotchas`, `docs`, `schema`.
- `apply` changes servers and may cost money. Over MCP it runs only after a person approves the
  plan in a terminal with `paasout approve <plan-file>`. An agent can't approve. If `apply`
  returns NEEDS_APPROVAL, show the person the plan summary and that command, then retry.
- A plan has a `plan_id` (a content hash). `apply` recomputes it and refuses with PLAN_STALE if
  anything changed; run `plan` again.
- Secret values never appear in any result. Reports list secret names; values go from the env
  file straight to the server, and server output is redacted.
- Every result has `summary` (short text), `data` (structured) and `next` (the logical next
  calls, with arguments). Errors have `code`, `message`, `hint` and often `retry_command`.
- CLI: off a terminal nothing ever prompts; a missing answer is an error naming the flag.
  `--events` streams NDJSON progress on stdout.

Typical flow: `analyze` → (person supplies the env file) → `plan` → person runs `approve` →
`apply` → `verify` → (person stops the old app and runs `approve --cutover`) → `cutover` → `verify`.
`cutover` replaces the server's data with a final copy, so it needs its own approval.
