package dokploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
)

// Timeouts (tests shorten them).
var (
	readyTimeout  = 5 * time.Minute
	deployTimeout = 45 * time.Minute
	// sessionJar holds the session cookie while PaaSOut creates the API key (removed after).
	sessionJar = Dir + "/.session"
)

type deployer struct {
	d     *runtimes.Deployment
	spec  *selfhosted.Spec
	api   *selfhosted.API
	out   io.Writer
	red   *selfhosted.Redactor
	vals  *selfhosted.Values
	envID string
	env   environment
	apps  map[string]*app // by application name
}

type app struct {
	ID, AppName string
}

func fail(format string, a ...any) error {
	return commands.Errorf("DOKPLOY", commands.ExitRemote, "", format, a...)
}

func failHint(hint, format string, a ...any) error {
	return commands.Errorf("DOKPLOY", commands.ExitRemote, hint, format, a...)
}

func (dp *deployer) progress(step, format string, a ...any) {
	if dp.d.Progress != nil {
		dp.d.Progress(step, fmt.Sprintf(format, a...))
	}
}

const keyHint = "Create one in Dokploy (Settings > Profile > API keys), put DOKPLOY_API_KEY=<key> in the env file, then plan and apply again."

// Deploy installs Dokploy if needed, then creates or updates the app's project, databases,
// applications, domains and schedules through the API, deploys every application and waits.
func (Runtime) Deploy(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	srv := d.Server

	installed, err := selfhosted.Capture(ctx, srv, "[ -d /etc/dokploy ] && echo PAASOUT_INSTALLED=1; true\n")
	if err != nil {
		return err
	}
	if selfhosted.Field(installed, "PAASOUT_INSTALLED") != "1" {
		dp.progress("install-dokploy", "installing Dokploy (this takes several minutes)")
		script := "set -eo pipefail\ncommand -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl; } </dev/null\n" +
			"curl -sSL " + selfhosted.Shq(InstallURL) + " -o /tmp/paasout-dokploy-install.sh\nsh /tmp/paasout-dokploy-install.sh </dev/null 2>&1\nrm -f /tmp/paasout-dokploy-install.sh\n[ -d /etc/dokploy ]\n"
		if err := srv.Run(ctx, script, dp.out); err != nil {
			return failHint("read the installer's output above (Dokploy needs ports 80, 443 and 3000 free); run `paasout apply` again once fixed", "installing Dokploy failed: %v", err)
		}
	}
	if err := dp.connect(ctx, true); err != nil {
		return err
	}
	ip := d.Address
	if ip == "" {
		ip = selfhosted.PublicIP(ctx, srv)
	}
	dp.vals = &selfhosted.Values{IP: ip, Hostnames: map[string]string{}, DBs: map[string]selfhosted.DBInfo{}}
	if err := dp.databases(ctx); err != nil {
		return err
	}
	dp.vals.Commits = selfhosted.GitHeads(ctx, srv, dp.spec.Applications, d.Settings["PAASOUT_GIT_TOKEN"])
	if err := dp.applications(ctx); err != nil {
		return err
	}
	dp.vals.DefaultHost = func(c string) string { return dp.spec.App + "-" + selfhosted.Slug(c) }
	for _, a := range dp.spec.Applications {
		if err := dp.configure(ctx, a); err != nil {
			return err
		}
	}
	if err := dp.schedules(ctx); err != nil {
		return err
	}
	dp.progress("upload", "uploading %d files to %s", len(d.Bundle.Files), d.Bundle.Dir)
	for _, f := range d.Bundle.Files {
		if err := srv.Upload(ctx, d.Bundle.Dir+"/"+f.Path, f.Content, f.Mode); err != nil {
			return err
		}
	}
	if err := dp.deployAll(ctx); err != nil {
		return err
	}
	dp.progress("deploy", "deployed %s; preview https://%s", dp.spec.App, selfhosted.PreviewDomain(dp.spec.App, ip))
	return nil
}

// Preflight checks, before apply creates or changes anything, that PAASOUT_GIT_TOKEN can add
// the deploy key a private GitHub repo is cloned with.
func (Runtime) Preflight(ctx context.Context, d *runtimes.Deployment) error {
	return selfhosted.PreflightDeployKeys(ctx, d, RecordFile, "Dokploy")
}

// newDeployer reads the bundle's record and sets up redacted output; flush writes the last line.
func newDeployer(d *runtimes.Deployment) (*deployer, func(), error) {
	rec := selfhosted.ReadRecord(d.Bundle, RecordFile)
	if rec == nil {
		return nil, nil, fail("the bundle has no %s; plan again", RecordFile)
	}
	var known []string
	for _, v := range d.AppEnv {
		known = append(known, v)
	}
	for k, v := range d.Settings {
		if strings.Contains(k, "TOKEN") || strings.Contains(k, "PASSWORD") || strings.Contains(k, "KEY") {
			known = append(known, v)
		}
	}
	out, red := selfhosted.Redacting(d.Output, d.AddSecret, known...)
	if d.DBEndpoints == nil {
		d.DBEndpoints = map[string]runtimes.DBEndpoint{}
	}
	return &deployer{d: d, spec: rec.Spec, out: out, red: red, apps: map[string]*app{}}, out.Flush, nil
}

// connect waits for Dokploy, gets an API key (DOKPLOY_API_KEY, the one PaaSOut kept, or a new
// one) and finds the app's project and environment, creating them when create is set.
func (dp *deployer) connect(ctx context.Context, create bool) error {
	d, srv := dp.d, dp.d.Server
	base := strings.TrimSuffix(d.Settings["DOKPLOY_URL"], "/")
	if base == "" {
		base = "http://127.0.0.1:3000"
	}
	if err := waitUp(ctx, srv, base); err != nil {
		return err
	}
	key, fromFile, err := d.Settings["DOKPLOY_API_KEY"], false, error(nil)
	if key == "" {
		dp.progress("dokploy-key", "getting an API key for PaaSOut")
		if key, fromFile, err = ensureKey(ctx, srv, base, d.Settings["DOKPLOY_ADMIN_EMAIL"], dp.red); err != nil {
			return err
		}
	}
	dp.red.Add(key)
	dp.api = &selfhosted.API{Server: srv, Platform: "Dokploy", Base: base + "/api", Headers: []string{"x-api-key: " + key}}
	if err := dp.project(ctx, create); err != nil {
		if selfhosted.IsStatus(err, 401, 403) {
			if fromFile {
				return failHint("delete "+KeyPath+" on the server to let PaaSOut make a new one (only possible if it created the admin), or: "+keyHint, "Dokploy rejected the API key PaaSOut kept")
			}
			return failHint("check DOKPLOY_API_KEY in the env file. "+keyHint, "Dokploy rejected the API key")
		}
		if selfhosted.IsStatus(err, 429) {
			return failHint("A deploy makes dozens of API calls: create a key with rate limiting turned off (Settings > Profile > API keys) and put it in DOKPLOY_API_KEY.", "Dokploy's API key is rate limited")
		}
		return err
	}
	return nil
}

// FindDatabases reports the deployed app's Postgres and MySQL databases, looked up by name in
// the app's environment (runtimes.DataRuntime). It changes nothing in Dokploy.
func (Runtime) FindDatabases(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	if err := dp.connect(ctx, false); err != nil {
		return err
	}
	for _, db := range dp.spec.Databases {
		if db.Engine != model.EnginePostgres && db.Engine != model.EngineMySQL {
			continue
		}
		id := dp.existingDB(db)
		if id == "" {
			return failHint("apply the plan first", "Dokploy has no database %s in project %s", db.Name, dp.spec.Project)
		}
		if _, err := dp.database(ctx, db, id); err != nil {
			return err
		}
	}
	return nil
}

// Restart reloads the app's applications (application.reload: Dokploy updates each Swarm
// service so its tasks start again); the databases keep running (runtimes.DataRuntime).
func (Runtime) Restart(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	if err := dp.connect(ctx, false); err != nil {
		return err
	}
	for _, a := range dp.spec.Applications {
		id := ""
		for _, x := range dp.env.Applications {
			if x.Name == a.Name {
				id = x.ApplicationID
			}
		}
		if id == "" {
			return failHint("apply the plan first", "Dokploy has no application %s in project %s", a.Name, dp.spec.Project)
		}
		var one struct {
			AppName string `json:"appName"`
		}
		if err := dp.api.Do(ctx, "GET", "/application.one?applicationId="+id, nil, &one); err != nil {
			return err
		}
		dp.progress("restart", "restarting %s", a.Name)
		// application.start first: after Stop the service is down, and reload alone may not
		// bring it back; starting a running application is harmless.
		_ = dp.api.Do(ctx, "POST", "/application.start", map[string]any{"applicationId": id}, nil)
		if err := dp.api.Do(ctx, "POST", "/application.reload", map[string]any{"applicationId": id, "appName": one.AppName}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Stop stops the app's applications through the API; its databases keep running
// (runtimes.AppStopper).
func (Runtime) Stop(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	if err := dp.connect(ctx, false); err != nil {
		return err
	}
	for _, a := range dp.spec.Applications {
		for _, x := range dp.env.Applications {
			if x.Name == a.Name {
				dp.progress("stop", "stopping %s", a.Name)
				if err := dp.api.Do(ctx, "POST", "/application.stop", map[string]any{"applicationId": x.ApplicationID}, nil); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// waitUp waits for Dokploy's web server to answer at all.
func waitUp(ctx context.Context, srv runtimes.Server, base string) error {
	probe := &selfhosted.API{Server: srv, Platform: "Dokploy", Base: base}
	last := ""
	err := selfhosted.Poll(ctx, readyTimeout, "Dokploy", func() (bool, error) {
		status, _, err := probe.Raw(ctx, "GET", "/api/settings.health", nil)
		if err != nil {
			last = err.Error()
			return false, nil
		}
		last = fmt.Sprintf("HTTP %d", status)
		return status > 0 && status < 500, nil
	})
	if err != nil {
		return failHint("check Dokploy is running on the server (docker service ls) and DOKPLOY_URL, if set", "Dokploy didn't answer: %v (last: %s)", err, last)
	}
	return nil
}

// ensureKey returns the API key PaaSOut kept, or (on a Dokploy without an admin, or with the admin
// PaaSOut registered) signs in and creates one. better-auth's sign-up makes the first user the
// owner; the session cookie then creates the key (user.createApiKey).
func ensureKey(ctx context.Context, srv runtimes.Server, base, email string, red *selfhosted.Redactor) (string, bool, error) {
	if k, err := selfhosted.ReadSecretFile(ctx, srv, KeyPath); err == nil && k != "" {
		return k, true, nil
	}
	creds, err := selfhosted.ReadSecretFile(ctx, srv, AdminPath)
	if err != nil {
		return "", false, err
	}
	pw := selfhosted.Field(creds, "DOKPLOY_ADMIN_PASSWORD")
	if e := selfhosted.Field(creds, "DOKPLOY_ADMIN_EMAIL"); e != "" {
		email = e
	}
	if email == "" {
		email = "admin@paasout.local"
	}
	fresh := pw == ""
	if fresh {
		pw = "Pa" + randomHex(12) + "-x9Z"
		if err := selfhosted.WriteSecretFile(ctx, srv, AdminPath, "DOKPLOY_ADMIN_EMAIL="+email+"\nDOKPLOY_ADMIN_PASSWORD="+pw); err != nil {
			return "", false, err
		}
	}
	red.Add(pw)
	jar := sessionJar
	web := &selfhosted.API{Server: srv, Platform: "Dokploy", Base: base + "/api", CookieJar: jar}
	defer func() { _, _ = selfhosted.Capture(ctx, srv, "rm -f "+selfhosted.Shq(jar)+"\n") }()
	err = web.Do(ctx, "POST", "/auth/sign-up/email", map[string]any{"email": email, "password": pw, "name": "Admin"}, nil)
	if err != nil {
		// An admin exists: PaaSOut can only sign in as the one it registered earlier.
		if err2 := web.Do(ctx, "POST", "/auth/sign-in/email", map[string]any{"email": email, "password": pw}, nil); err2 != nil {
			return "", false, failHint(keyHint, "Dokploy already has an admin user, so PaaSOut can't create an API key itself")
		}
	}
	var orgs []struct {
		ID string `json:"id"`
	}
	if err := web.Do(ctx, "GET", "/organization.all", nil, &orgs); err != nil || len(orgs) == 0 {
		return "", false, failHint(keyHint, "signed in to Dokploy but couldn't find its organization (%v)", err)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := web.Do(ctx, "POST", "/user.createApiKey", map[string]any{"name": "paasout", "metadata": map[string]any{"organizationId": orgs[0].ID}, "rateLimitEnabled": false}, &created); err != nil || created.Key == "" {
		return "", false, failHint(keyHint, "Dokploy didn't create an API key (%v)", err)
	}
	if err := selfhosted.WriteSecretFile(ctx, srv, KeyPath, created.Key); err != nil {
		return "", false, err
	}
	return created.Key, false, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type named struct {
	Name          string `json:"name"`
	ApplicationID string `json:"applicationId"`
	PostgresID    string `json:"postgresId"`
	MysqlID       string `json:"mysqlId"`
	RedisID       string `json:"redisId"`
	MongoID       string `json:"mongoId"`
}

type environment struct {
	EnvironmentID string  `json:"environmentId"`
	Name          string  `json:"name"`
	IsDefault     bool    `json:"isDefault"`
	Applications  []named `json:"applications"`
	Postgres      []named `json:"postgres"`
	Mysql         []named `json:"mysql"`
	Redis         []named `json:"redis"`
	Mongo         []named `json:"mongo"`
}

// project finds the app's project and environment, creating them when create is set.
func (dp *deployer) project(ctx context.Context, create bool) error {
	find := func() (bool, error) {
		var list []struct {
			ProjectID    string        `json:"projectId"`
			Name         string        `json:"name"`
			Environments []environment `json:"environments"`
		}
		if err := dp.api.Do(ctx, "GET", "/project.all", nil, &list); err != nil {
			return false, err
		}
		for _, p := range list {
			if p.Name != dp.spec.Project {
				continue
			}
			for _, e := range p.Environments {
				if e.Name == dp.spec.Environment || (dp.envID == "" && e.IsDefault) {
					dp.envID, dp.env = e.EnvironmentID, e
				}
			}
			if dp.envID == "" && !create {
				return false, failHint("apply the plan first", "Dokploy's project %s has no environment %s", dp.spec.Project, dp.spec.Environment)
			}
			if dp.envID == "" {
				var e struct {
					EnvironmentID string `json:"environmentId"`
				}
				if err := dp.api.Do(ctx, "POST", "/environment.create", map[string]any{"name": dp.spec.Environment, "description": "", "projectId": p.ProjectID}, &e); err != nil {
					return false, err
				}
				dp.envID = e.EnvironmentID
			}
			return true, nil
		}
		return false, nil
	}
	found, err := find()
	if err != nil || found {
		return err
	}
	if !create {
		return failHint("apply the plan first", "Dokploy has no project %s", dp.spec.Project)
	}
	dp.progress("deploy", "creating project %s", dp.spec.Project)
	var created struct {
		Environment struct {
			EnvironmentID string `json:"environmentId"`
		} `json:"environment"`
	}
	if err := dp.api.Do(ctx, "POST", "/project.create", map[string]any{"name": dp.spec.Project, "description": "Managed by PaaSOut"}, &created); err != nil {
		return err
	}
	dp.envID = created.Environment.EnvironmentID
	if dp.envID == "" {
		_, err = find()
	}
	if dp.envID == "" && err == nil {
		err = fail("Dokploy created project %s without an environment", dp.spec.Project)
	}
	return err
}

// existingDB returns the id of the app's database in its environment, "" if there's none.
func (dp *deployer) existingDB(db selfhosted.Database) string {
	_, idField := dbKind(db.Engine)
	var existing []named
	switch db.Engine {
	case model.EnginePostgres:
		existing = dp.env.Postgres
	case model.EngineMySQL:
		existing = dp.env.Mysql
	case model.EngineMongo:
		existing = dp.env.Mongo
	default:
		existing = dp.env.Redis
	}
	id := ""
	for _, x := range existing {
		if x.Name == db.Name {
			id = map[string]string{"postgresId": x.PostgresID, "mysqlId": x.MysqlID, "mongoId": x.MongoID, "redisId": x.RedisID}[idField]
		}
	}
	return id
}

// dbDetails is what <type>.one returns about a database.
type dbDetails struct {
	AppName           string `json:"appName"`
	DatabaseUser      string `json:"databaseUser"`
	DatabasePassword  string `json:"databasePassword"`
	DatabaseName      string `json:"databaseName"`
	DatabaseRoot      string `json:"databaseRootPassword"` // MySQL
	DockerImage       string `json:"dockerImage"`
	ApplicationStatus string `json:"applicationStatus"`
}

// database reads one database's details: its connection values for the app's variables, and
// for Postgres and MySQL how a data copy reaches it (DBEndpoints). Dokploy runs each database
// as a Swarm service named after its appName on the attachable overlay network
// "dokploy-network" (packages/server/src/services/network.ts and setup/server-setup.ts in
// Dokploy v0.31.7). The Postgres user is the image's superuser (POSTGRES_USER); MySQL uses root.
func (dp *deployer) database(ctx context.Context, db selfhosted.Database, id string) (dbDetails, error) {
	prefix, idField := dbKind(db.Engine)
	var info dbDetails
	if err := dp.api.Do(ctx, "GET", "/"+prefix+".one?"+idField+"="+id, nil, &info); err != nil {
		return info, err
	}
	if info.DatabasePassword == "" || info.AppName == "" {
		return info, fail("Dokploy didn't return database %s's credentials", db.Name)
	}
	dp.red.Add(info.DatabasePassword, info.DatabaseRoot)
	conn := selfhosted.DBInfo{URL: dbURL(db.Engine, info.AppName, orDefault(info.DatabaseUser, "default"), info.DatabasePassword, info.DatabaseName),
		Host: info.AppName, User: info.DatabaseUser, Password: info.DatabasePassword, Database: info.DatabaseName,
		Port: map[model.Engine]string{model.EnginePostgres: "5432", model.EngineMySQL: "3306", model.EngineMongo: "27017"}[db.Engine]}
	if conn.Port == "" {
		conn.Port = "6379"
	}
	dp.red.Add(conn.URL)
	if dp.vals != nil {
		dp.vals.DBs[db.Binding] = conn
	}
	if db.Engine != model.EnginePostgres && db.Engine != model.EngineMySQL {
		return info, nil
	}
	ep := runtimes.DBEndpoint{Engine: db.Engine, Version: selfhosted.ImageVersion(db.Engine, info.DockerImage), Network: Network,
		Host: conn.Host, Port: conn.Port, User: conn.User, Password: conn.Password, Database: conn.Database}
	if db.Engine == model.EngineMySQL {
		if info.DatabaseRoot == "" {
			return info, fail("Dokploy didn't return database %s's root password", db.Name)
		}
		ep.User, ep.Password = "root", info.DatabaseRoot
	}
	dp.d.DBEndpoints[db.Binding] = ep
	return info, nil
}

func (dp *deployer) databases(ctx context.Context) error {
	for _, db := range dp.spec.Databases {
		prefix, idField := dbKind(db.Engine)
		id := dp.existingDB(db)
		if id == "" {
			dp.progress("deploy", "creating %s database %s", db.Engine, db.Name)
			pw := randomHex(16)
			dp.red.Add(pw)
			var c map[string]any
			if err := dp.api.Do(ctx, "POST", "/"+prefix+".create", dbBody(db, dp.envID, pw), &c); err != nil {
				return err
			}
			id, _ = c[idField].(string)
			if id == "" {
				return fail("Dokploy didn't return the new database's id")
			}
		}
		info, err := dp.database(ctx, db, id)
		if err != nil {
			return err
		}
		if info.ApplicationStatus != "done" && info.ApplicationStatus != "running" {
			dp.progress("deploy", "starting database %s", db.Name)
			if err := dp.api.Do(ctx, "POST", "/"+prefix+".deploy", map[string]any{idField: id}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// applications finds or creates every application first: their service names are the
// hostnames other components' variables refer to.
func (dp *deployer) applications(ctx context.Context) error {
	for _, a := range dp.spec.Applications {
		id := ""
		for _, x := range dp.env.Applications {
			if x.Name == a.Name {
				id = x.ApplicationID
			}
		}
		if id == "" {
			dp.progress("deploy", "creating application %s", a.Name)
			var c struct {
				ApplicationID string `json:"applicationId"`
				AppName       string `json:"appName"`
			}
			if err := dp.api.Do(ctx, "POST", "/application.create", map[string]any{"name": a.Name, "appName": a.Name, "environmentId": dp.envID,
				"description": "Managed by PaaSOut, component " + a.Component}, &c); err != nil {
				return err
			}
			dp.apps[a.Name] = &app{ID: c.ApplicationID, AppName: c.AppName}
		} else {
			var one struct {
				AppName string `json:"appName"`
			}
			if err := dp.api.Do(ctx, "GET", "/application.one?applicationId="+id, nil, &one); err != nil {
				return err
			}
			dp.apps[a.Name] = &app{ID: id, AppName: one.AppName}
		}
		if dp.apps[a.Name].ID == "" || dp.apps[a.Name].AppName == "" {
			return fail("Dokploy didn't return application %s's id and service name", a.Name)
		}
		dp.vals.Hostnames[a.Component] = dp.apps[a.Name].AppName
	}
	return nil
}

func (dp *deployer) configure(ctx context.Context, a *selfhosted.Application) error {
	x := dp.apps[a.Name]
	dp.progress("deploy", "configuring %s", a.Name)
	if a.Git != nil {
		url, keyID, err := dp.gitSource(ctx, a)
		if err != nil {
			return err
		}
		if err := dp.api.Do(ctx, "POST", "/application.saveGitProvider", gitBody(a, x.ID, url, keyID), nil); err != nil {
			return err
		}
		if err := dp.api.Do(ctx, "POST", "/application.saveBuildType", buildBody(a, x.ID), nil); err != nil {
			return err
		}
	} else {
		var user, pw, reg any
		// Registry credentials only for a private registry host, never for Docker Hub images.
		if u, host := dp.d.Settings["PAASOUT_REGISTRY_USER"], selfhosted.RegistryHost(a.Image); u != "" && host != "" {
			user, pw, reg = u, dp.d.Settings["PAASOUT_REGISTRY_PASSWORD"], host
		}
		if err := dp.api.Do(ctx, "POST", "/application.saveDockerProvider", map[string]any{"applicationId": x.ID, "dockerImage": a.Image, "username": user, "password": pw, "registryUrl": reg}, nil); err != nil {
			return err
		}
	}
	vars, err := dp.vals.ResolveEnv(a, dp.d.AppEnv)
	if err != nil {
		return fail("%s: %v", a.Name, err)
	}
	envVars, buildVars := envStrings(a, vars)
	env, err := selfhosted.DotEnv(envVars)
	if err != nil {
		return fail("%s: %v", a.Name, err)
	}
	args, err := selfhosted.DotEnv(buildVars)
	if err != nil {
		return fail("%s: %v", a.Name, err)
	}
	if err := dp.api.Do(ctx, "POST", "/application.saveEnvironment", map[string]any{"applicationId": x.ID, "env": env, "buildArgs": args, "buildSecrets": nil, "createEnvFile": false}, nil); err != nil {
		return err
	}
	if err := dp.api.Do(ctx, "POST", "/application.update", updateBody(a, x.ID), nil); err != nil {
		return err
	}
	if err := dp.mounts(ctx, a); err != nil {
		return err
	}
	return dp.domains(ctx, a)
}

// mounts mounts the application's volumes as Dokploy volume mounts. A path that already has a
// mount is left as it is, so redeploys keep the data.
func (dp *deployer) mounts(ctx context.Context, a *selfhosted.Application) error {
	if len(a.Volumes) == 0 {
		return nil
	}
	x := dp.apps[a.Name]
	var one struct {
		Mounts []struct {
			MountPath string `json:"mountPath"`
		} `json:"mounts"`
	}
	if err := dp.api.Do(ctx, "GET", "/application.one?applicationId="+x.ID, nil, &one); err != nil {
		return err
	}
	mounted := map[string]bool{}
	for _, m := range one.Mounts {
		mounted[m.MountPath] = true
	}
	for _, v := range a.Volumes {
		if mounted[v.Path] {
			continue
		}
		dp.progress("deploy", "mounting volume %s at %s in %s", v.Name, v.Path, a.Name)
		if err := dp.api.Do(ctx, "POST", "/mounts.create", mountBody(v, x.ID), nil); err != nil {
			return err
		}
	}
	return nil
}

// gitSource is the clone URL, and for a private GitHub repo the Dokploy ssh key to clone with:
// PaaSOut makes a deploy key on the server, gives the private half to Dokploy and the public
// half to GitHub. (A token in the URL would show up in Dokploy's deploy logs.)
func (dp *deployer) gitSource(ctx context.Context, a *selfhosted.Application) (string, string, error) {
	token := dp.d.Settings["PAASOUT_GIT_TOKEN"]
	if token == "" {
		return a.Git.URL, "", nil
	}
	name := "paasout-" + dp.spec.App + "-" + selfhosted.Slug(a.Git.Repo)
	priv, pub, err := selfhosted.DeployKey(ctx, dp.d.Server, runtimes.AppDir(dp.spec.App)+"/keys/"+selfhosted.Slug(a.Git.Repo), name)
	if err != nil {
		return "", "", fail("%v", err)
	}
	dp.red.Add(priv)
	var keys []struct {
		SSHKeyID string `json:"sshKeyId"`
		Name     string `json:"name"`
	}
	if err := dp.api.Do(ctx, "GET", "/sshKey.all", nil, &keys); err != nil {
		return "", "", err
	}
	id := ""
	for _, k := range keys {
		if k.Name == name {
			id = k.SSHKeyID
		}
	}
	if id == "" {
		var orgs []struct {
			ID string `json:"id"`
		}
		if err := dp.api.Do(ctx, "GET", "/organization.all", nil, &orgs); err != nil || len(orgs) == 0 {
			return "", "", fail("couldn't find Dokploy's organization to store the deploy key in (%v)", err)
		}
		var c any // Dokploy returns nothing; look the key up by name
		if err := dp.api.Do(ctx, "POST", "/sshKey.create", map[string]any{"name": name, "description": "Deploy key for " + a.Git.Repo + " (PaaSOut)",
			"privateKey": priv, "publicKey": pub, "organizationId": orgs[0].ID}, &c); err != nil {
			return "", "", err
		}
		if err := dp.api.Do(ctx, "GET", "/sshKey.all", nil, &keys); err != nil {
			return "", "", err
		}
		for _, k := range keys {
			if k.Name == name {
				id = k.SSHKeyID
			}
		}
		if id == "" {
			return "", "", fail("Dokploy didn't keep the deploy key %s", name)
		}
	}
	if a.Git.Host != "github.com" {
		return "", "", failHint("add this public key to the repo as a read-only deploy key, then apply again: "+pub,
			"PaaSOut can add deploy keys only on GitHub; %s is on %s", a.Git.Repo, a.Git.Host)
	}
	if err := selfhosted.AddGitHubDeployKey(ctx, dp.d.Server, token, a.Git.Repo, "Dokploy on "+dp.d.Address+" ("+dp.spec.App+", PaaSOut)", pub); err != nil {
		return "", "", failHint("public key: "+pub, "%v", err)
	}
	return a.Git.SSHURL(), id, nil
}

func (dp *deployer) domains(ctx context.Context, a *selfhosted.Application) error {
	if len(a.Domains) == 0 {
		return nil
	}
	x := dp.apps[a.Name]
	var list []struct {
		DomainID string `json:"domainId"`
		Host     string `json:"host"`
		Path     string `json:"path"`
	}
	if err := dp.api.Do(ctx, "GET", "/domain.byApplicationId?applicationId="+x.ID, nil, &list); err != nil {
		return err
	}
	for _, d := range a.Domains {
		host := d.Host
		if host == selfhosted.PreviewPlaceholder {
			host = selfhosted.PreviewDomain(dp.spec.App, dp.vals.IP)
		}
		body := domainBody(d, host, a.Port, x.ID)
		id := ""
		for _, e := range list {
			if e.Host == host && orDefault(e.Path, "/") == orDefault(d.Path, "/") {
				id = e.DomainID
			}
		}
		var err error
		if id == "" {
			err = dp.api.Do(ctx, "POST", "/domain.create", body, nil)
		} else {
			delete(body, "applicationId")
			body["domainId"] = id
			err = dp.api.Do(ctx, "POST", "/domain.update", body, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (dp *deployer) schedules(ctx context.Context) error {
	for _, t := range dp.spec.Tasks {
		x := dp.apps[t.RunsIn]
		var list []struct {
			ScheduleID string `json:"scheduleId"`
			Name       string `json:"name"`
		}
		if err := dp.api.Do(ctx, "GET", "/schedule.list?id="+x.ID+"&scheduleType=application", nil, &list); err != nil {
			return err
		}
		id := ""
		for _, s := range list {
			if s.Name == t.Name {
				id = s.ScheduleID
			}
		}
		dp.progress("deploy", "scheduling %s (%s) in %s", t.Component, t.Schedule, t.RunsIn)
		body := scheduleBody(t, x.ID)
		var err error
		if id == "" {
			err = dp.api.Do(ctx, "POST", "/schedule.create", body, nil)
		} else {
			body["scheduleId"] = id
			err = dp.api.Do(ctx, "POST", "/schedule.update", body, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type deploymentInfo struct {
	DeploymentID string `json:"deploymentId"`
	Status       string `json:"status"`
	CreatedAt    string `json:"createdAt"`
	LogPath      string `json:"logPath"`
}

// deployAll deploys the applications that host deploy hooks first, runs the hooks in them, then
// deploys the rest.
func (dp *deployer) deployAll(ctx context.Context) error {
	order := append([]*selfhosted.Application(nil), dp.spec.Applications...)
	hosts := map[string]bool{}
	for _, h := range dp.spec.Hooks {
		hosts[h.RunsIn] = true
	}
	sort.SliceStable(order, func(i, j int) bool { return hosts[order[i].Name] && !hosts[order[j].Name] })
	for _, a := range order {
		// The service's containers before the deploy: the hooks must run in a new one.
		var before []string
		if hosts[a.Name] {
			out, err := selfhosted.Capture(ctx, dp.d.Server, "docker ps -aq --no-trunc --filter label=com.docker.swarm.service.name="+selfhosted.Shq(dp.apps[a.Name].AppName)+"\n")
			if err != nil {
				return fail("listing %s's containers: %v", a.Name, err)
			}
			before = strings.Fields(out)
		}
		if err := dp.deployOne(ctx, a); err != nil {
			return err
		}
		for _, trig := range []model.JobTrigger{model.TriggerPreDeploy, model.TriggerPostDeploy} {
			for _, h := range dp.spec.Hooks {
				if h.RunsIn == a.Name && h.Trigger == trig {
					if err := dp.hook(ctx, h, before); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (dp *deployer) deployOne(ctx context.Context, a *selfhosted.Application) error {
	x := dp.apps[a.Name]
	var before []deploymentInfo
	if err := dp.api.Do(ctx, "GET", "/deployment.all?applicationId="+x.ID, nil, &before); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, b := range before {
		seen[b.DeploymentID] = true
	}
	dp.progress("deploy", "building and starting %s in Dokploy (this takes a few minutes the first time)", a.Name)
	if err := dp.api.Do(ctx, "POST", "/application.deploy", map[string]any{"applicationId": x.ID, "title": "PaaSOut deploy", "description": "paasout apply"}, nil); err != nil {
		return err
	}
	var result deploymentInfo
	err := selfhosted.Poll(ctx, deployTimeout, a.Name+"'s deployment", func() (bool, error) {
		var list []deploymentInfo
		if err := dp.api.Do(ctx, "GET", "/deployment.all?applicationId="+x.ID, nil, &list); err != nil {
			return false, err
		}
		for _, dep := range list {
			if seen[dep.DeploymentID] {
				continue
			}
			result = dep
			return dep.Status == "done" || dep.Status == "error" || dep.Status == "cancelled", nil
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if result.Status != "done" {
		if result.LogPath != "" {
			fmt.Fprintf(dp.out, "--- %s: end of Dokploy's deployment log\n", a.Name)
			_ = dp.d.Server.Run(ctx, "tail -n 30 "+selfhosted.Shq(result.LogPath)+" 2>/dev/null; true\n", dp.out)
		}
		return failHint("read the build log above (or in Dokploy's dashboard, Deployments), fix, and apply again", "Dokploy couldn't deploy %s (%s)", a.Name, result.Status)
	}
	dp.progress("deploy", "%s is deployed", a.Name)
	return nil
}

// hook runs a deploy job inside the application's new container. Dokploy reports a deploy done
// once it has updated the Swarm service, before the rollout: until then the running container
// is the old version's, so the job waits for one that wasn't there before the deploy.
func (dp *deployer) hook(ctx context.Context, h selfhosted.Hook, before []string) error {
	x := dp.apps[h.RunsIn]
	dp.progress("deploy", "running %s job %s in %s", strings.ReplaceAll(string(h.Trigger), "_", "-"), h.Component, h.RunsIn)
	script := fmt.Sprintf(`set -e
old=%[3]s
c=""
for i in $(seq 1 90); do
  for x in $(docker ps -q --no-trunc --filter label=com.docker.swarm.service.name=%[1]s); do
    case "$old" in *" $x "*) ;; *) c=$x; break;; esac
  done
  [ -n "$c" ] && break
  sleep 2
done
[ -n "$c" ] || { echo "no container of %[1]s's new version is running"; exit 1; }
docker exec "$c" sh -c %[2]s </dev/null
`, selfhosted.Shq(x.AppName), selfhosted.Shq(h.Command), selfhosted.Shq(" "+strings.Join(before, " ")+" "))
	if err := dp.d.Server.Run(ctx, script, dp.out); err != nil {
		return failHint("read the job's output above; the new version is running, so fix and apply again", "job %s failed in %s: %v", h.Component, h.RunsIn, err)
	}
	return nil
}
