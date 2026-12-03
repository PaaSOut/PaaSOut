package dbenv

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
)

func laravel() *model.App {
	return &model.App{Name: "shop", Env: []model.EnvVar{
		{Key: "DB_HOST", Secret: true}, {Key: "DB_PORT", Value: "25060"}, {Key: "DB_DATABASE", Value: "defaultdb"},
		{Key: "DB_USERNAME", Secret: true}, {Key: "DB_PASSWORD", Secret: true}, {Key: "DB_CA_CERT", Secret: true},
	}, Components: []model.Component{{Name: "web", Kind: model.KindService}}}
}

func TestInferDiscrete(t *testing.T) {
	app := laravel()
	d := Infer(app, map[string]string{"DB_HOST": "db-mysql-nyc1-1234-do-user-1-0.b.db.ondigitalocean.com"})
	if d == nil || d.Engine != model.EngineMySQL || !d.Inferred || !d.Managed || d.EnvKeys["host"] != "DB_HOST" || d.EnvKeys["password"] != "DB_PASSWORD" {
		t.Fatalf("%+v", d)
	}
	if Infer(app, nil) != nil {
		t.Error("inferring twice must add nothing")
	}
}

func TestEngineHints(t *testing.T) {
	cases := []struct {
		env    []model.EnvVar
		values map[string]string
		want   model.Engine
	}{
		{[]model.EnvVar{{Key: "DATABASE_URL", Secret: true}}, map[string]string{"DATABASE_URL": "postgres://u:p@h:5432/d"}, model.EnginePostgres},
		{[]model.EnvVar{{Key: "DATABASE_URL", Secret: true}}, map[string]string{"DATABASE_URL": "mysql://u:p@h/d"}, model.EngineMySQL},
		{[]model.EnvVar{{Key: "POSTGRES_URL", Secret: true}}, nil, model.EnginePostgres},
		{[]model.EnvVar{{Key: "DB_HOST"}, {Key: "DB_CONNECTION", Value: "pgsql"}}, nil, model.EnginePostgres},
		{[]model.EnvVar{{Key: "DB_HOST"}, {Key: "DB_PORT", Value: "3306"}}, nil, model.EngineMySQL},
		{[]model.EnvVar{{Key: "DB_HOST", Secret: true}}, nil, model.EngineOther},
	}
	for i, c := range cases {
		app := &model.App{Name: "a", Env: c.env}
		d := Infer(app, c.values)
		if d == nil || d.Engine != c.want {
			t.Errorf("case %d: %+v", i, d)
		}
	}
}

func TestDeclaredDatabaseNotInferredTwice(t *testing.T) {
	app := &model.App{Name: "a", Databases: []model.Database{{Name: "db", Engine: model.EnginePostgres, Managed: true}},
		Env: []model.EnvVar{{Key: "DATABASE_URL", Value: "${db.DATABASE_URL}", Bindings: []string{"db.DATABASE_URL"}}}}
	if Infer(app, nil) != nil {
		t.Error("a declared database's variable was inferred as another database")
	}
	if k := SourceKeys(app, app.Databases[0]); k["url"] != "DATABASE_URL" {
		t.Errorf("%v", k)
	}
}

func TestSourceConn(t *testing.T) {
	c, err := SourceConn(model.EnginePostgres, map[string]string{"url": "DATABASE_URL"}, map[string]string{"DATABASE_URL": "postgresql://doadmin:s3cr%40t@db.example.com:25060/defaultdb?sslmode=require"})
	if err != nil || c.Password != "s3cr@t" || c.Port != "25060" || c.Params.Get("sslmode") != "require" || c.Redacted() != "postgres on db.example.com:25060/defaultdb" {
		t.Errorf("%+v %v", c, err)
	}
	keys := map[string]string{"host": "DB_HOST", "database": "DB_DATABASE", "user": "DB_USERNAME", "password": "DB_PASSWORD"}
	if _, err := SourceConn(model.EngineMySQL, keys, map[string]string{"DB_HOST": "h"}); err == nil {
		t.Error("missing values accepted")
	}
	c, err = SourceConn(model.EngineMySQL, keys, map[string]string{"DB_HOST": "h", "DB_DATABASE": "d", "DB_USERNAME": "u", "DB_PASSWORD": "p"})
	if err != nil || c.Port != "3306" {
		t.Errorf("%+v %v", c, err)
	}
}

func TestMove(t *testing.T) {
	app := laravel()
	Infer(app, map[string]string{"DB_HOST": "db-mysql-x"})
	app.Env[0].FromSource = true
	Move(app)
	d := app.Databases[0]
	if !d.Moved || d.Managed {
		t.Fatalf("%+v", d)
	}
	want := map[string]string{"DB_HOST": "${db.HOSTNAME}", "DB_PASSWORD": "${db.PASSWORD}", "DB_DATABASE": "${db.DATABASE}", "DB_USERNAME": "${db.USERNAME}", "DB_PORT": "${db.PORT}", "DB_CA_CERT": ""}
	for _, e := range app.Env {
		if w, ok := want[e.Key]; ok && (e.Value != w || e.Secret) {
			t.Errorf("%s = %q secret=%v, want %q", e.Key, e.Value, e.Secret, w)
		}
	}
	if len(app.SourceReadable) != 1 || app.SourceReadable[0] != "DB_HOST" {
		t.Errorf("source-readable keys lost: %v", app.SourceReadable)
	}
}
