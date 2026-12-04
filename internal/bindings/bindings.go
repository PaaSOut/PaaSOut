// Package bindings resolves a PaaS's bindable variables (${_self.COMMIT_HASH},
// ${db.DATABASE_URL}, ${api.PRIVATE_URL}, ...) to what they mean on the target server.
// Runtimes use it to fill values; gotcha rules use it to say which ones can't be filled.
package bindings

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/paasout/paasout/internal/model"
)

// Context is what the target knows when resolving.
type Context struct {
	App *model.App
	// AppURL is the app's public base URL on the target (primary domain, or a preview URL).
	AppURL string
	// AppDomain is AppURL's hostname (set separately: AppURL may be a placeholder).
	AppDomain string
	// Hostname returns the private hostname of a component on the target network.
	Hostname func(component string) string
	// Database returns connection facts for a database binding name, ok=false if the target
	// doesn't provide that database (e.g. a managed cluster that stays attached: its values
	// must come from the user's env file).
	Database func(name string) (DB, bool)
}

// DB is a database's connection facts on the target.
type DB struct {
	URL, Host, Port, User, Password, Database string
}

// LocalDBURL is the URL an app gets for a database PaaSOut runs on the server. Such a database
// speaks no TLS (it's on the server's private Docker network), and some drivers refuse a plain
// connection unless told: Go's lib/pq defaults to sslmode=require. So a Postgres URL without an
// sslmode gets sslmode=disable; every other URL, and one that already names an sslmode, is
// returned as it is. Never apply it to a database kept where it was (--keep): that one is the
// platform's, with TLS.
func LocalDBURL(u string) string {
	if !(strings.HasPrefix(u, "postgres://") || strings.HasPrefix(u, "postgresql://")) || strings.Contains(u, "sslmode=") {
		return u
	}
	if strings.Contains(u, "?") {
		return u + "&sslmode=disable"
	}
	return u + "?sslmode=disable"
}

// Special values that a runtime substitutes at deploy time.
const (
	CommitHash = "${PAASOUT_COMMIT}"
)

var re = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)

// Expand replaces every binding in v that can be resolved, and returns the ones that can't.
func Expand(ctx Context, v string) (string, []string) {
	var missing []string
	out := re.ReplaceAllStringFunc(v, func(m string) string {
		name := m[2 : len(m)-1]
		if val, ok := Resolve(ctx, name); ok {
			return val
		}
		missing = append(missing, name)
		return m
	})
	return out, missing
}

// Resolve resolves one binding name (without ${}).
func Resolve(ctx Context, name string) (string, bool) {
	switch name {
	case "_self.COMMIT_HASH":
		return CommitHash, true
	case "APP_URL":
		return ctx.AppURL, ctx.AppURL != ""
	case "APP_DOMAIN":
		d := ctx.AppDomain
		if d == "" {
			d = strings.TrimPrefix(strings.TrimPrefix(ctx.AppURL, "https://"), "http://")
		}
		return d, d != ""
	}
	obj, field, ok := strings.Cut(name, ".")
	if !ok {
		return "", false
	}
	if c := ctx.App.Component(obj); c != nil && ctx.Hostname != nil {
		host := ctx.Hostname(c.Name)
		port := c.HTTPPort
		switch field {
		case "PRIVATE_DOMAIN":
			return host, true
		case "PRIVATE_URL":
			if port == 0 {
				return "http://" + host, true
			}
			return "http://" + host + ":" + strconv.Itoa(port), true
		case "PUBLIC_URL":
			return publicURL(ctx, c)
		case "COMMIT_HASH":
			return CommitHash, true
		}
		return "", false
	}
	if ctx.Database == nil {
		return "", false
	}
	for _, d := range ctx.App.Databases {
		if d.Name != obj {
			continue
		}
		db, ok := ctx.Database(obj)
		if !ok {
			return "", false
		}
		switch field {
		case "DATABASE_URL", "REDIS_URL":
			return LocalDBURL(db.URL), true
		case "HOSTNAME":
			return db.Host, true
		case "PORT":
			return db.Port, true
		case "USERNAME":
			return db.User, true
		case "PASSWORD":
			return db.Password, true
		case "DATABASE":
			return db.Database, true
		case "CA_CERT":
			return "", true // a database on the same server needs no CA cert
		}
	}
	return "", false
}

// publicURL is where a component answers, as App Platform's ${<component>.PUBLIC_URL}: its first
// route's domain (or the app's URL) plus the route's path.
func publicURL(ctx Context, c *model.Component) (string, bool) {
	if len(c.Routes) == 0 {
		return ctx.AppURL, ctx.AppURL != ""
	}
	r := c.Routes[0]
	p := strings.TrimSuffix(r.Path, "/")
	if r.Domain != "" {
		scheme := "https://"
		if strings.HasPrefix(ctx.AppURL, "http://") {
			scheme = "http://"
		}
		return scheme + r.Domain + p, true
	}
	return strings.TrimSuffix(ctx.AppURL, "/") + p, ctx.AppURL != ""
}

// Known reports whether the name is a binding this package understands at all.
func Known(app *model.App, name string) bool {
	switch name {
	case "_self.COMMIT_HASH", "APP_URL", "APP_DOMAIN":
		return true
	}
	obj, _, ok := strings.Cut(name, ".")
	if !ok {
		return false
	}
	if app.Component(obj) != nil {
		return true
	}
	for _, d := range app.Databases {
		if d.Name == obj {
			return true
		}
	}
	return false
}

// FromManagedDB reports whether the name binds to a managed database that stays attached: its
// value can't be computed on the server and must come from the env file.
func FromManagedDB(app *model.App, name string) bool {
	obj, _, ok := strings.Cut(name, ".")
	if !ok {
		return false
	}
	for _, d := range app.Databases {
		if d.Name == obj && d.Managed {
			return true
		}
	}
	return false
}
