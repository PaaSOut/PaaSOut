# Example apps

Three tiny apps written the way most App Platform apps are: buildpack builds (no Dockerfile), a dev
Postgres bound with `${db.DATABASE_URL}`, a health check. Each counts its visits in the database.
They're the golden-path test (`test/golden/do-to-coolify.sh`) and the launch demo.

    paasout analyze examples/node-postgres
    paasout plan examples/node-postgres --new --server demo --runtime coolify
