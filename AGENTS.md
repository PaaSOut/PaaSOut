# Working on PaaSOut (for coding agents)

- Go, one binary: `go build ./cmd/paasout`. Test: `go test ./...` (Docker-based checks run when
  Docker is available). Format with `gofmt`.
- Every capability is a command in `internal/cmds`, registered in `internal/commands`. The CLI
  (`internal/cli`) and the MCP server (`internal/mcpserver`) are generated from the registry;
  never add a CLI-only or MCP-only feature (approval is the one deliberate exception).
  `internal/cmds/parity_test.go` enforces this.
- Adapters: sources in `internal/sources/<name>`, runtimes in `internal/runtimes/<name>`,
  providers in `internal/providers/<name>`. Gotcha rules in `internal/gotchas`, each with a
  fixture that triggers it and one that doesn't. See `internal/docs/topics/writing-an-adapter.md`.
- Secret values must never reach a report, plan, result, event or log. Reports carry names only.
- Fixtures are generic (acme-*). Never commit real app specs, hostnames or keys.
