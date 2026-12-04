package coolify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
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
	serverTimeout = 10 * time.Minute
	deployTimeout = 45 * time.Minute
)

type deployer struct {
	d      *runtimes.Deployment
	spec   *selfhosted.Spec
	api    *selfhosted.API
	out    io.Writer
	red    *selfhosted.Redactor
	vals   *selfhosted.Values
	server string // Coolify server uuid
	proj   string // project uuid
	envID  int
	apps   map[string]string // application name -> uuid
}

func (dp *deployer) progress(step, format string, a ...any) {
	if dp.d.Progress != nil {
		dp.d.Progress(step, fmt.Sprintf(format, a...))
	}
}

func fail(format string, a ...any) error {
	return commands.Errorf("COOLIFY", commands.ExitRemote, "", format, a...)
}

func failHint(hint, format string, a ...any) error {
	return commands.Errorf("COOLIFY", commands.ExitRemote, hint, format, a...)
}

// Deploy installs Coolify if needed, then creates or updates the app's project, databases,
// applications and tasks through the API, deploys every application and waits for them.
func (Runtime) Deploy(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	srv := d.Server

	installed, err := selfhosted.Capture(ctx, srv, "[ -d /data/coolify/source ] && echo PAASOUT_INSTALLED=1; true\n")
	if err != nil {
		return err
	}
	if selfhosted.Field(installed, "PAASOUT_INSTALLED") != "1" {
		dp.progress("install-coolify", "installing Coolify (this takes several minutes)")
		if err := install(ctx, srv, d.Settings["COOLIFY_ROOT_EMAIL"], dp.out); err != nil {
			return failHint("read the installer's output above; run `paasout apply` again once fixed (it's safe to repeat)", "installing Coolify failed: %v", err)
		}
	}
	if err := dp.connect(ctx); err != nil {
		return err
	}
	if err := dp.findServer(ctx); err != nil {
		return err
	}
	if err := dp.project(ctx, true); err != nil {
		return err
	}
	ip := d.Address
	if ip == "" {
		ip = selfhosted.PublicIP(ctx, srv)
	}
	dp.vals = &selfhosted.Values{IP: ip, Hostnames: map[string]string{}, DBs: map[string]selfhosted.DBInfo{},
		DefaultHost: func(c string) string { return dp.spec.App + "-" + selfhosted.Slug(c) }}
	for _, a := range dp.spec.Applications {
		dp.vals.Hostnames[a.Component] = a.Name // custom_network_aliases
	}
	if err := dp.databases(ctx); err != nil {
		return err
	}
	dp.vals.Commits = selfhosted.GitHeads(ctx, srv, dp.spec.Applications, d.Settings["PAASOUT_GIT_TOKEN"])
	if err := dp.registryLogin(ctx); err != nil {
		return err
	}
	if err := dp.applications(ctx); err != nil {
		return err
	}
	if err := dp.tasks(ctx); err != nil {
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
	return selfhosted.PreflightDeployKeys(ctx, d, RecordFile, "Coolify")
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
	return &deployer{d: d, spec: rec.Spec, out: out, red: red, apps: map[string]string{}}, out.Flush, nil
}

// connect gets an API token (COOLIFY_API_TOKEN, the one PaaSOut kept, or a new one) and waits
// for the API to accept it.
func (dp *deployer) connect(ctx context.Context) error {
	d, srv := dp.d, dp.d.Server
	token, fromFile, err := d.Settings["COOLIFY_API_TOKEN"], false, error(nil)
	if token == "" {
		dp.progress("coolify-token", "getting an API token for PaaSOut")
		if token, fromFile, err = ensureToken(ctx, srv, false); err != nil {
			return err
		}
	}
	dp.red.Add(token)
	base := strings.TrimSuffix(d.Settings["COOLIFY_URL"], "/")
	if base == "" {
		base = "http://127.0.0.1:8000"
	}
	dp.api = &selfhosted.API{Server: srv, Platform: "Coolify", Base: base + "/api/v1", Headers: []string{"Authorization: Bearer " + token}}
	dp.progress("deploy", "waiting for Coolify's API")
	if err := dp.waitReady(ctx); err != nil {
		if !selfhosted.IsStatus(err, 401) {
			return err
		}
		if !fromFile {
			return failHint("check COOLIFY_API_TOKEN in the env file (a token with the root permission), or remove it to let PaaSOut create one", "Coolify rejected the API token")
		}
		// The token PaaSOut kept was revoked: make a new one.
		if token, _, err = ensureToken(ctx, srv, true); err != nil {
			return err
		}
		dp.red.Add(token)
		dp.api.Headers = []string{"Authorization: Bearer " + token}
		if err := dp.waitReady(ctx); err != nil {
			return err
		}
	}
	return nil
}

// FindDatabases reports the deployed app's Postgres and MySQL databases, looked up by name in
// the app's project (runtimes.DataRuntime). It changes nothing in Coolify.
func (Runtime) FindDatabases(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	if err := dp.connect(ctx); err != nil {
		return err
	}
	if err := dp.project(ctx, false); err != nil {
		return err
	}
	var list []coolifyDB
	if err := dp.api.Do(ctx, "GET", "/databases", nil, &list); err != nil {
		return err
	}
	for _, db := range dp.spec.Databases {
		if db.Engine != model.EnginePostgres && db.Engine != model.EngineMySQL {
			continue
		}
		uuid := ""
		for _, x := range list {
			if x.Name == db.Name && x.EnvironmentID == dp.envID {
				uuid = x.UUID
			}
		}
		if uuid == "" {
			return failHint("apply the plan first", "Coolify has no database %s in project %s", db.Name, dp.spec.Project)
		}
		if _, err := dp.database(ctx, db, uuid); err != nil {
			return err
		}
	}
	return nil
}

// Restart restarts the app's applications through the API and waits for Coolify to finish; the
// databases keep running (runtimes.DataRuntime).
func (Runtime) Restart(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	if err := dp.connect(ctx); err != nil {
		return err
	}
	if err := dp.project(ctx, false); err != nil {
		return err
	}
	var list []coolifyApp
	if err := dp.api.Do(ctx, "GET", "/applications", nil, &list); err != nil {
		return err
	}
	var deps []deployment
	names := map[string]string{}
	for _, a := range dp.spec.Applications {
		uuid := ""
		for _, x := range list {
			if x.Name == a.Name && x.EnvironmentID == dp.envID {
				uuid = x.UUID
			}
		}
		if uuid == "" {
			return failHint("apply the plan first", "Coolify has no application %s in project %s", a.Name, dp.spec.Project)
		}
		names[uuid] = a.Name
		dp.progress("restart", "restarting %s", a.Name)
		var resp struct {
			DeploymentUUID string `json:"deployment_uuid"`
		}
		err := dp.api.Do(ctx, "POST", "/applications/"+uuid+"/restart", nil, &resp)
		if selfhosted.IsStatus(err, 404, 405) {
			err = dp.api.Do(ctx, "GET", "/applications/"+uuid+"/restart", nil, &resp) // older Coolify
		}
		if err != nil {
			return err
		}
		if resp.DeploymentUUID != "" {
			deps = append(deps, deployment{DeploymentUUID: resp.DeploymentUUID, ResourceUUID: uuid})
		}
	}
	return dp.wait(ctx, deps, names, "restarted")
}

// Stop stops the app's applications through the API; its databases keep running
// (runtimes.AppStopper).
func (Runtime) Stop(ctx context.Context, d *runtimes.Deployment) error {
	dp, flush, err := newDeployer(d)
	if err != nil {
		return err
	}
	defer flush()
	if err := dp.connect(ctx); err != nil {
		return err
	}
	if err := dp.project(ctx, false); err != nil {
		return err
	}
	var list []coolifyApp
	if err := dp.api.Do(ctx, "GET", "/applications", nil, &list); err != nil {
		return err
	}
	for _, a := range dp.spec.Applications {
		for _, x := range list {
			if x.Name != a.Name || x.EnvironmentID != dp.envID {
				continue
			}
			dp.progress("stop", "stopping %s", a.Name)
			err := dp.api.Do(ctx, "POST", "/applications/"+x.UUID+"/stop", nil, nil)
			if selfhosted.IsStatus(err, 404, 405) {
				err = dp.api.Do(ctx, "GET", "/applications/"+x.UUID+"/stop", nil, nil) // older Coolify
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func install(ctx context.Context, srv runtimes.Server, email string, out io.Writer) error {
	if email == "" {
		email = "admin@paasout.local"
	}
	script := fmt.Sprintf(`set -eo pipefail
mkdir -p %[1]s && chmod 700 %[1]s
f=%[2]s
if [ ! -s "$f" ]; then
  umask 077
  printf 'ROOT_USERNAME=admin\nROOT_USER_EMAIL=%%s\nROOT_USER_PASSWORD=Pa%%s-x9Z\n' %[3]s "$(openssl rand -hex 12)" > "$f"
fi
set -a; . "$f"; set +a
command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl; } </dev/null
curl -fsSL %[4]s -o /tmp/paasout-coolify-install.sh
bash /tmp/paasout-coolify-install.sh </dev/null 2>&1 | while IFS= read -r l || [ -n "$l" ]; do printf '%%s\n' "${l//"$ROOT_USER_PASSWORD"/[redacted]}"; done
rm -f /tmp/paasout-coolify-install.sh
[ -d /data/coolify/source ]
`, Dir, AdminPath, selfhosted.Shq(email), selfhosted.Shq(InstallURL))
	return srv.Run(ctx, script, out)
}

// tokenScript creates an API token for Coolify's root user (id 0) in the root team (id 0), and
// turns API access on. It prints only PAASOUT_TOKEN=... (captured, never logged).
const tokenScript = `set -e
for i in $(seq 1 90); do docker exec coolify php artisan --version >/dev/null 2>&1 && break; sleep 2; done
docker exec coolify php artisan tinker --execute='$s = \App\Models\InstanceSettings::get(); $s->is_api_enabled = true; $s->save(); $u = \App\Models\User::find(0); if (! $u) { echo "PAASOUT_ERROR=no-root-user\n"; } else { echo "PAASOUT_TOKEN=" . $u->createToken("paasout", ["root"], null, 0)->plainTextToken . "\n"; }' </dev/null 2>&1 | grep '^PAASOUT_' || true
`

func ensureToken(ctx context.Context, srv runtimes.Server, renew bool) (token string, fromFile bool, err error) {
	if !renew {
		if t, err := selfhosted.ReadSecretFile(ctx, srv, TokenPath); err == nil && t != "" {
			return t, true, nil
		}
	}
	hint := "Create a token in Coolify (Keys & Tokens > API tokens, permission root) and put COOLIFY_API_TOKEN=<token> in the env file, then plan and apply again."
	out, err := selfhosted.Capture(ctx, srv, tokenScript)
	if err != nil {
		return "", false, failHint(hint, "creating a Coolify API token on the server failed: %v", err)
	}
	if selfhosted.Field(out, "PAASOUT_ERROR") == "no-root-user" {
		return "", false, failHint("Open Coolify's dashboard (port 8000) and register the first user, or: "+hint, "Coolify has no root user yet, so PaaSOut can't create an API token")
	}
	token = selfhosted.Field(out, "PAASOUT_TOKEN")
	if token == "" {
		return "", false, failHint(hint, "Coolify didn't hand out an API token (an older Coolify, or tinker failed)")
	}
	if err := selfhosted.WriteSecretFile(ctx, srv, TokenPath, token); err != nil {
		return "", false, err
	}
	return token, false, nil
}

func (dp *deployer) waitReady(ctx context.Context) error {
	last, final := "", error(nil)
	err := selfhosted.Poll(ctx, readyTimeout, "Coolify's API", func() (bool, error) {
		status, _, err := dp.api.Raw(ctx, "GET", "/version", nil)
		switch {
		case err != nil:
			last = err.Error()
			return false, nil
		case status == 200:
			return true, nil
		case status == 401:
			final = &selfhosted.HTTPError{Platform: "Coolify", Method: "GET", Path: "/version", Status: 401, Message: "the API token was rejected"}
			return true, nil
		case status == 403:
			final = failHint("Turn API access on in Coolify (Settings > Advanced > API Access) and allow requests from the server itself (Allowed IPs), then apply again.",
				"Coolify's API is disabled or doesn't accept requests from the server")
			return true, nil
		}
		last = fmt.Sprintf("HTTP %d", status)
		return false, nil
	})
	if final != nil {
		return final
	}
	if err != nil {
		return failHint("check Coolify is running on the server (docker ps) and COOLIFY_URL, if set", "Coolify's API didn't answer: %v (last: %s)", err, last)
	}
	return nil
}

type coolifyServer struct {
	ID       *int   `json:"id"`
	UUID     string `json:"uuid"`
	Name     string `json:"name"`
	IP       string `json:"ip"`
	Settings *struct {
		IsReachable *bool `json:"is_reachable"`
		IsUsable    *bool `json:"is_usable"`
	} `json:"settings"`
}

func (s coolifyServer) ready() bool {
	if s.Settings == nil {
		return true
	}
	return (s.Settings.IsReachable == nil || *s.Settings.IsReachable) && (s.Settings.IsUsable == nil || *s.Settings.IsUsable)
}

func (dp *deployer) findServer(ctx context.Context) error {
	var list []coolifyServer
	if err := dp.api.Do(ctx, "GET", "/servers", nil, &list); err != nil {
		return err
	}
	want := dp.d.Settings["COOLIFY_SERVER_UUID"]
	var pick *coolifyServer
	for i := range list {
		s := &list[i]
		switch {
		case want != "" && s.UUID == want:
			pick = s
		case want == "" && pick == nil && ((s.ID != nil && *s.ID == 0) || s.IP == "host.docker.internal" || s.Name == "localhost"):
			pick = s
		}
	}
	if pick == nil {
		return failHint("set COOLIFY_SERVER_UUID in the env file to the uuid of the Coolify server to deploy to", "no Coolify server to deploy to (no localhost server%s)", map[bool]string{true: ", and no server " + want, false: ""}[want != ""])
	}
	dp.server = pick.UUID
	if pick.ready() {
		return nil
	}
	dp.progress("deploy", "validating Coolify's server %s and starting its proxy", pick.Name)
	err := dp.api.Do(ctx, "POST", "/servers/"+pick.UUID+"/validate", map[string]any{"install": true}, nil)
	if selfhosted.IsStatus(err, 404, 405) {
		err = dp.api.Do(ctx, "GET", "/servers/"+pick.UUID+"/validate", nil, nil) // older Coolify
	}
	if err != nil {
		return err
	}
	return selfhosted.Poll(ctx, serverTimeout, "Coolify to validate its server", func() (bool, error) {
		var s coolifyServer
		if err := dp.api.Do(ctx, "GET", "/servers/"+pick.UUID, nil, &s); err != nil {
			return false, nil
		}
		return s.ready(), nil
	})
}

// project finds the app's project and environment, creating them when create is set.
func (dp *deployer) project(ctx context.Context, create bool) error {
	var list []struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	}
	if err := dp.api.Do(ctx, "GET", "/projects", nil, &list); err != nil {
		return err
	}
	for _, p := range list {
		if p.Name == dp.spec.Project {
			dp.proj = p.UUID
		}
	}
	if dp.proj == "" && !create {
		return failHint("apply the plan first", "Coolify has no project %s", dp.spec.Project)
	}
	if dp.proj == "" {
		dp.progress("deploy", "creating project %s", dp.spec.Project)
		var created struct {
			UUID string `json:"uuid"`
		}
		if err := dp.api.Do(ctx, "POST", "/projects", map[string]any{"name": dp.spec.Project, "description": "Managed by PaaSOut"}, &created); err != nil {
			return err
		}
		dp.proj = created.UUID
	}
	var env struct {
		ID int `json:"id"`
	}
	envPath := "/projects/" + dp.proj + "/" + url.PathEscape(dp.spec.Environment)
	err := dp.api.Do(ctx, "GET", envPath, nil, &env)
	if selfhosted.IsStatus(err, 404) && create {
		if err = dp.api.Do(ctx, "POST", "/projects/"+dp.proj+"/environments", map[string]any{"name": dp.spec.Environment}, nil); err == nil {
			err = dp.api.Do(ctx, "GET", envPath, nil, &env)
		}
	}
	dp.envID = env.ID
	return err
}

type coolifyDB struct {
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	EnvironmentID int    `json:"environment_id"`
	Status        string `json:"status"`
	InternalURL   string `json:"internal_db_url"`
	Image         string `json:"image"`
	// MySQLRootPassword is MYSQL_ROOT_PASSWORD (shown to tokens that can read secrets).
	MySQLRootPassword string `json:"mysql_root_password"`
	// Destination is the Docker network the database's container is on (StandaloneDocker).
	Destination *struct {
		Network string `json:"network"`
	} `json:"destination"`
}

// database reads one database's details: its connection values for the app's variables, and
// for Postgres and MySQL how a data copy reaches it (DBEndpoints). Coolify names the container
// after the database's uuid (the internal URL's host) and runs it on its destination's network
// ("coolify" for the localhost server). The Postgres user is the image's superuser
// (POSTGRES_USER); MySQL uses root (StartPostgresql.php, StartMysql.php in Coolify v4.7.10).
func (dp *deployer) database(ctx context.Context, db selfhosted.Database, uuid string) (coolifyDB, error) {
	var info coolifyDB
	if err := dp.api.Do(ctx, "GET", "/databases/"+uuid, nil, &info); err != nil {
		return info, err
	}
	if info.InternalURL == "" {
		return info, failHint("use a token with the root permission (or read:sensitive)", "Coolify didn't return database %s's connection URL", db.Name)
	}
	conn, err := selfhosted.ParseDBURL(info.InternalURL)
	if err != nil {
		return info, fail("database %s: %v", db.Name, err)
	}
	dp.red.Add(conn.Password, conn.URL, info.MySQLRootPassword)
	if dp.vals != nil {
		dp.vals.DBs[db.Binding] = conn
	}
	if db.Engine != model.EnginePostgres && db.Engine != model.EngineMySQL {
		return info, nil
	}
	ep := runtimes.DBEndpoint{Engine: db.Engine, Version: selfhosted.ImageVersion(db.Engine, info.Image), Network: "coolify",
		Host: conn.Host, Port: conn.Port, User: conn.User, Password: conn.Password, Database: conn.Database}
	if info.Destination != nil && info.Destination.Network != "" {
		ep.Network = info.Destination.Network
	}
	if db.Engine == model.EngineMySQL {
		if info.MySQLRootPassword == "" {
			return info, failHint("use a token with the root permission (or read:sensitive)", "Coolify didn't return database %s's root password", db.Name)
		}
		ep.User, ep.Password = "root", info.MySQLRootPassword
	}
	if ep.Port == "" {
		ep.Port = map[model.Engine]string{model.EnginePostgres: "5432", model.EngineMySQL: "3306"}[db.Engine]
	}
	dp.d.DBEndpoints[db.Binding] = ep
	return info, nil
}

func (dp *deployer) databases(ctx context.Context) error {
	if len(dp.spec.Databases) == 0 {
		return nil
	}
	var list []coolifyDB
	if err := dp.api.Do(ctx, "GET", "/databases", nil, &list); err != nil {
		return err
	}
	for _, db := range dp.spec.Databases {
		uuid, created := "", false
		for _, x := range list {
			if x.Name == db.Name && x.EnvironmentID == dp.envID {
				uuid = x.UUID
			}
		}
		if uuid == "" {
			dp.progress("deploy", "creating %s database %s", db.Engine, db.Name)
			var c struct {
				UUID string `json:"uuid"`
			}
			if err := dp.api.Do(ctx, "POST", "/databases/"+dbEndpoint(db.Engine), dbBody(db, dp.proj, dp.server, dp.spec.Environment), &c); err != nil {
				return err
			}
			uuid, created = c.UUID, true
		}
		info, err := dp.database(ctx, db, uuid)
		if err != nil {
			return err
		}
		if !created && !strings.HasPrefix(info.Status, "running") {
			dp.progress("deploy", "starting database %s", db.Name)
			if err := dp.api.Do(ctx, "POST", "/databases/"+uuid+"/start", nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// registryLogin logs the server's Docker in to private registries Coolify pulls images from.
func (dp *deployer) registryLogin(ctx context.Context) error {
	user, pw := dp.d.Settings["PAASOUT_REGISTRY_USER"], dp.d.Settings["PAASOUT_REGISTRY_PASSWORD"]
	if user == "" {
		return nil
	}
	seen := map[string]bool{}
	var s strings.Builder
	s.WriteString("set -e\n")
	for _, a := range dp.spec.Applications {
		if a.Image == "" {
			continue
		}
		host, _, _ := strings.Cut(a.Image, "/")
		if !strings.ContainsAny(host, ".:") || host == "docker.io" || seen[host] {
			continue
		}
		seen[host] = true
		fmt.Fprintf(&s, "printf '%%s' %s | docker login %s -u %s --password-stdin >/dev/null\n", selfhosted.Shq(pw), selfhosted.Shq(host), selfhosted.Shq(user))
	}
	if len(seen) == 0 {
		return nil
	}
	if _, err := selfhosted.Capture(ctx, dp.d.Server, s.String()); err != nil {
		return fail("logging in to the image registry on the server failed")
	}
	return nil
}

type coolifyApp struct {
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	EnvironmentID int    `json:"environment_id"`
	GitRepository string `json:"git_repository"`
}

// accessMatches reports whether an existing application was created with the same kind of git
// access: Coolify can't switch an application between a public clone and a deploy key by PATCH.
func accessMatches(x coolifyApp, acc gitAccess) bool {
	if x.GitRepository == "" {
		return true // an image app, or unknown: update in place
	}
	isSSH := strings.HasPrefix(x.GitRepository, "git@")
	return isSSH == (acc.Mode == "deploy-key")
}

func (dp *deployer) gitAccess(ctx context.Context, a *selfhosted.Application) (gitAccess, error) {
	token := dp.d.Settings["PAASOUT_GIT_TOKEN"]
	if a.Git == nil || token == "" {
		return gitAccess{Mode: "public"}, nil
	}
	if a.Git.Host != "github.com" {
		user := "git"
		switch {
		case strings.Contains(a.Git.Host, "gitlab"):
			user = "oauth2"
		case strings.Contains(a.Git.Host, "bitbucket"):
			user = "x-token-auth"
		}
		return gitAccess{Mode: "https", HTTPSUser: user, HTTPSPassword: token}, nil
	}
	// GitHub: Coolify uses a GitHub App or a deploy key for private repos. PaaSOut makes a
	// deploy key on the server, gives the private half to Coolify and the public half to GitHub.
	name := "paasout-" + dp.spec.App + "-" + selfhosted.Slug(a.Git.Repo)
	priv, pub, err := selfhosted.DeployKey(ctx, dp.d.Server, runtimes.AppDir(dp.spec.App)+"/keys/"+selfhosted.Slug(a.Git.Repo), name)
	if err != nil {
		return gitAccess{}, fail("%v", err)
	}
	dp.red.Add(priv)
	var keys []struct {
		UUID      string `json:"uuid"`
		Name      string `json:"name"`
		PublicKey string `json:"public_key"`
	}
	if err := dp.api.Do(ctx, "GET", "/security/keys", nil, &keys); err != nil {
		return gitAccess{}, err
	}
	id := ""
	for _, k := range keys {
		if k.Name == name {
			id = k.UUID
		}
	}
	if id == "" {
		var c struct {
			UUID string `json:"uuid"`
		}
		if err := dp.api.Do(ctx, "POST", "/security/keys", map[string]any{"name": name, "description": "Deploy key for " + a.Git.Repo + " (PaaSOut)", "private_key": priv}, &c); err != nil {
			return gitAccess{}, err
		}
		id = c.UUID
	}
	if err := selfhosted.AddGitHubDeployKey(ctx, dp.d.Server, token, a.Git.Repo, "Coolify on "+dp.d.Address+" ("+dp.spec.App+", PaaSOut)", pub); err != nil {
		return gitAccess{}, failHint("public key: "+pub, "%v", err)
	}
	return gitAccess{Mode: "deploy-key", PrivateKeyID: id}, nil
}

func (dp *deployer) applications(ctx context.Context) error {
	var list []coolifyApp
	if err := dp.api.Do(ctx, "GET", "/applications", nil, &list); err != nil {
		return err
	}
	resolveHost := func(h string) string {
		if h == selfhosted.PreviewPlaceholder {
			return selfhosted.PreviewDomain(dp.spec.App, dp.vals.IP)
		}
		return h
	}
	for _, a := range dp.spec.Applications {
		var existing *coolifyApp
		for i, x := range list {
			if x.Name == a.Name && x.EnvironmentID == dp.envID {
				dp.apps[a.Name] = x.UUID
				existing = &list[i]
			}
		}
		acc, err := dp.gitAccess(ctx, a)
		if err != nil {
			return err
		}
		if existing != nil && !accessMatches(*existing, acc) {
			// e.g. a private repo first applied without PAASOUT_GIT_TOKEN: recreate it with the
			// right kind of access (keeping its volumes), since a PATCH can't switch it.
			dp.progress("deploy", "recreating application %s to switch its git access", a.Name)
			if err := dp.api.Do(ctx, "DELETE", "/applications/"+existing.UUID+"?delete_volumes=false&delete_connected_networks=false", nil, nil); err != nil {
				return err
			}
			delete(dp.apps, a.Name)
		}
		body := appBody(a, domainList(a, resolveHost), hookCommand(dp.spec, a), acc)
		if uuid := dp.apps[a.Name]; uuid != "" {
			dp.progress("deploy", "updating application %s", a.Name)
			if err := dp.api.Do(ctx, "PATCH", "/applications/"+uuid, body, nil); err != nil {
				return err
			}
		} else {
			dp.progress("deploy", "creating application %s", a.Name)
			var c struct {
				UUID string `json:"uuid"`
			}
			if err := dp.api.Do(ctx, "POST", createPath(a, acc), createOnly(body, dp.proj, dp.server, dp.spec.Environment, acc, a), &c); err != nil {
				return err
			}
			dp.apps[a.Name] = c.UUID
		}
		vars, err := dp.vals.ResolveEnv(a, dp.d.AppEnv)
		if err != nil {
			return fail("%s: %v", a.Name, err)
		}
		if len(vars) > 0 {
			if err := dp.api.Do(ctx, "PATCH", "/applications/"+dp.apps[a.Name]+"/envs/bulk", envBody(vars), nil); err != nil {
				return err
			}
		}
		if err := dp.storages(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// storages mounts the application's volumes as Coolify persistent storages. A path that
// already has one is left as it is, so redeploys keep the data.
func (dp *deployer) storages(ctx context.Context, a *selfhosted.Application) error {
	if len(a.Volumes) == 0 {
		return nil
	}
	uuid := dp.apps[a.Name]
	var have struct {
		Persistent []struct {
			MountPath string `json:"mount_path"`
		} `json:"persistent_storages"`
	}
	if err := dp.api.Do(ctx, "GET", "/applications/"+uuid+"/storages", nil, &have); err != nil {
		return err
	}
	mounted := map[string]bool{}
	for _, p := range have.Persistent {
		mounted[p.MountPath] = true
	}
	for _, v := range a.Volumes {
		if mounted[v.Path] {
			continue
		}
		dp.progress("deploy", "mounting volume %s at %s in %s", v.Name, v.Path, a.Name)
		if err := dp.api.Do(ctx, "POST", "/applications/"+uuid+"/storages", storageBody(v), nil); err != nil {
			return err
		}
	}
	return nil
}

func (dp *deployer) tasks(ctx context.Context) error {
	byApp := map[string][]selfhosted.Task{}
	for _, t := range dp.spec.Tasks {
		byApp[t.RunsIn] = append(byApp[t.RunsIn], t)
	}
	for _, a := range dp.spec.Applications {
		ts := byApp[a.Name]
		if len(ts) == 0 {
			continue
		}
		uuid := dp.apps[a.Name]
		var list []struct {
			UUID string `json:"uuid"`
			Name string `json:"name"`
		}
		if err := dp.api.Do(ctx, "GET", "/applications/"+uuid+"/scheduled-tasks", nil, &list); err != nil {
			return err
		}
		for _, t := range ts {
			id := ""
			for _, x := range list {
				if x.Name == t.Name {
					id = x.UUID
				}
			}
			dp.progress("deploy", "scheduling %s (%s) in %s", t.Component, t.Schedule, a.Name)
			var err error
			if id == "" {
				err = dp.api.Do(ctx, "POST", "/applications/"+uuid+"/scheduled-tasks", taskBody(t), nil)
			} else {
				err = dp.api.Do(ctx, "PATCH", "/applications/"+uuid+"/scheduled-tasks/"+id, taskBody(t), nil)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

type deployment struct {
	DeploymentUUID string `json:"deployment_uuid"`
	ResourceUUID   string `json:"resource_uuid"`
	Message        string `json:"message"`
}

func (dp *deployer) deployAll(ctx context.Context) error {
	var uuids []string
	names := map[string]string{}
	for _, a := range dp.spec.Applications {
		uuids = append(uuids, dp.apps[a.Name])
		names[dp.apps[a.Name]] = a.Name
	}
	dp.progress("deploy", "building and starting %d application(s) in Coolify (this takes a few minutes the first time)", len(uuids))
	failed, err := dp.deploy(ctx, uuids, names)
	if err != nil {
		return err
	}
	// Coolify runs its health check inside the new container with curl or wget. When the image
	// has neither (a Go or Rust app built by Nixpacks, a distroless or slim image), the check
	// fails however healthy the app is: turn it off for those applications and deploy them
	// again. Every later apply tries the check again, so adding curl to the image brings it back.
	var retry []string
	for name, logs := range failed {
		if checkCantRun(logs) {
			retry = append(retry, name)
		}
	}
	if len(retry) > 0 {
		slices.Sort(retry)
		var again []string
		for _, name := range retry {
			fmt.Fprintf(dp.out, "%s: Coolify's health check runs curl or wget inside the container, and its image has neither. PaaSOut turns the check off for it and deploys again: new versions now replace old ones without waiting for the check. Check it with `paasout verify`; to keep Coolify's check, install curl in the image.\n", name)
			if err := dp.api.Do(ctx, "PATCH", "/applications/"+dp.apps[name], map[string]any{"health_check_enabled": false}, nil); err != nil {
				return err
			}
			again = append(again, dp.apps[name])
			delete(failed, name)
		}
		dp.progress("deploy", "deploying %s again without Coolify's health check", strings.Join(retry, ", "))
		more, err := dp.deploy(ctx, again, names)
		if err != nil {
			return err
		}
		maps.Copy(failed, more)
	}
	return deployFailed(failed)
}

// deploy starts a deployment of each application and waits for them; it returns the visible
// log of each one that failed, by application name.
func (dp *deployer) deploy(ctx context.Context, uuids []string, names map[string]string) (map[string]string, error) {
	path := "/deploy?uuid=" + strings.Join(uuids, ",") + "&force=false"
	var resp struct {
		Deployments []deployment `json:"deployments"`
	}
	err := dp.api.Do(ctx, "POST", path, nil, &resp)
	if selfhosted.IsStatus(err, 404, 405) {
		err = dp.api.Do(ctx, "GET", path, nil, &resp) // older Coolify
	}
	if err != nil {
		return nil, err
	}
	if len(resp.Deployments) == 0 {
		return nil, fail("Coolify started no deployment")
	}
	return dp.poll(ctx, resp.Deployments, names, "deployed")
}

// The shell's words when Coolify's health check finds neither curl nor wget in the container
// (dash, BusyBox and bash say it differently), or no shell at all (distroless, scratch).
var (
	curlMissing  = regexp.MustCompile(`curl: (command )?not found`)
	wgetMissing  = regexp.MustCompile(`wget: (command )?not found`)
	shellMissing = regexp.MustCompile(`exec: "/bin/sh": stat /bin/sh: no such file`)
)

// checkCantRun reports whether a failed deployment's log shows that Coolify's health check
// couldn't run in the container, rather than that the app answered badly.
func checkCantRun(logs string) bool {
	return (curlMissing.MatchString(logs) && wgetMissing.MatchString(logs)) || shellMissing.MatchString(logs)
}

// deployFailed is the error for the applications whose deployment failed, if any.
func deployFailed(failed map[string]string) error {
	if len(failed) == 0 {
		return nil
	}
	return failHint("read the build log above (or in Coolify's dashboard, Deployments), fix, and apply again", "Coolify couldn't deploy %s", strings.Join(slices.Sorted(maps.Keys(failed)), ", "))
}

// wait polls Coolify's deployments (a deploy or a restart) until each finishes; done is the
// word for a finished one ("deployed", "restarted").
func (dp *deployer) wait(ctx context.Context, deps []deployment, names map[string]string, done string) error {
	failed, err := dp.poll(ctx, deps, names, done)
	if err != nil {
		return err
	}
	return deployFailed(failed)
}

// poll waits for Coolify's deployments to finish, printing the end of the log of each one that
// fails, and returns those logs by application name.
func (dp *deployer) poll(ctx context.Context, deps []deployment, names map[string]string, done string) (map[string]string, error) {
	pending := map[string]deployment{}
	for _, dep := range deps {
		if dep.DeploymentUUID != "" {
			pending[dep.DeploymentUUID] = dep
		}
	}
	failed := map[string]string{}
	err := selfhosted.Poll(ctx, deployTimeout, "Coolify's deployments", func() (bool, error) {
		for id, dep := range pending {
			var st struct {
				Status string `json:"status"`
				Logs   string `json:"logs"`
			}
			if err := dp.api.Do(ctx, "GET", "/deployments/"+id, nil, &st); err != nil {
				return false, err
			}
			name := names[dep.ResourceUUID]
			switch {
			case st.Status == "finished":
				dp.progress("deploy", "%s is %s", name, done)
				delete(pending, id)
			case st.Status == "failed" || strings.HasPrefix(st.Status, "cancelled"):
				lines := visibleLog(st.Logs)
				dp.printLogs(name, lines)
				failed[name] = strings.Join(lines, "\n")
				delete(pending, id)
			}
		}
		return len(pending) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	return failed, nil
}

// visibleLog is the lines of a deployment's log that Coolify shows (its logs field is a JSON
// list of entries).
func visibleLog(raw string) []string {
	var entries []struct {
		Output string `json:"output"`
		Hidden bool   `json:"hidden"`
	}
	if json.Unmarshal([]byte(raw), &entries) != nil {
		return nil
	}
	var lines []string
	for _, e := range entries {
		if !e.Hidden {
			lines = append(lines, strings.Split(strings.TrimRight(e.Output, "\n"), "\n")...)
		}
	}
	return lines
}

// printLogs writes the end of a failed deployment's visible log, redacted.
func (dp *deployer) printLogs(name string, lines []string) {
	if lines == nil {
		return
	}
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	fmt.Fprintf(dp.out, "--- %s: end of Coolify's deployment log\n", name)
	for _, l := range lines {
		fmt.Fprintln(dp.out, l)
	}
}
