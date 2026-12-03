# Persistent volumes

A platform's persistent disk or volume holds files that must survive a redeploy: uploads, a
SQLite database, generated files. PaaSOut finds them in Render disks, Fly volumes, Railway
volumes and Compose volumes (and host directories a Compose service writes to), and mounts a
volume at the same path on the server. Deploys and rollbacks keep it.

**The files are not copied.** The volume starts empty on the server. The plan's gotchas give, for
each volume, one command that archives it on the old platform and one that restores it on the
server. Run them with the old app's writes stopped, just before DNS changes.

## What the plan says

The plan has one action for the volumes:

    Mount 1 persistent volume(s): uploads at /app/uploads (web, worker)

and three kinds of findings:

- **Volumes are mounted on the server** (handled): where each one lives on the server.
- **Volume data is NOT copied** (warning): the commands that copy each one across.
- **Runs several instances on one volume** (warning), when a component has more than one
  instance: on the platform each instance may have had a disk of its own; on the server they
  share one. Fine for uploads; files only one process may write (SQLite, lock files) need a
  single instance.

When the platform gave a volume a size (a Render disk's `sizeGB`, say) larger than the server's
free disk, the plan warns too. What a volume really holds is usually less: check with `du -sh`
on the old platform.

## Where volumes live on the server

A volume is named `<app>--<volume>` (lowercase letters, digits and hyphens; the double hyphen
keeps two apps' volumes apart). Components that named the same volume share it.

| Runtime | The volume on the server |
|---|---|
| compose | Docker volume `<app>--<volume>` in the app's Compose project. Deploys never remove it (only `docker compose down -v` would). |
| coolify | A persistent storage on each application (`POST /applications/<uuid>/storages`, type `persistent`): the Docker volume `<app>--<volume>`. One that's already at the path is kept. |
| dokploy | A volume mount on each application (`mounts.create`, type `volume`): the Docker volume `<app>--<volume>`. One that's already at the path is kept. |
| kamal | The host directory `/opt/paasout/volumes/<app>/<volume>`, as `--volume` in the role's `options`. Jobs run in the primary role, with its volumes. |
| dokku | `/var/lib/dokku/data/storage/<app>--<volume>`, created with `storage:ensure-directory` (owned by Dokku's default user, 32767) and mounted with `storage:mount`, which reaches every process. |

Kamal's directory is created by root: if the app runs as another user, `chown` it once.

## Copy the files across

Each copy is two commands: archive on the old platform into `<volume>.tgz` on your machine, then
restore it on the server. The gotcha prints them with the real app, component, path and volume
names filled in. Here they are for a volume `uploads` mounted at `/app/uploads` by component
`web` of app `acme-shop`.

Archive, by old platform:

    # Fly.io
    fly ssh console -a acme-shop -s -C 'tar cz -C /app/uploads .' > uploads.tgz

    # Railway (through base64, so binary data survives the terminal)
    railway ssh --service web -- sh -c 'tar cz -C /app/uploads . | base64' | tr -d '\r' | base64 -d > uploads.tgz

    # Render (the service's SSH address, from the Render Dashboard)
    ssh <web's Render SSH address> 'tar cz -C /app/uploads .' > uploads.tgz

    # Compose, a named volume (on the old host)
    docker run --rm -v acme-shop_uploads:/v alpine tar cz -C /v . > uploads.tgz

    # Compose, a host directory (on the old host)
    tar cz -C ./uploads . > uploads.tgz

Restore, by runtime:

    # compose, coolify, dokploy: a Docker volume
    ssh root@<server> 'docker run --rm -i -v acme-shop--uploads:/v alpine tar xz -C /v' < uploads.tgz

    # kamal
    ssh root@<server> 'mkdir -p /opt/paasout/volumes/acme-shop/uploads && tar xz -C /opt/paasout/volumes/acme-shop/uploads' < uploads.tgz

    # dokku
    ssh root@<server> 'mkdir -p /var/lib/dokku/data/storage/acme-shop--uploads && tar xz -C /var/lib/dokku/data/storage/acme-shop--uploads' < uploads.tgz

Then check the app on its preview URL with the restored files, and change DNS.

## Leave volumes out

`--skip volumes` on `plan` mounts nothing. Use it when the files moved to object storage (S3, R2,
Spaces). Otherwise files written at those paths are lost on every redeploy, and the plan warns
about that. See `paasout docs keep-and-skip`.

## When you remove the app

`paasout remove` keeps the app's volumes, and says where each one is and how to delete it.
`--delete-data` deletes them too (`paasout docs remove`).
