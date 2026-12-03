# Troubleshooting

When a command fails, it prints an error code, a message and a hint that says what to do. This
page lists every code by the step where you meet it, with the fix. With `--json` (or over MCP)
the error has `code`, `message`, `hint` and often `retry_command`.

Two rules cover most failures:

- **Running a command again is safe.** A failed `apply`, `cutover` or `remove` can run again,
  and keeps its approval for the retry.
- **When something changed, plan again.** A plan is bound to its inputs. If the source, the env
  file's keys, a setting or the server changes, make a new plan and approve it.

## Exit codes

| Code | Meaning | What to do |
|---|---|---|
| 0 | Done | Nothing |
| 1 | Error | Read the message |
| 2 | Usage: a flag or input is wrong | Fix the flag the message names |
| 3 | Needs a person's approval, or the approval was declined | A person runs `paasout approve` |
| 4 | The plan is stale | Plan again, then approve the new plan |
| 5 | Blocked: blockers, missing secrets, or data that doesn't match | Fix what the message lists |
| 6 | The server or provider failed | Read the log tail, fix it, run the same command again |

## Reading the app (analyze, plan, export)

| Error | What it means | What to do |
|---|---|---|
| `SOURCE_UNREADABLE` | PaaSOut can't read the app from that reference | Pass a spec file, a repo directory or an API reference such as `do:<app>`. `paasout sources` lists every form. For an API source, check its token is exported in this shell |
| `UNKNOWN_SOURCE` | `sources apps` doesn't know that source | Use a prefix from `paasout sources`: `do`, `heroku`, `render`, `railway`, `fly` or `vercel` |
| `NOT_LISTABLE` | A file source has no account to list | Pass the spec file or the repo directory to `analyze` directly |
| `ENV_FILE` | The env file can't be read | Check the path, and that every line is `KEY=VALUE` |

## Planning

| Error | What it means | What to do |
|---|---|---|
| `MISSING_TARGET` | The plan has no server | Add `--new`, `--host user@address` or `--server NAME` |
| `SERVER_EXISTS` | `--new` with a name that's already in your inventory | Drop `--new` to put the app on that server, or choose another `--server` name |
| `UNKNOWN_SERVER` | No server with that name in your inventory | `paasout servers list` shows them. `paasout servers add` registers one you have |
| `UNKNOWN_PROVIDER` | No provider with that name | Use one from `paasout targets`, or `--host` for a server you already have |
| `UNKNOWN_SIZE` | The provider has no size with that slug | The message lists where to find the slugs |
| `SIZE_NOT_IN_REGION` | That size isn't offered in that region | Choose a region the message lists, or another `--size` |
| `NO_SIZE` | No shared-CPU size in the region has enough memory | Pass `--size` and `--region` yourself |
| `NO_SSH_KEY` | No public key to put on the new server | Create one with `ssh-keygen -t ed25519`, or pass `--ssh-key path/to/key.pub` |

A plan with blockers is still written, so you can read it. Each blocker says how to fix it. Fix
them, then plan again.

## Approving

| Error | What it means | What to do |
|---|---|---|
| `NEEDS_APPROVAL` | The command changes a server and no person approved it | A person runs the `approve` command the hint shows, in a terminal. Then run the command again |
| `NEEDS_TERMINAL` | `approve` ran where nobody can answer | Run it in a terminal, or pass `--yes` if you are the person approving |
| `DECLINED` | You answered no | Nothing changed. Run the command again when you're ready |

## Applying

| Error | What it means | What to do |
|---|---|---|
| `PLAN_STALE` | Something changed since the plan was made: the source, the env file's keys, a PaaSOut or runtime setting, the server, or the PaaSOut version | Plan again, read the new plan, and approve it |
| `BLOCKED` | The plan has blockers | Fix each blocker the plan lists, then plan again |
| `MISSING_SECRETS` | Secrets still have no value | Add them to the env file and plan again. `paasout export` writes `secrets.env.example` with every key |
| `SOURCE_SECRETS` | Reading secret values from the platform failed | Check the source token still works, or put the values in the env file |
| `SECRET_FORMAT` | A secret value contains a single quote, which `secrets.env` can't hold | Change the value, or set it on the server by hand |
| `SERVER_MISMATCH` | The provider already has a PaaSOut server with that name, but another size or region | Choose another `--server` name and plan again, or delete that server at the provider. Nothing was created |
| `REMOTE_FAILED` | A step failed on the server | The error ends with the last lines of its output. Fix the cause and run `paasout apply` again |
| `BACKUP_FAILED` | Installing the nightly backup failed | Run `paasout apply` again |
| `PLAN_UNREADABLE`, `PLAN_INVALID` | The file isn't a PaaSOut plan | Make a fresh one with `paasout plan` |

## Cutting over

| Error | What it means | What to do |
|---|---|---|
| `NOT_APPLIED` | The plan hasn't been applied to its server yet | Run `paasout apply` on the plan first |
| `CUTOVER_CHANGED` | The env file or the plan changed since the cutover was approved | Plan again, and approve the cutover again |
| `DATA_MISMATCH` | A table's row count differs after the final copy. The old app is probably still writing | Stop the old app's writes, then run `paasout cutover` again. DNS hasn't changed |
| `RESTART_FAILED` | The copy matched, but the app didn't start. The server's database is now the live one | Run `paasout apply` on the plan to start the app. It won't copy data over it. Then change DNS |
| `ALREADY_CUT_OVER` | The app was already cut over. A second cutover would replace the live data with the old platform's | Usually nothing. Only if you mean it: approve again with `--cutover` and run `paasout cutover --repeat` |

More on each: `paasout docs cutover`.

## Backups and removing

| Error | What it means | What to do |
|---|---|---|
| `NO_BACKUPS` | The app has no backup job on that server | Backups come with apply, for Postgres and MySQL the app runs on the server, unless the plan has `--skip backups` |
| `APP_NOT_FOUND` | PaaSOut didn't deploy that app on that server | `paasout servers inspect <server>` lists the apps there |
| `SERVER_EXISTS` | `servers add` with a name that points at another host | Choose another name, or pass `--replace` if the name really is that host now |

## Problems without an error code

- **SSH fails.** PaaSOut uses your own `ssh`, keys and `~/.ssh/config`. Check that
  `ssh user@address` works. For another port or key, set `PAASOUT_SSH_OPTIONS` (for example
  `-p 2222 -i ~/.ssh/deploy_key`). On a server you already have, the user must be root or have
  passwordless sudo.
- **The preview URL doesn't answer.** Run `paasout verify <app> --server <name>`. It checks the
  containers, the preview URL and the health check. With the compose runtime, read the logs with
  `docker compose logs -f` in `/opt/paasout/apps/<app>` on the server.
- **The domain still shows the old app.** DNS takes as long as the record's TTL to change. Run
  `paasout verify` until it says the domain points at the server. A domain proxied through
  Cloudflare shows Cloudflare's addresses: check the origin in Cloudflare's DNS settings.
- **You want to undo the move.** Roll back with `paasout docs cutover`, then take the app off the
  server with `paasout docs remove`.
