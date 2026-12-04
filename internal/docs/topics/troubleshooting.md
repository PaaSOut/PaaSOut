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

## Any command

| Error | What it means | What to do |
|---|---|---|
| `BAD_FLAG` | A flag or its value is wrong: an unknown flag, `--databases` other than `attach` or `move`, a `--keep` name the app doesn't have, a `--skip` feature that doesn't exist, a `--name` with a run of hyphens (`acme---staging`), or `--approve` other than `terminal`, `plan-file` or `auto` | The message names the flag and the hint lists the values it takes. `paasout <command> --help` shows every flag |
| `MISSING_INPUT` | `approve` got neither a plan file nor `--remove <app> --server <name>` | Pass one of them |
| `BAD_INPUT` | Over MCP: the tool's arguments don't match its input schema | Call the `schema` tool with the command's name and fix the arguments |
| `UNKNOWN_COMMAND` | `schema` doesn't know that command | `paasout commands` lists them |
| `UNKNOWN_TOPIC` | `docs` doesn't know that topic | The hint lists every topic |
| `REMOTE_ERROR` | An ssh connection, a cloud provider or a platform API failed, for example ssh refused the key or the provider's credentials aren't set | Follow the hint. For ssh, check that `ssh user@address true` works without a password |
| `ERROR` | An error PaaSOut has no code for | Read the message. If it repeats, open an issue on GitHub with it |

## Reading the app (analyze, plan, export)

| Error | What it means | What to do |
|---|---|---|
| `SOURCE_UNREADABLE` | PaaSOut can't read the app from that reference | Pass a spec file, a repo directory or an API reference such as `do:<app>`. `paasout sources` lists every form. For an API source, check its token is exported in this shell |
| `UNKNOWN_SOURCE` | `sources apps` doesn't know that source | Use a prefix from `paasout sources`: `do`, `heroku`, `render`, `railway`, `fly`, `vercel` or `netlify` |
| `NOT_LISTABLE` | A file source has no account to list | Pass the spec file or the repo directory to `analyze` directly |
| `ENV_FILE` | The env file can't be read | Check the path, and that every line is `KEY=VALUE` |
| `SOURCE_ERROR` | `sources apps` couldn't list the account's apps: the platform's API refused or failed | Follow the hint, usually about the token: check it's exported and can read the account |
| `UNKNOWN_RUNTIME` | `--runtime` names a runtime PaaSOut doesn't have | Use `compose`, `coolify`, `dokploy`, `kamal` or `dokku`. `paasout targets` lists them |
| `DIR_NOT_EMPTY` | `export` would write into a directory that already has files | Choose another `--out`, or pass `--force` to overwrite |

## Planning

| Error | What it means | What to do |
|---|---|---|
| `MISSING_TARGET` | The plan has no server | Add `--new`, `--host user@address` or `--server NAME` |
| `SERVER_EXISTS` | `--new` with the name of a server you already have | Drop `--new` to put the app on that server, or choose another `--server` name |
| `UNKNOWN_SERVER` | None of your servers has that name | `paasout servers list` shows them. `paasout servers add` saves one you already run |
| `UNKNOWN_PROVIDER` | No provider with that name | Use one from `paasout targets`, or `--host` for a server you already run |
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
| `PORT_IN_USE` | `paasout ui --port N` couldn't listen on 127.0.0.1:N | Choose another `--port`, or leave it out for a random free one |
| `DEMO_ONLY` | The demo (`paasout ui --demo`) plans only a new Hetzner or DigitalOcean server: it has no real server to inspect, and no other provider's prices | Choose "A new server" at Hetzner or DigitalOcean in the demo, or run `paasout ui` without `--demo` |

## Applying

| Error | What it means | What to do |
|---|---|---|
| `PLAN_STALE` | Something changed since the plan was made: the source, the env file's keys, a PaaSOut or runtime setting, the server, or the PaaSOut version | Plan again, read the new plan, and approve it |
| `RUN_IN_PROGRESS` | Another `apply`, `cutover` or `remove` of the same plan, or on the same server, is running on this machine (another terminal, UI tab or agent). One runs at a time, so two applies can't create two servers | Wait for it to finish, then run the command again (the error gives it) |
| `BLOCKED` | The plan has blockers | Fix each blocker the plan lists, then plan again |
| `MISSING_SECRETS` | Secrets still have no value | Add them to the env file and plan again. `paasout export` writes `secrets.env.example` with every key |
| `SOURCE_SECRETS` | Reading secret values from the platform failed | Check the source token still works, or put the values in the env file |
| `SECRET_FORMAT` | A secret value contains a single quote, which `secrets.env` can't hold | Change the value, or set it on the server by hand |
| `GIT_TOKEN_ACCESS` | On coolify or dokploy, `PAASOUT_GIT_TOKEN` can't manage the repo's deploy keys: GitHub answered 403 or 404 (or 401: the token is wrong or expired). These runtimes clone a private GitHub repo with a read-only deploy key PaaSOut adds with the token, so apply checks this first. Nothing was created | Make a fine-grained token for the repo with Administration: Read and write (and Contents: Read), put it in the env file as `PAASOUT_GIT_TOKEN`, then plan again (the error gives the command), approve and apply. Or use compose, dokku or kamal, which need only Contents: Read (`paasout docs deploy-on-push`) |
| "GitHub refused a read-only deploy key … deploy keys are disabled for this repository" | On coolify or dokploy, the token is fine but the repo's organisation has turned deploy keys off, so GitHub won't accept the key these runtimes clone with | An owner of the organisation allows deploy keys in its settings (GitHub docs: "Restricting deploy keys in your organization"), then apply again. Or use compose, dokku or kamal, which clone with the token instead (`paasout docs deploy-on-push`) |
| `SERVER_MISMATCH` | The provider already has a PaaSOut server with that name, but another size or region | Choose another `--server` name and plan again, or delete that server at the provider. Nothing was created |
| `REMOTE_FAILED` | A step failed on the server | The error ends with the last lines of its output. Fix the cause and run `paasout apply` again |
| `DEPLOY_FAILED` | The deploy failed on the server: a build, a pre-deploy job or a health check | Read the log tail in the error, fix the cause, and run `paasout apply` again |
| `COOLIFY` | A Coolify step failed: installing it, its API token, or a deployment | The message says which step, and the hint what to do, for example check `COOLIFY_API_TOKEN` in the env file. Then run `paasout apply` again |
| "Healthcheck logs: … curl: not found … wget: not found", then "New container is unhealthy" (coolify) | Coolify runs the health check inside the container with curl or wget, and the image has neither: Nixpacks' images for Go and Rust apps, distroless, scratch and `-slim` images. The app itself may be fine | Nothing: PaaSOut turns Coolify's check off for that application and deploys it again (`paasout docs runtimes`). If the apply still stops, update PaaSOut. To keep Coolify's check, which rolls back an unhealthy version, install curl in the image, e.g. `RUN apt-get update && apt-get install -y --no-install-recommends curl` in its Dockerfile |
| `DOKPLOY` | A Dokploy step failed: installing it, its API key, or a deployment | The message says which step, and the hint what to do, for example set `DOKPLOY_API_KEY` in the env file. Then run `paasout apply` again |
| `DATA_SOURCE` | The old database's connection values are missing or unusable, so the test copy can't start | Put the old database's connection values in the env file, then plan again |
| `DATA_COPY_FAILED` | Copying the old database to the server failed | Check that the old database accepts connections from the server (trusted sources, firewall or VPC), then run `paasout apply` again. A Postgres copy is all or nothing. A MySQL copy that failed partway leaves the server's database partly replaced until the retry succeeds |
| `DATA_TARGET` | The runtime didn't say where the new database is on the server | Run `paasout apply` again. If it repeats, open an issue on GitHub with the message |
| `BACKUP_FAILED` | Installing the nightly backup failed | Run `paasout apply` again |
| `PLAN_UNREADABLE`, `PLAN_INVALID` | The file isn't a PaaSOut plan | Make a fresh one with `paasout plan` |

## Cutting over

| Error | What it means | What to do |
|---|---|---|
| `NOT_APPLIED` | The plan hasn't been applied to its server yet | Run `paasout apply` on the plan first |
| `DATA_RUNTIME` | The plan's runtime can't find the app's databases for the final copy | Every built-in runtime can. Plan again with the current PaaSOut, apply, then cut over |
| `CUTOVER_CHANGED` | The env file or the plan changed since the cutover was approved | Plan again, and approve the cutover again |
| `DATA_MISMATCH` | A table's row count differs after the final copy. The old app is probably still writing | Stop the old app's writes, then run `paasout cutover` again. DNS hasn't changed |
| `RESTART_FAILED` | The copy matched, but the app didn't start. The server's database is now the live one | Run `paasout apply` on the plan to start the app. It won't copy data over it. Then change DNS |
| `ALREADY_CUT_OVER` | The app was already cut over. A second cutover would replace the live data with the old platform's | Usually nothing. Only if you mean it: approve again with `--cutover` and run `paasout cutover --repeat` |

More on each: `paasout docs cutover`.

## Backups, servers and removing

| Error | What it means | What to do |
|---|---|---|
| `NO_BACKUPS` | The app has no backup job on that server | Backups come with apply, for Postgres and MySQL the app runs on the server, unless the plan has `--skip backups` |
| `APP_NOT_FOUND` | PaaSOut didn't deploy that app on that server | `paasout servers inspect <server>` lists the apps there |
| `BAD_APP` | That isn't an app name: it's empty, has a slash, a dot or a space, or a run of hyphens. From `plan`: the app's name on its platform has a run of hyphens, which would share another app's volumes | Pass the app's name as `paasout servers inspect <server>` lists it; for `plan`, pick a name with `--name` (the hint suggests one) |
| `CANT_REMOVE` | The app runs on a runtime this PaaSOut can't remove apps from | Update PaaSOut. Every built-in runtime supports `remove` |
| `REMOVE_FAILED` | A removal step failed on the server | Fix the cause the message shows, then run `paasout remove` again. It's safe to repeat, and the approval holds until it succeeds |
| `DEPLOY_IN_PROGRESS` | A deploy of the app (deploy on push, or `deploy.sh` run by hand) was still running after remove waited 15 minutes. Its cron jobs are already off; its containers weren't removed | Let the deploy finish (its log is `autodeploy.log` in the app's directory), then run `paasout remove` again. The approval holds until it succeeds |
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
