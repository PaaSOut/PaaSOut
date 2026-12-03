// Package dbenv finds the databases an app reaches through its own environment variables
// (DATABASE_URL, or DB_HOST/DB_DATABASE/... in Laravel style), works out their engine, and
// rewires an app to a database recreated on the server (--databases move). It reads secret
// values only to tell an engine or a host apart, and never returns them in anything shown.
package dbenv

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// URL-style keys, in order of preference, with the engine their name implies ("" = from the URL).
var urlKeys = []struct {
	key    string
	engine model.Engine
}{
	{"DATABASE_URL", ""}, {"POSTGRES_URL", model.EnginePostgres}, {"POSTGRESQL_URL", model.EnginePostgres},
	{"PG_URL", model.EnginePostgres}, {"MYSQL_URL", model.EngineMySQL}, {"DB_URL", ""},
}

// Discrete (Laravel/Rails-style) keys.
var discrete = map[string]string{"host": "DB_HOST", "port": "DB_PORT", "database": "DB_DATABASE", "user": "DB_USERNAME", "password": "DB_PASSWORD"}

// TLSKeys point at a managed database's CA certificate or TLS settings; they're cleared when the
// database moves onto the server (where it needs no TLS).
var TLSKeys = []string{"DB_CA_CERT", "MYSQL_ATTR_SSL_CA", "DB_SSLMODE", "PGSSLMODE", "DATABASE_CA_CERT", "DB_SSL_CA"}

// Infer adds a Database (Managed, Inferred) for a connection the app makes through its own env
// vars, unless a declared database already covers those keys. values are the env file's values
// (used only to tell the engine and the source host). It returns the database added, if any.
func Infer(app *model.App, values map[string]string) *model.Database {
	covered := map[string]bool{}
	for _, d := range app.Databases {
		for _, k := range d.EnvKeys {
			covered[k] = true
		}
	}
	for _, e := range app.AllEnv() {
		for _, b := range e.Bindings {
			if obj, _, ok := strings.Cut(b, "."); ok && isDB(app, obj) {
				covered[e.Key] = true
			}
		}
	}
	keys := map[string]string{}
	for _, u := range urlKeys {
		if app.HasEnv(u.key) && !covered[u.key] {
			keys["url"] = u.key
			break
		}
	}
	if keys["url"] == "" && app.HasEnv("DB_HOST") && !covered["DB_HOST"] {
		for f, k := range discrete {
			if _, inFile := values[k]; app.HasEnv(k) || inFile {
				keys[f] = k
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	d := model.Database{Name: "db", Engine: Engine(app, keys, values), Managed: true, Inferred: true, EnvKeys: keys}
	for isDB(app, d.Name) || app.Component(d.Name) != nil {
		d.Name += "x"
	}
	app.Databases = append(app.Databases, d)
	return &app.Databases[len(app.Databases)-1]
}

func isDB(app *model.App, name string) bool {
	for _, d := range app.Databases {
		if d.Name == name {
			return true
		}
	}
	return false
}

// Engine guesses an inferred database's engine: the URL's scheme, DB_CONNECTION, the key's name,
// the host's name, then the port. EngineOther when it can't tell.
func Engine(app *model.App, keys map[string]string, values map[string]string) model.Engine {
	val := func(k string) string {
		if v, ok := values[k]; ok {
			return v
		}
		for _, e := range app.AllEnv() {
			if e.Key == k && !e.Secret {
				return e.Value
			}
		}
		return ""
	}
	if k := keys["url"]; k != "" {
		for _, u := range urlKeys {
			if u.key == k && u.engine != "" {
				return u.engine
			}
		}
		if e := schemeEngine(val(k)); e != "" {
			return e
		}
	}
	switch c := strings.ToLower(val("DB_CONNECTION")); {
	case strings.HasPrefix(c, "mysql") || c == "mariadb":
		return model.EngineMySQL
	case c == "pgsql" || strings.HasPrefix(c, "postgres"):
		return model.EnginePostgres
	}
	host := strings.ToLower(val(keys["host"]))
	switch {
	case strings.Contains(host, "mysql"):
		return model.EngineMySQL
	case strings.Contains(host, "postgres") || strings.Contains(host, "pg-"):
		return model.EnginePostgres
	}
	switch val(keys["port"]) {
	case "3306":
		return model.EngineMySQL
	case "5432":
		return model.EnginePostgres
	}
	return model.EngineOther
}

func schemeEngine(raw string) model.Engine {
	scheme, _, ok := strings.Cut(raw, "://")
	if !ok {
		return ""
	}
	switch strings.ToLower(scheme) {
	case "postgres", "postgresql":
		return model.EnginePostgres
	case "mysql", "mysql2", "mariadb":
		return model.EngineMySQL
	}
	return ""
}

// SourceKeys returns the env keys that carry a database's old connection: its EnvKeys, or, for a
// declared database, the app's variables bound to it (${db.DATABASE_URL}, ${db.HOSTNAME}, ...).
func SourceKeys(app *model.App, d model.Database) map[string]string {
	if len(d.EnvKeys) > 0 {
		return d.EnvKeys
	}
	fields := map[string]string{"DATABASE_URL": "url", "REDIS_URL": "url", "HOSTNAME": "host", "PORT": "port", "DATABASE": "database", "USERNAME": "user", "PASSWORD": "password"}
	out := map[string]string{}
	for _, e := range app.AllEnv() {
		for _, b := range e.Bindings {
			obj, field, _ := strings.Cut(b, ".")
			if f, ok := fields[field]; ok && obj == d.Name && e.Value == "${"+b+"}" {
				out[f] = e.Key
			}
		}
	}
	return out
}

// Conn is a source database connection (secret: never shown).
type Conn struct {
	Engine                               model.Engine
	Host, Port, User, Password, Database string
	Params                               url.Values // e.g. sslmode=require
}

// Redacted describes the connection without credentials, for plans and logs.
func (c Conn) Redacted() string {
	return fmt.Sprintf("%s on %s:%s/%s", c.Engine, c.Host, c.Port, c.Database)
}

// SourceConn builds the old connection of a database from env values.
func SourceConn(engine model.Engine, keys map[string]string, values map[string]string) (Conn, error) {
	c := Conn{Engine: engine, Params: url.Values{}}
	if k := keys["url"]; k != "" {
		raw, ok := values[k]
		if !ok || raw == "" {
			return c, fmt.Errorf("%s has no value in the env file (the old database's connection)", k)
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return c, fmt.Errorf("%s isn't a database URL", k)
		}
		if e := schemeEngine(raw); e != "" {
			c.Engine = e
		}
		c.Host, c.Port, c.User = u.Hostname(), u.Port(), u.User.Username()
		c.Password, _ = u.User.Password()
		c.Database = strings.TrimPrefix(u.Path, "/")
		c.Params = u.Query()
	} else {
		var missing []string
		get := func(f string) string {
			k := keys[f]
			v, ok := values[k]
			if k != "" && !ok && f != "port" { // a missing port means the engine's default
				missing = append(missing, k)
			}
			return v
		}
		c.Host, c.Port, c.Database, c.User, c.Password = get("host"), get("port"), get("database"), get("user"), get("password")
		if len(missing) > 0 {
			sort.Strings(missing)
			return c, fmt.Errorf("the env file lacks %s (the old database's connection)", strings.Join(missing, ", "))
		}
	}
	if c.Port == "" {
		c.Port = map[model.Engine]string{model.EnginePostgres: "5432", model.EngineMySQL: "3306"}[c.Engine]
	}
	if c.Host == "" || c.Database == "" {
		return c, fmt.Errorf("the old database's connection has no host or database name")
	}
	return c, nil
}

// Copyable reports whether PaaSOut can copy an engine's data.
func Copyable(e model.Engine) bool { return e == model.EnginePostgres || e == model.EngineMySQL }

// Move rewires the app to databases recreated on the server: every managed database of an engine
// PaaSOut can run becomes Moved and unmanaged (except those the user keeps), and variables that carried its old connection now
// point at the new one (bindings), so runtimes fill them in. It returns notes for the plan.
func Move(app *model.App) []string {
	// Kept alongside keys the source recorded itself (variables it bound but can still read).
	for _, e := range app.AllEnv() {
		if e.FromSource && !slices.Contains(app.SourceReadable, e.Key) {
			app.SourceReadable = append(app.SourceReadable, e.Key)
		}
	}
	var notes []string
	for i := range app.Databases {
		d := &app.Databases[i]
		if !d.Managed || d.Kept {
			continue
		}
		switch d.Engine {
		case model.EnginePostgres, model.EngineMySQL, model.EngineRedis, model.EngineValkey:
		default:
			continue
		}
		keys := SourceKeys(app, *d)
		d.EnvKeys, d.Managed, d.Moved = keys, false, true
		bind := map[string]string{"url": "DATABASE_URL", "host": "HOSTNAME", "port": "PORT", "database": "DATABASE", "user": "USERNAME", "password": "PASSWORD"}
		if d.Engine == model.EngineRedis || d.Engine == model.EngineValkey {
			bind["url"] = "REDIS_URL"
		}
		if keys["url"] == "" && len(keys) > 0 {
			// Discrete style: set every field, so the app never falls back to a framework
			// default (e.g. a database called "laravel") for one it didn't set before.
			for f, k := range discrete {
				if keys[f] == "" {
					keys[f] = k
				}
			}
		}
		// In a fixed order: generated files (and so plan ids) must be the same every time.
		for _, f := range []string{"url", "host", "port", "database", "user", "password"} {
			if k, ok := keys[f]; ok {
				setEnv(app, k, "${"+d.Name+"."+bind[f]+"}")
			}
		}
		for _, k := range TLSKeys {
			if app.HasEnv(k) {
				setEnv(app, k, "")
			}
		}
		notes = append(notes, d.Name)
	}
	return notes
}

// setEnv sets a plain (non-secret) value wherever the key is defined.
func setEnv(app *model.App, key, value string) {
	fix := func(e *model.EnvVar) {
		e.Value, e.Secret, e.FromSource = value, false, false
		e.Bindings = nil
		if strings.HasPrefix(value, "${") {
			e.Bindings = []string{strings.TrimSuffix(strings.TrimPrefix(value, "${"), "}")}
		}
	}
	for i := range app.Env {
		if app.Env[i].Key == key {
			fix(&app.Env[i])
		}
	}
	found := false
	for i := range app.Env {
		found = found || app.Env[i].Key == key
	}
	for c := range app.Components {
		for i := range app.Components[c].Env {
			if app.Components[c].Env[i].Key == key {
				fix(&app.Components[c].Env[i])
				found = true
			}
		}
	}
	if !found && value != "" {
		e := model.EnvVar{Key: key}
		fix(&e)
		app.Env = append(app.Env, e)
	}
}
