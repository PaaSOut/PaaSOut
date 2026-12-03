package railway

import (
	"testing"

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
