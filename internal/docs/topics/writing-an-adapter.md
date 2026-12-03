# Writing an adapter

PaaSOut has three kinds of adapter, each a small Go interface in a registry:

- Source (`internal/sources/<name>`): turns a reference (file, repo dir, API id) into the
  canonical model (`internal/model`). Implement `Info`, `Match` and `Load`, and register in
  `init()`. A file source registers its spec file names with `sources.RegisterSpecFile`, so a
  repo directory finds them. An API source can also implement `Lister` (for `sources apps`) and
  `SecretReader` (secret values read at apply, straight to the server).
- Runtime (`internal/runtimes/<name>`): generates files from the model (`Generate`, which must be
  deterministic: plan ids hash its output), says what it needs on a server (`PlanServer`, read
  only) and deploys them (`Deploy`, safe to run again, leaving `paasout.json` in the app's
  directory). Optional: `DataRuntime` and `AppStopper` for `--databases move` and cutover,
  `Remover` for `paasout remove`.
- Provider (`internal/providers/<name>`): creates servers and finds the ones it created. Its
  `Info` names the credentials' env vars and where to create them; `RegionFor` maps an area to
  its nearest region. Every new server gets the same first-boot setup (`providers.CloudInit`).

Every adapter's tests call the contract tests in `internal/adaptertest` (`adaptertest.Source`,
`adaptertest.Runtime`, `adaptertest.Provider`), which check what the rest of PaaSOut relies on:
deterministic files, no secret values anywhere, mounted volumes, and so on.

Add fixtures under `testdata/<source>/` (generic names: acme-*, never a real app, hostname or
key) and golden expectations; gotcha rules (`internal/gotchas`) each need one fixture that
triggers them and one that doesn't. Nothing else is needed for a new adapter to appear in the
CLI, MCP tools and docs. `paasout docs gotchas` says how findings are shown.
