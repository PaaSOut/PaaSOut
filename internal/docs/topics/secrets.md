# Secrets

- Platforms don't give secret values back (App Platform returns them encrypted), so you supply
  them: an env file with KEY=VALUE lines, passed as `--env-file`.
- PaaSOut reads only the keys when analyzing and planning. At apply, it copies just the keys the
  app needs (plus any PAASOUT_* settings) into `/opt/paasout/apps/<app>/secrets.env` (mode 0600).
- Values never appear in reports, plans, results or logs; server output is scrubbed of them.
- Optional settings: `PAASOUT_GIT_TOKEN` (read access to a private repo, used only while
  fetching, never left in git config).
- Values containing a single quote can't be stored in secrets.env; change them or set them on the
  server by hand.
