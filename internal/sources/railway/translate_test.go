package railway

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/model"
)

type srcT = struct {
	Repo  string `json:"repo"`
	Image string `json:"image"`
}

func imageService(name, image string, vars map[string]string) ServiceData {
	return ServiceData{ID: "svc-" + name, Name: name, Instance: &Instance{Source: &srcT{Image: image}}, Variables: vars}
}

func repoService(name string, d *Domains, vars map[string]string) ServiceData {
	return ServiceData{ID: "svc-" + name, Name: name, Instance: &Instance{Source: &srcT{Repo: "acme/" + name}}, Variables: vars, Domains: d}
}

func translate(svcs ...ServiceData) *model.App {
	return Translate(&Snapshot{Project: Project{ID: "prj", Name: "acme"}, Environment: Named{ID: "env", Name: "production"}, Services: svcs}, "railway:prj")
}

func envOf(app *model.App, comp string) map[string]model.EnvVar {
	out := map[string]model.EnvVar{}
	for _, e := range app.Component(comp).Env {
		out[e.Key] = e
	}
	return out
}

// Only the database images themselves are databases; tools named after one are app services.
func TestDatabaseImagesExact(t *testing.T) {
	dbs := map[string]model.Engine{
		"postgres:16": model.EnginePostgres, "ghcr.io/railwayapp-templates/postgres-ssl:16": model.EnginePostgres,
		"postgis/postgis:16-3.4": model.EnginePostgres, "timescale/timescaledb:latest-pg16": model.EnginePostgres,
		"mysql:8": model.EngineMySQL, "mariadb:11": model.EngineMySQL, "redis:7": model.EngineRedis,
		"bitnami/redis:7": model.EngineRedis, "valkey/valkey:8": model.EngineValkey, "mongo:7": model.EngineMongo,
	}
	for img, engine := range dbs {
		app := translate(imageService("x", img, nil))
		if len(app.Databases) != 1 || app.Databases[0].Engine != engine {
			t.Errorf("%s: databases %+v, want one %s", img, app.Databases, engine)
		}
	}
	for _, img := range []string{"postgrest/postgrest:v12", "mongo-express:1", "rediscommander/redis-commander:latest",
		"redis/redisinsight:2", "mysql/mysql-router:8", "eeshugerman/postgres-backup-s3:16", "postgres-backup:1"} {
		app := translate(imageService("x", img, nil))
		if len(app.Databases) != 0 || app.Component("x") == nil {
			t.Errorf("%s is an app service, not a database: %+v", img, app.Databases)
		}
	}
}

// ${{svc.RAILWAY_PUBLIC_DOMAIN}} is ${APP_DOMAIN} only for the service that serves it; another
// public service's is its own custom domain, and one with no custom domain stays a Railway value.
func TestPublicDomainReferences(t *testing.T) {
	refs := map[string]string{
		"WEB_HOST":   "${{web.RAILWAY_PUBLIC_DOMAIN}}",
		"API_HOST":   "${{api.RAILWAY_PUBLIC_DOMAIN}}",
		"ADMIN_HOST": "${{admin.RAILWAY_PUBLIC_DOMAIN}}",
	}
	app := translate(
		repoService("web", &Domains{Custom: []string{"shop.acme.test"}}, refs),
		repoService("api", &Domains{Custom: []string{"api.acme.test"}}, nil),
		repoService("admin", &Domains{Railway: []string{"admin-production.up.railway.app"}}, nil),
	)
	env := envOf(app, "web")
	if e := env["WEB_HOST"]; e.Value != "${APP_DOMAIN}" || e.Secret {
		t.Errorf("WEB_HOST: %+v", e)
	}
	if e := env["API_HOST"]; e.Value != "api.acme.test" || e.Secret || len(e.Bindings) != 0 {
		t.Errorf("API_HOST must be api's own domain: %+v", e)
	}
	if e := env["ADMIN_HOST"]; !e.Secret || !e.FromSource || e.Value != "" {
		t.Errorf("ADMIN_HOST must stay a Railway value: %+v", e)
	}

	// One public service serves every host, the preview URL included.
	app = translate(repoService("web", &Domains{Railway: []string{"web.up.railway.app"}}, map[string]string{"HOST": "${{RAILWAY_PUBLIC_DOMAIN}}"}),
		repoService("worker", nil, map[string]string{"WEB_HOST": "${{web.RAILWAY_PUBLIC_DOMAIN}}", "SELF": "${{worker.RAILWAY_PUBLIC_DOMAIN}}"}))
	if e := envOf(app, "web")["HOST"]; e.Value != "${APP_DOMAIN}" {
		t.Errorf("HOST: %+v", e)
	}
	if e := envOf(app, "worker")["WEB_HOST"]; e.Value != "${APP_DOMAIN}" {
		t.Errorf("worker WEB_HOST: %+v", e)
	}
	if e := envOf(app, "worker")["SELF"]; !e.FromSource || e.Value != "" {
		t.Errorf("a private service's public domain isn't the app's: %+v", e)
	}
}

// A value mixing a literal credential with references stays a secret read from Railway.
func TestBindKeepsLiteralCredentialsSecret(t *testing.T) {
	app := translate(imageService("Postgres", "postgres:16", nil), repoService("web", nil, map[string]string{
		"LEAKY_URL":   "postgres://admin:hunter2@${{Postgres.RAILWAY_PRIVATE_DOMAIN}}:5432/app",
		"REDIS_LEAK":  "redis://:hunter2@${{Postgres.RAILWAY_PRIVATE_DOMAIN}}:6379",
		"QUERY_LEAK":  "http://${{Postgres.RAILWAY_PRIVATE_DOMAIN}}/x?token=hunter2",
		"BOUND_URL":   "postgresql://${{Postgres.PGUSER}}:${{Postgres.PGPASSWORD}}@${{Postgres.PGHOST}}:5432/${{Postgres.PGDATABASE}}?sslmode=disable",
		"LITERAL_USR": "postgresql://app:${{Postgres.PGPASSWORD}}@${{Postgres.PGHOST}}:5432/app",
	}))
	env := envOf(app, "web")
	for _, k := range []string{"LEAKY_URL", "REDIS_LEAK", "QUERY_LEAK"} {
		if e := env[k]; !e.Secret || !e.FromSource || e.Value != "" {
			t.Errorf("%s must stay secret: %+v", k, e)
		}
	}
	for _, k := range []string{"BOUND_URL", "LITERAL_USR"} {
		if e := env[k]; e.Secret || len(e.Bindings) == 0 {
			t.Errorf("%s has no literal credential and binds: %+v", k, e)
		}
	}
}

// Variables bound to a database stay readable from Railway, so --databases move (which rewrites
// them to the new database) still reads the old connection at apply.
func TestDatabaseBindingsSourceReadable(t *testing.T) {
	app := translate(imageService("Postgres", "postgres:16", nil), repoService("web", nil, map[string]string{
		"DATABASE_URL": "${{Postgres.DATABASE_URL}}",
		"RELEASE":      "${{RAILWAY_GIT_COMMIT_SHA}}",
	}))
	if len(app.SourceReadable) != 1 || app.SourceReadable[0] != "DATABASE_URL" {
		t.Errorf("source readable: %v", app.SourceReadable)
	}
	dbenv.Move(app)
	if e := envOf(app, "web")["DATABASE_URL"]; e.Value != "${postgres.DATABASE_URL}" || !app.Databases[0].Moved {
		t.Errorf("moved: %+v %+v", e, app.Databases)
	}
	if len(app.SourceReadable) != 1 || app.SourceReadable[0] != "DATABASE_URL" {
		t.Errorf("after move, the old DATABASE_URL must stay readable from Railway: %v", app.SourceReadable)
	}
}
