# The browser UI: paasout ui

`paasout ui` moves an app from a page in your browser instead of the terminal: the same steps,
the same commands, the same approvals. It runs on your machine only.

    paasout ui                 # opens your browser at the UI
    paasout ui --no-open       # prints the address instead
    paasout ui --port 8080     # a fixed port (default: a random free one)
    paasout ui --demo          # every screen on an example app; nothing changes

It prints an address such as `http://127.0.0.1:52144/?t=...` and keeps running until you press
Ctrl-C. Closing the terminal stops it too.

![The Plan step: acme-shop moves from App Platform to a new Hetzner server, $35.15 a month down to $20.09, with every action listed before anything changes](../../../docs/screenshots/05-plan.png)

## The steps

The page walks through nine steps, each one a command you could run yourself:

| Step | What you do | Command it runs |
|---|---|---|
| 01 Source | Pick the spec file, repo folder or reference, or list a platform account's apps | `analyze`, `sources apps` |
| 02 Analyze | See what moves and what stays, the gotchas, the secret names and today's cost | `analyze --keep` |
| 03 Target | Choose a new server (with its provider token and size), one you already run, or a server next to an app you've moved; the runtime; what to skip | `targets sizes` (choices for `plan`) |
| 04 Secrets | Choose your env file, or write a new one | `analyze --env-file` |
| 05 Plan | Read every action, the cost before and after, the capacity; download the plan file | `plan` |
| 06 Approve | Approve the plan | `approve <plan-file>` |
| 07 Deploy | Watch the live log; on an error, its fix and a Retry | `apply` |
| 08 Preview | Open the preview URL; HTTP checks, containers and DNS | `verify` |
| 09 Cutover | Approve the cutover, watch the final copy, get the DNS records and the rollback note | `approve --cutover`, `cutover`, `savings` |

"Apps on my servers" opens a read-only list of your servers and the apps on each
(`servers list`, `servers inspect`).

## Approvals

The Approve step records exactly the approval `paasout approve <plan-file>` records, bound to
the plan id: if anything changes, the plan id changes and needs a new approval. The cutover asks
for its own approval, bound like `paasout approve <plan-file> --cutover` to the server, the data
sources and the env file. Nothing else on the page approves anything; `--yes` means nothing
there.

The UI can approve because the person at the browser is the person at the terminal: only the
address printed in your terminal signs the page in. That's why `ui` is CLI only, like `approve`
and `migrate`, and never an MCP tool: an agent can't start it or approve through it. The page
approves the plans it makes; an agent uses the MCP tools, and you approve its plans with
`paasout approve`.

![The Approve step: what the plan does, a checkbox to confirm you've read it, and Approve and apply](../../../docs/screenshots/06-approve.png)

## Security

- **This machine only.** The server listens on 127.0.0.1 and answers only requests addressed to
  `127.0.0.1:<port>`, which blocks DNS-rebinding attacks from web pages.
- **A session token.** The address carries a random token. The first page load turns it into a
  cookie (HttpOnly, SameSite=Strict) and removes it from the address bar. Every request needs it.
- **Same origin only.** Anything that changes something must come from the UI's own page, as
  JSON; the server sends no CORS headers, and the page can't be framed by another site.
- **Nothing to download.** The page, fonts and scripts are inside the paasout binary; it works
  offline and loads nothing from the internet.

## Secrets

The page shows secret names, never values. Values reach PaaSOut in two ways only:

- **The env file.** Pick a file you have, or fill the form to write a new one. The form creates
  the file with permissions 0600, never overwrites an existing file, and clears the values from
  the page once it's saved.
- **A platform token**, to list an account's apps, or **a provider token**, on the Target step
  for a new server (one field per variable the provider needs, such as Lightsail's two AWS keys).
  It's set for this paasout process only, as if you had exported it before running
  `paasout ui`, and never saved: restarting `paasout ui` forgets it. Once it's set, the step
  lists the provider's sizes (`targets sizes`), cheapest first, marking the one plan picks. A
  token you exported before starting `paasout ui` works as it is.

No result, progress event, error or log line carries a value: they are redacted like every other
PaaSOut output (`paasout docs secrets`).

![The Secrets step: the three values acme-shop needs, by name only, all found in acme-shop.env](../../../docs/screenshots/04-secrets.png)

## Demo mode

`paasout ui --demo` shows every screen with an example app (a web service, two workers and a
managed Postgres database on App Platform), labelled DEMO. Analyze, plan, approve and savings run
the real code on it, with prices from PaaSOut.com's price list instead of a provider's API;
deploy, preview and cutover show example output. It uses a temporary state directory, so it never
touches `~/.paasout`, a provider or a server. Each screen opens straight from its address, such as
`/demo/plan` or `/demo/deploy-error`; add `?theme=dark` or `?theme=light` to pick the theme, and
`?shot` to hide the DEMO label for screenshots (demo mode only).
