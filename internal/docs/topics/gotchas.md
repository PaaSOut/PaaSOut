# Gotchas

A PaaS does things silently that a plain server won't do until someone sets them up: it injects
variables, runs release commands, routes private hostnames, deploys on push, backs up its
databases, keeps a disk across deploys. A gotcha is one of those, found in your app. PaaSOut
checks every app against a set of rules, each with a stable id, and reports what it finds in
`analyze` and `plan`.

    paasout gotchas            # every rule: id and title
    paasout gotchas --json     # the same, with the sources each rule applies to

Some rules apply to every app (platform variables, custom domains, scheduled jobs),
others to one source (Fly's auto-stop, Render's preview environments, Heroku add-ons). A few
look at your code too when you pass `--repo path/to/checkout` (for example, code that reads the
platform's visitor-IP header, such as `Fly-Client-IP`).

## Severities

| Severity | Meaning | What you do |
|---|---|---|
| blocker | The migration can't be applied until it's resolved | Fix it (the finding says how), then plan again. `apply` refuses a plan with blockers |
| warning | It works after the move only if someone acts on the fix | Read the fix and do it, before or after apply as it says |
| info | PaaSOut handles it; shown so nothing is a surprise | Nothing |

An info finding marked handled is something PaaSOut does for you: the variables it fills in, the
pre-deploy job it runs before the new containers start, the volume it mounts at the same path.
Warnings and blockers need you.

## How they show

`analyze` and `plan` print a count, then every blocker and warning with its fix:

    Gotchas: 0 blockers, 5 warnings, 6 handled for you.
      [warning] Managed database: Database "db" (postgres, cluster "acme-pg") is a managed cluster
      outside the app. ... Fix: Either keep it: add the server to its trusted sources (or the same
      VPC) and put its connection values in --env-file; or plan with --databases move ...

`analyze --detail` also lists what's handled automatically. With `--json` (or over MCP) every
finding is in `data`, with its `rule`, `severity`, `title`, `detail`, `fix`, `handled` and the
`components` it concerns.

The plan adds findings about the target too: the runtime's needs (a port taken, too little
memory for Coolify or Dokploy), the server (capacity, a domain another app serves, password SSH)
and the options you chose (`--skip backups`, a backup bucket without credentials). Blockers come
first, then warnings, then info.

The gotchas you get depend on the runtime: `--runtime` on `analyze` tailors them (deploy on push,
for example, differs between compose and Kamal).

## Found one it misses?

Each rule is something a platform did silently that a plain server won't. If your move hit one
PaaSOut didn't catch, open an issue at https://github.com/PaaSOut/PaaSOut/issues with what
the platform did and what broke, so it can be fixed or added as a rule once, in the open; every
plan after that release catches it. Or write the rule yourself: `paasout docs writing-an-adapter`.

## Every rule

`paasout gotchas` lists every rule PaaSOut checks. Each is tested with one fixture that triggers
it and one that doesn't. Writing a new one: `paasout docs writing-an-adapter`.
