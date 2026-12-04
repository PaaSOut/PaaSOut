package selfhosted

import (
	"bytes"
	"fmt"
	"github.com/paasout/paasout/internal/bindings"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/paasout/paasout/internal/secrets"
)

// DBInfo is a database's connection details on the platform (it holds a password: never log it).
type DBInfo struct {
	URL, Host, Port, User, Password, Database string
}

// ParseDBURL splits a connection URL into its parts.
func ParseDBURL(raw string) (DBInfo, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return DBInfo{}, fmt.Errorf("the platform returned a database URL PaaSOut can't read")
	}
	pw, _ := u.User.Password()
	return DBInfo{URL: raw, Host: u.Hostname(), Port: u.Port(), User: u.User.Username(), Password: pw,
		Database: strings.TrimPrefix(u.Path, "/")}, nil
}

// Field returns one connection detail by placeholder field name.
func (d DBInfo) Field(f string) (string, bool) {
	switch f {
	case "url":
		return bindings.LocalDBURL(d.URL), true
	case "host":
		return d.Host, true
	case "port":
		return d.Port, true
	case "user":
		return d.User, true
	case "password":
		return d.Password, true
	case "database":
		return d.Database, true
	}
	return "", false
}

// Values are what placeholders resolve to on one server.
type Values struct {
	IP        string
	Hostnames map[string]string // component -> hostname
	DBs       map[string]DBInfo // binding -> connection
	Commits   map[string]string // git URL + "#" + branch -> commit
	// DefaultHost names components that aren't applications (jobs), if a value refers to one.
	DefaultHost func(component string) string
}

var placeholderRe = regexp.MustCompile(`\$\{paasout:([a-z_]+)(?::([^}:]+))?(?::([a-z]+))?\}`)

// Resolve fills a value's placeholders for an application (whose commit ${paasout:commit} is).
func (v *Values) Resolve(s string, a *Application) (string, error) {
	var err error
	out := placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		p := placeholderRe.FindStringSubmatch(m)
		switch p[1] {
		case "ip":
			return v.IP
		case "preview_domain":
			return PreviewDomain(a.appName(), v.IP)
		case "preview_url":
			return "https://" + PreviewDomain(a.appName(), v.IP)
		case "commit":
			if a != nil && a.Git != nil {
				if c, ok := v.Commits[a.Git.URL+"#"+a.Git.Branch]; ok && c != "" {
					return c
				}
			}
			return "unknown"
		case "host":
			if h, ok := v.Hostnames[p[2]]; ok {
				return h
			}
			if v.DefaultHost != nil {
				return v.DefaultHost(p[2])
			}
			err = fmt.Errorf("no hostname for component %s", p[2])
		case "db":
			if d, ok := v.DBs[p[2]]; ok {
				if f, ok := d.Field(p[3]); ok {
					return f
				}
			}
			err = fmt.Errorf("no connection details for database %s", p[2])
		default:
			err = fmt.Errorf("unknown placeholder %s", m)
		}
		return m
	})
	return out, err
}

// The preview hostname is per app, not per component: every component shares the app's name.
func (a *Application) appName() string {
	if a == nil {
		return ""
	}
	return strings.TrimSuffix(a.Name, "-"+Slug(a.Component))
}

// PreviewDomain is the app's sslip.io hostname, usable before DNS points at the server.
func PreviewDomain(app, ip string) string { return app + "." + ip + ".sslip.io" }

// ResolvedEnv is an application's variables with every value filled in (secrets included).
type ResolvedEnv struct {
	Key, Value     string
	Build, Runtime bool
}

// ResolveEnv fills an application's variables from the placeholders and the deploy's secrets.
func (v *Values) ResolveEnv(a *Application, appEnv map[string]string) ([]ResolvedEnv, error) {
	var out []ResolvedEnv
	for _, e := range a.Env {
		r := ResolvedEnv{Key: e.Key, Build: e.Build, Runtime: e.Runtime}
		if e.Secret {
			val, ok := appEnv[e.Key]
			if !ok {
				return nil, fmt.Errorf("no value for %s (add it to the env file)", e.Key)
			}
			r.Value = val
		} else {
			val, err := v.Resolve(e.Value, a)
			if err != nil {
				return nil, fmt.Errorf("%s: %v", e.Key, err)
			}
			r.Value = val
		}
		out = append(out, r)
	}
	return out, nil
}

// DotEnv formats variables the way dotenv parsers (Dokploy's) read them back unchanged.
func DotEnv(vars []ResolvedEnv) (string, error) {
	var b strings.Builder
	for _, e := range vars {
		q, err := dotenvQuote(e.Value)
		if err != nil {
			return "", fmt.Errorf("%s: %v", e.Key, err)
		}
		b.WriteString(e.Key + "=" + q + "\n")
	}
	return b.String(), nil
}

func dotenvQuote(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	if !strings.ContainsAny(v, "\n\r#'\"`\\ \t") {
		return v, nil
	}
	for _, q := range []string{"'", `"`, "`"} {
		if !strings.Contains(v, q) && (q != `"` || !strings.Contains(v, `\n`)) {
			return q + v + q, nil
		}
	}
	return "", fmt.Errorf("the value mixes every kind of quote, which a dotenv file can't hold")
}

// Redactor scrubs secret values from a runtime's output and passes every value it learns to
// the caller's redactor too (Deployment.AddSecret), so they're scrubbed everywhere.
type Redactor struct {
	local *secrets.Redactor
	also  func(...string)
}

// Add registers values.
func (r *Redactor) Add(values ...string) {
	r.local.Add(values...)
	if r.also != nil {
		r.also(values...)
	}
}

// Redact scrubs s.
func (r *Redactor) Redact(s string) string { return r.local.Redact(s) }

// Redacting wraps w so known secret values never pass through. It works on whole lines, so a
// value split across two writes is still caught; Flush writes a final partial line.
func Redacting(w io.Writer, also func(...string), values ...string) (*RedactWriter, *Redactor) {
	r := &Redactor{local: &secrets.Redactor{}, also: also}
	r.Add(values...)
	return &RedactWriter{w: w, r: r}, r
}

// RedactWriter is a line-buffered, redacting writer.
type RedactWriter struct {
	mu  sync.Mutex
	w   io.Writer
	r   *Redactor
	buf []byte
}

func (rw *RedactWriter) Write(p []byte) (int, error) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.w == nil {
		return len(p), nil
	}
	rw.buf = append(rw.buf, p...)
	i := bytes.LastIndexByte(rw.buf, '\n')
	if i < 0 {
		return len(p), nil
	}
	if _, err := io.WriteString(rw.w, rw.r.Redact(string(rw.buf[:i+1]))); err != nil {
		return 0, err
	}
	rw.buf = append([]byte(nil), rw.buf[i+1:]...)
	return len(p), nil
}

// Flush writes what's left of a final line without a newline.
func (rw *RedactWriter) Flush() {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.w != nil && len(rw.buf) > 0 {
		_, _ = io.WriteString(rw.w, rw.r.Redact(string(rw.buf))+"\n")
	}
	rw.buf = nil
}
