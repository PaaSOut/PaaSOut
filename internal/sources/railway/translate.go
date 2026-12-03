package railway

import (
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/imageref"
)

// Kind is this source's Origin.Kind (API and config file alike).
const Kind = "railway"

// Snapshot is everything read from the API for one environment. It holds variable values in
// memory only while translating; Translate never copies them into the model.
type Snapshot struct {
	Project     Project
	Environment Named
	Services    []ServiceData
	// VolumesUnknown is set when the volumes couldn't be read.
	VolumesUnknown bool
}

// ServiceData is one service in the environment.
type ServiceData struct {
	ID        string
	Name      string
	Instance  *Instance
	Variables map[string]string // unrendered: references kept as ${{...}}
	Domains   *Domains
	Branch    string
	Mounts    []string
}

// dbImages maps an image's exact base name to an engine (Railway's templates use
// ghcr.io/railwayapp-templates/postgres-ssl, and the official redis, mysql and mongo images).
// Exact, so tools named after a database (postgrest, mongo-express, redis-commander,
// redisinsight, mysql-router, postgres-backup, ...) stay app services.
var dbImages = map[string]model.Engine{
	"postgres": model.EnginePostgres, "postgres-ssl": model.EnginePostgres, "postgis": model.EnginePostgres,
	"timescaledb": model.EnginePostgres, "mysql": model.EngineMySQL, "mariadb": model.EngineMySQL,
	"redis": model.EngineRedis, "valkey": model.EngineValkey, "mongo": model.EngineMongo,
}

// dbFields maps the variables Railway's database templates expose to binding fields.
var dbFields = map[string]string{
	"DATABASE_URL": "DATABASE_URL", "MYSQL_URL": "DATABASE_URL", "MONGO_URL": "DATABASE_URL", "REDIS_URL": "REDIS_URL",
	"PGHOST": "HOSTNAME", "MYSQLHOST": "HOSTNAME", "REDISHOST": "HOSTNAME", "MONGOHOST": "HOSTNAME", "RAILWAY_PRIVATE_DOMAIN": "HOSTNAME",
	"PGPORT": "PORT", "MYSQLPORT": "PORT", "REDISPORT": "PORT", "MONGOPORT": "PORT",
	"PGUSER": "USERNAME", "MYSQLUSER": "USERNAME", "REDISUSER": "USERNAME", "MONGOUSER": "USERNAME", "POSTGRES_USER": "USERNAME",
	"PGPASSWORD": "PASSWORD", "MYSQLPASSWORD": "PASSWORD", "REDISPASSWORD": "PASSWORD", "MONGOPASSWORD": "PASSWORD", "POSTGRES_PASSWORD": "PASSWORD",
	"PGDATABASE": "DATABASE", "MYSQLDATABASE": "DATABASE", "POSTGRES_DB": "DATABASE", "MYSQL_DATABASE": "DATABASE",
}

var nameRe = regexp.MustCompile(`[^a-z0-9]+`)

// bindName turns a Railway service name ("Postgres", "My API") into a component or database
// name usable in ${name.FIELD} bindings and hostnames.
func bindName(s string) string {
	return strings.Trim(nameRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

var refRe = regexp.MustCompile(`\$\{\{\s*([A-Za-z0-9_.\- ]+?)\s*\}\}`)

type translator struct {
	snap   *Snapshot
	app    *model.App
	dbs    map[string]*model.Database // by Railway service name
	comps  map[string]string          // Railway service name -> component name
	ports  map[string]int             // Railway service name -> HTTP port
	hashes map[string]map[[32]byte]bool
	// siteOwner is the Railway service that serves ${APP_DOMAIN} on the target; custom holds
	// every other public service's custom domains.
	siteOwner string
	custom    map[string][]string
}

// Translate maps a snapshot to the canonical model. Every variable is a secret the source can
// read again at apply time (FromSource), except reference variables that map onto PaaSOut
// bindings: those become plain values the runtime fills in on the server.
func Translate(snap *Snapshot, ref string) *model.App {
	t := &translator{snap: snap, dbs: map[string]*model.Database{}, comps: map[string]string{}, ports: map[string]int{}, hashes: map[string]map[[32]byte]bool{}}
	t.app = &model.App{
		Name:   bindName(snap.Project.Name),
		Source: model.Origin{Kind: Kind, Ref: ref, ID: snap.Project.ID},
		Extra:  map[string]string{"railway_environment": snap.Environment.Name, "railway_environment_id": snap.Environment.ID},
	}
	if t.app.Name == "" {
		t.app.Name = snap.Project.ID
	}
	// Databases first: references to them become bindings.
	var apps []ServiceData
	for _, s := range snap.Services {
		if d := t.database(s); d != nil {
			t.dbs[s.Name] = d
			continue
		}
		apps = append(apps, s)
		t.comps[s.Name] = bindName(s.Name)
		t.ports[s.Name] = httpPort(s)
	}
	for _, d := range t.dbs {
		t.app.Databases = append(t.app.Databases, *d)
	}
	sort.Slice(t.app.Databases, func(i, j int) bool { return t.app.Databases[i].Name < t.app.Databases[j].Name })

	// Public services (with a domain) first: with no routes, the first one serves the site.
	sort.SliceStable(apps, func(i, j int) bool { return public(apps[i]) && !public(apps[j]) })
	publicCount := 0
	firstPublic, primaryOwner := "", ""
	t.custom = map[string][]string{}
	for _, s := range apps {
		if public(s) && s.Instance.CronSchedule == "" {
			publicCount++
			t.custom[s.Name] = s.Domains.Custom
			if firstPublic == "" {
				firstPublic = s.Name
			}
			if primaryOwner == "" && len(s.Domains.Custom) > 0 {
				primaryOwner = s.Name // its first custom domain becomes the primary domain
			}
		}
	}
	// With one public service (or none with a custom domain) there are no routes and the first
	// serves every host; otherwise the primary domain's service serves APP_DOMAIN.
	t.siteOwner = firstPublic
	if publicCount > 1 && primaryOwner != "" {
		t.siteOwner = primaryOwner
	}
	var ids []string
	for _, s := range apps {
		comps := t.components(s, publicCount)
		t.app.Components = append(t.app.Components, comps...)
		ids = append(ids, bindName(s.Name)+"="+s.ID)
	}
	t.app.Extra["railway_service_ids"] = strings.Join(ids, ",")
	if snap.VolumesUnknown {
		t.app.Extra["railway_volumes_unknown"] = "set"
	}
	for k, set := range t.hashes {
		if len(set) > 1 {
			addExtra(t.app, "railway_conflicting_keys", k)
		}
	}
	sort.Strings(t.app.Unmapped)
	return t.app
}

func public(s ServiceData) bool {
	return s.Domains != nil && (len(s.Domains.Custom) > 0 || len(s.Domains.Railway) > 0)
}

func (t *translator) database(s ServiceData) *model.Database {
	if s.Instance == nil || s.Instance.Source == nil || s.Instance.Source.Image == "" {
		return nil
	}
	img := imageref.Parse(s.Instance.Source.Image)
	engine, ok := dbImages[strings.ToLower(imageref.Base(img.Repository))]
	if !ok {
		return nil
	}
	db := &model.Database{Name: bindName(s.Name), Engine: engine, Managed: true, ClusterName: s.Name}
	if m := regexp.MustCompile(`^\d+(\.\d+)?`).FindString(img.Tag); m != "" {
		db.Version = m
	}
	// Names only: the database and user names aren't secrets (the password is).
	for _, k := range []string{"POSTGRES_DB", "MYSQL_DATABASE", "PGDATABASE", "MYSQLDATABASE"} {
		if v := s.Variables[k]; v != "" && !strings.Contains(v, "${{") && db.DBName == "" {
			db.DBName = v
		}
	}
	for _, k := range []string{"POSTGRES_USER", "PGUSER", "MYSQLUSER"} {
		if v := s.Variables[k]; v != "" && !strings.Contains(v, "${{") && db.DBUser == "" {
			db.DBUser = v
		}
	}
	return db
}

// httpPort is the port a service listens on: its PORT variable, the domain's target port, or
// 8080 (the runtime sets PORT to it, and Railway apps listen on $PORT).
func httpPort(s ServiceData) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s.Variables["PORT"])); err == nil && n > 0 {
		return n
	}
	if s.Domains != nil && s.Domains.Port > 0 {
		return s.Domains.Port
	}
	return 8080
}

func (t *translator) components(s ServiceData, publicCount int) []model.Component {
	in := s.Instance
	name := bindName(s.Name)
	c := model.Component{Name: name, Kind: model.KindWorker, Command: strings.TrimSpace(in.StartCommand), Instances: max(in.NumReplicas, 1)}
	if in.Region != "" && t.app.Region == "" {
		t.app.Region = in.Region
	}
	switch {
	case in.Source != nil && in.Source.Repo != "":
		repo := strings.TrimSuffix(in.Source.Repo, ".git")
		branch := s.Branch
		if branch == "" {
			branch = "main"
		}
		c.Build.Git = &model.GitSource{Provider: "github", Repo: repo, URL: "https://github.com/" + repo + ".git", Branch: branch, DeployOnPush: s.Branch != ""}
		c.Build.SourceDir = strings.Trim(in.RootDirectory, "/")
		c.Build.Command = strings.TrimSpace(in.BuildCommand)
		switch strings.ToUpper(in.Builder) {
		case "DOCKERFILE":
			df := s.Variables["RAILWAY_DOCKERFILE_PATH"]
			if df == "" || strings.Contains(df, "${{") {
				df = "Dockerfile"
			}
			c.Build.Dockerfile = path.Join(c.Build.SourceDir, df)
		default:
			b := strings.ToUpper(in.Builder)
			if b == "" {
				b = "RAILPACK" // Railway's default builder
			}
			addExtra(t.app, "railway_builder", b)
		}
	case in.Source != nil && in.Source.Image != "":
		img := imageref.Parse(in.Source.Image)
		c.Build.Image = &img
	default:
		// A service deployed from the CLI (railway up) has no source to rebuild from.
		addExtra(t.app, "railway_no_source", name)
		c.Build.Image = &model.ImageRef{Repository: "railway-" + name, Tag: "unknown"}
	}
	if public(s) && in.CronSchedule == "" {
		c.Kind, c.HTTPPort = model.KindService, t.ports[s.Name]
		if in.HealthcheckPath != "" {
			c.HealthCheck = &model.HealthCheck{Path: in.HealthcheckPath}
		}
		if s.Domains != nil {
			for _, d := range s.Domains.Custom {
				t.addDomain(d)
				if publicCount > 1 {
					c.Routes = append(c.Routes, model.Route{Path: "/", Domain: d, PreservePathPrefix: true})
				}
			}
			if publicCount > 1 && len(s.Domains.Custom) == 0 {
				addExtra(t.app, "railway_unrouted", name)
			}
		}
	}
	if in.CronSchedule != "" {
		c.Kind, c.Trigger, c.Schedule, c.Instances = model.KindJob, model.TriggerSchedule, in.CronSchedule, 0
	}
	if in.SleepApplication {
		addExtra(t.app, "app_sleeping", name)
	}
	for _, m := range s.Mounts {
		addExtra(t.app, "volumes", name+":"+m)
	}
	c.Env = t.env(s)
	out := []model.Component{c}
	if cmd := preDeploy(in.PreDeployCommand); cmd != "" {
		out = append(out, model.Component{Name: name + "-pre-deploy", Kind: model.KindJob, Trigger: model.TriggerPreDeploy,
			Build: c.Build, Command: cmd, Env: c.Env})
	}
	return out
}

func preDeploy(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, p := range x {
			if s, ok := p.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		return strings.Join(parts, " && ")
	}
	return ""
}

func (t *translator) addDomain(d string) {
	for _, x := range t.app.Domains {
		if x.Name == d {
			return
		}
	}
	t.app.Domains = append(t.app.Domains, model.Domain{Name: d, Primary: len(t.app.Domains) == 0, Wildcard: strings.HasPrefix(d, "*.")})
}

// env translates a service's variables. Values are compared (hashed) to spot keys that differ
// between services, and checked for Railway-only hostnames, but never kept.
func (t *translator) env(s ServiceData) []model.EnvVar {
	var out []model.EnvVar
	for _, k := range sortedKeys(s.Variables) {
		v := s.Variables[k]
		if strings.HasPrefix(k, "RAILWAY_") {
			continue // Railway's own settings (RAILWAY_DOCKERFILE_PATH, ...), read above
		}
		if bound, ok := t.bind(s, v); ok {
			e := model.EnvVar{Key: k, Value: bound, Bindings: bindingsIn(bound), Scope: model.ScopeBoth}
			out = append(out, e)
			// Railway can still read the old value: --databases move rewrites a variable bound
			// to a database, and the data copy then needs its old connection.
			if t.bindsDatabase(e) && !slices.Contains(t.app.SourceReadable, k) {
				t.app.SourceReadable = append(t.app.SourceReadable, k)
			}
			continue
		}
		if strings.Contains(v, ".railway.internal") {
			addExtra(t.app, "railway_internal_hosts", k)
		}
		for _, m := range refRe.FindAllStringSubmatch(v, -1) {
			if strings.Contains(m[1], "RAILWAY_") {
				addExtra(t.app, "railway_platform_refs", k)
			}
			if strings.HasSuffix(m[1], "RAILWAY_PRIVATE_DOMAIN") {
				addExtra(t.app, "railway_internal_hosts", k)
			}
		}
		if t.hashes[k] == nil {
			t.hashes[k] = map[[32]byte]bool{}
		}
		t.hashes[k][sha256.Sum256([]byte(v))] = true
		// Railway makes service variables available to builds and at run time.
		out = append(out, model.EnvVar{Key: k, Secret: true, FromSource: true, Scope: model.ScopeBoth})
	}
	return out
}

// bind rewrites a value made only of references PaaSOut can resolve on the server, e.g.
// ${{Postgres.DATABASE_URL}} -> ${postgres.DATABASE_URL}. ok=false when the value has no
// references, one that can't be mapped, or a literal credential around them (it's then a secret
// read from Railway at apply time, never a plain value).
func (t *translator) bind(s ServiceData, v string) (string, bool) {
	if !strings.Contains(v, "${{") || literalCredential(v) {
		return "", false
	}
	ok := true
	out := refRe.ReplaceAllStringFunc(v, func(m string) string {
		inner := strings.TrimSpace(refRe.FindStringSubmatch(m)[1])
		obj, field, dotted := strings.Cut(inner, ".")
		if !dotted { // ${{VAR}}: this service's own variable
			obj, field = s.Name, inner
		}
		switch {
		case field == "RAILWAY_GIT_COMMIT_SHA":
			return "${_self.COMMIT_HASH}"
		case field == "RAILWAY_PUBLIC_DOMAIN" && obj == t.siteOwner && obj != "":
			return "${APP_DOMAIN}"
		case field == "RAILWAY_PUBLIC_DOMAIN" && len(t.custom[obj]) > 0:
			return t.custom[obj][0] // another public service answers on its own domain
		case t.dbs[obj] != nil:
			if f, known := dbFields[field]; known {
				return "${" + t.dbs[obj].Name + "." + f + "}"
			}
		case t.comps[obj] != "":
			switch field {
			case "RAILWAY_PRIVATE_DOMAIN":
				return "${" + t.comps[obj] + ".PRIVATE_DOMAIN}"
			case "PORT":
				return strconv.Itoa(t.ports[obj])
			}
		}
		ok = false
		return m
	})
	if !ok {
		return "", false
	}
	return out, true
}

func (t *translator) bindsDatabase(e model.EnvVar) bool {
	for _, b := range e.Bindings {
		obj, _, _ := strings.Cut(b, ".")
		for _, d := range t.dbs {
			if d.Name == obj {
				return true
			}
		}
	}
	return false
}

var (
	// userinfoRe finds user:password@ (the password group may hold references).
	userinfoRe = regexp.MustCompile(`([^\s/@:]*):([^\s/@]*)@`)
	// credParamRe finds a credential in a query string.
	credParamRe = regexp.MustCompile(`(?i)[?&;](?:password|passwd|pass|pwd|secret|token|access_token|auth|key|api_key|apikey)=([^&;#\s]*)`)
)

// literalCredential reports whether the text outside a value's references carries a credential:
// a password in a URL's userinfo or a credential query parameter that isn't itself a reference.
func literalCredential(v string) bool {
	const ref = "\x00"
	masked := refRe.ReplaceAllString(v, ref)
	for _, re := range []*regexp.Regexp{userinfoRe, credParamRe} {
		for _, m := range re.FindAllStringSubmatch(masked, -1) {
			if strings.ReplaceAll(m[len(m)-1], ref, "") != "" {
				return true
			}
		}
	}
	return false
}

var bindRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]+)\}`)

func bindingsIn(v string) []string {
	var out []string
	for _, m := range bindRe.FindAllStringSubmatch(v, -1) {
		out = append(out, m[1])
	}
	return out
}

func addExtra(app *model.App, key, v string) {
	if old := app.Extra[key]; old != "" {
		for _, x := range strings.Split(old, ",") {
			if x == v {
				return
			}
		}
		v = old + "," + v
	}
	app.Extra[key] = v
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// envName picks the environment from a ref's /<environment> part: a name or id, else
// "production", else the first.
func envName(envs []Named, want string) (Named, error) {
	for _, e := range envs {
		if want != "" && (e.Name == want || e.ID == want) {
			return e, nil
		}
	}
	if want != "" {
		var names []string
		for _, e := range envs {
			names = append(names, e.Name)
		}
		return Named{}, fmt.Errorf("no environment %q in this project (it has: %s)", want, strings.Join(names, ", "))
	}
	for _, e := range envs {
		if e.Name == "production" {
			return e, nil
		}
	}
	if len(envs) == 0 {
		return Named{}, fmt.Errorf("the project has no environments")
	}
	return envs[0], nil
}
