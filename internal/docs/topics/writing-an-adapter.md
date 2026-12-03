# Writing an adapter

PaaSOut has three kinds of adapter, each a small Go interface in a registry:

- Source (`internal/sources`): turns a reference (file, repo dir, API id) into the canonical
  model (`internal/model`). Implement `Info`, `Match`, `Load`, register in `init()`.
- Runtime (`internal/runtimes`): generates files from the model (`Generate`) and deploys them
  (`Deploy`).
- Provider (`internal/providers`): creates servers (droplets, ...) and reaches them.

Add fixtures under `testdata/<source>/` and golden expectations; gotcha rules
(`internal/gotchas`) each need one fixture that triggers them and one that doesn't. Nothing else
is needed for a new adapter to appear in the CLI, MCP tools and docs.
