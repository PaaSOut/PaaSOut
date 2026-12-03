package dokploy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted/fake"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/sources/digitalocean"
)

func load(t *testing.T, fixture string) *model.App {
	t.Helper()
	p := filepath.Join("..", "..", "..", "testdata", "digitalocean", fixture)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	app, err := digitalocean.ParseSpec(data, p)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func generate(t *testing.T, fixture string) *runtimes.Bundle {
	t.Helper()
	b, err := Runtime{}.Generate(load(t, fixture), runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestContract(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml"} {
		adaptertest.Runtime(t, Runtime{}, load(t, fx))
	}
}

func TestBodies(t *testing.T) {
	s := selfhosted.ReadRecord(generate(t, "laravel-multi.yaml"), RecordFile).Spec
	web := s.Application("acme-shop-web")
	if b := buildBody(web, "id"); b["buildType"] != "dockerfile" || b["dockerfile"] != ".do/Dockerfile" || b["dockerContextPath"] != "." {
		t.Errorf("build %v", b)
	}
	if b := gitBody(web, "id", web.Git.URL, ""); b["customGitBuildPath"] != "/" || b["customGitBranch"] != "main" || b["customGitSSHKeyId"] != nil {
		t.Errorf("git %v", b)
	}
	q := updateBody(s.Application("acme-shop-queue"), "id")
	if q["command"] != "sh" || fmt.Sprint(q["args"]) != "[-c php artisan queue:work --tries=3]" {
		t.Errorf("worker %v", q)
	}
	n := selfhosted.ReadRecord(generate(t, "node-buildpack.yaml"), RecordFile).Spec
	api := n.Application("notes-api")
	if b := buildBody(api, "id"); b["buildType"] != "nixpacks" {
		t.Errorf("build %v", b)
	}
	if b := gitBody(api, "id", api.Git.URL, ""); b["customGitBuildPath"] != "/api" {
		t.Errorf("git %v", b)
	}
	env, args := envStrings(api, []selfhosted.ResolvedEnv{{Key: "A", Value: "1", Runtime: true}, {Key: "B", Value: "2", Build: true}})
	if len(env) != 4 || len(args) != 0 || env[2].Key != "NIXPACKS_BUILD_CMD" || env[3].Value != "npm start" {
		t.Errorf("env %v args %v", env, args)
	}
	front := n.Application("notes-frontend")
	if b := buildBody(front, "id"); b["publishDirectory"] != "dist" || b["isStaticSpa"] != true {
		t.Errorf("static %v", b)
	}
	if d := domainBody(api.Domains[0], "h", 3000, "id"); d["path"] != "/api" || d["stripPath"] != true || d["port"] != 3000 {
		t.Errorf("domain %v", d)
	}
	if got := dbURL(model.EnginePostgres, "notes-db-abc", "app", "pw", "app"); got != "postgresql://app:pw@notes-db-abc:5432/app" {
		t.Error(got)
	}
}

func TestDotEnvRoundTrip(t *testing.T) {
	vars := []selfhosted.ResolvedEnv{{Key: "A", Value: "plain"}, {Key: "B", Value: "costs $5 # not a comment"}, {Key: "C", Value: `it's "quoted"`}, {Key: "D", Value: "two\nlines"}}
	s, err := selfhosted.DotEnv(vars)
	if err != nil {
		t.Fatal(err)
	}
	got, err := secrets.ParseEnv(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "C=`it's \"quoted\"`\n") {
		t.Errorf("a value with both quotes must use backticks (dotenv reads them): %q", s)
	}
	for _, v := range vars[:2] {
		if got[v.Key] != v.Value {
			t.Errorf("%s: %q != %q (file %q)", v.Key, got[v.Key], v.Value, s)
		}
	}
}

func TestPlanServer(t *testing.T) {
	b := generate(t, "node-buildpack.yaml")
	ids := func(p runtimes.ServerPlan) string {
		var out []string
		for _, a := range p.Actions {
			out = append(out, a.ID)
		}
		return strings.Join(out, ",")
	}
	blockers := func(p runtimes.ServerPlan) (n int) {
		for _, f := range p.Findings {
			if f.Severity == gotchas.Blocker {
				n++
			}
		}
		return n
	}
	fresh := Runtime{}.PlanServer(runtimes.ServerState{New: true, Bundle: b, Settings: map[string]bool{}})
	if ids(fresh) != "install-dokploy,dokploy-key,upload,deploy" || blockers(fresh) != 0 {
		t.Errorf("fresh: %s %+v", ids(fresh), fresh.Findings)
	}
	installed := Runtime{}.PlanServer(runtimes.ServerState{Bundle: b, Settings: map[string]bool{"DOKPLOY_API_KEY": true},
		Facts: &runtimes.Facts{Port80: "docker-proxy", Markers: map[string]bool{"dokploy": true}}})
	if ids(installed) != "upload,deploy" || blockers(installed) != 0 {
		t.Errorf("installed: %s %+v", ids(installed), installed.Findings)
	}
	for _, f := range []*runtimes.Facts{{Markers: map[string]bool{"edge": true}}, {Markers: map[string]bool{"coolify": true}}, {Port443: "caddy"}} {
		if blockers(Runtime{}.PlanServer(runtimes.ServerState{Bundle: b, Facts: f, Settings: map[string]bool{}})) == 0 {
			t.Errorf("no blocker for %+v", f)
		}
	}
}

// ---- a fake Dokploy API ----

type fakeDokploy struct {
	mu       sync.Mutex
	calls    []string
	bodies   map[string][]map[string]any
	admin    bool
	projects []map[string]any
	apps     map[string]map[string]any
	dbs      map[string]map[string]any
	domains  map[string][]map[string]any
	scheds   map[string][]map[string]any
	deps     map[string][]map[string]any
	keys     []map[string]any
	ghKeys   int
	n        int
}

func (f *fakeDokploy) id(p string) string { f.n++; return fmt.Sprintf("%s%d", p, f.n) }

func (f *fakeDokploy) env() map[string]any {
	return f.projects[0]["environments"].([]any)[0].(map[string]any)
}

func (f *fakeDokploy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	route := strings.TrimPrefix(r.URL.Path, "/api/")
	f.calls = append(f.calls, r.Method+" "+route)
	f.bodies[route] = append(f.bodies[route], body)
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	q := r.URL.Query()
	if strings.HasPrefix(r.URL.Path, "/github/") {
		if r.Method == "POST" {
			f.ghKeys++
			reply(201, map[string]any{})
		} else if f.ghKeys > 0 {
			reply(200, []map[string]any{{"key": "ssh-ed25519 AAAAfakepublickey"}})
		} else {
			reply(200, []any{})
		}
		return
	}
	switch route {
	case "settings.health":
		reply(200, map[string]any{"status": "ok"})
		return
	case "auth/sign-up/email":
		if f.admin {
			reply(400, map[string]any{"message": "Admin is already created"})
			return
		}
		if !strings.HasPrefix(fmt.Sprint(body["password"]), "Pa") {
			reply(400, map[string]any{"message": "weak"})
			return
		}
		f.admin = true
		http.SetCookie(w, &http.Cookie{Name: "better-auth.session_token", Value: "sess", Path: "/"})
		reply(200, map[string]any{"token": "sess"})
		return
	}
	if c, _ := r.Cookie("better-auth.session_token"); c == nil && r.Header.Get("x-api-key") != "dokploykeyvalue123" {
		reply(401, map[string]any{"message": "Unauthorized"})
		return
	}
	switch {
	case route == "organization.all":
		reply(200, []map[string]any{{"id": "org1"}})
	case route == "user.createApiKey":
		if fmt.Sprint(body["metadata"]) != "map[organizationId:org1]" || body["rateLimitEnabled"] != false {
			reply(400, map[string]any{"message": "metadata"})
			return
		}
		reply(200, map[string]any{"id": "k1", "key": "dokploykeyvalue123"})
	case route == "project.all":
		reply(200, f.projects)
	case route == "project.create":
		f.projects = append(f.projects, map[string]any{"projectId": "p1", "name": body["name"], "environments": []any{
			map[string]any{"environmentId": "env1", "name": "production", "isDefault": true, "applications": []any{}, "postgres": []any{}, "redis": []any{}, "mysql": []any{}, "mongo": []any{}}}})
		reply(200, map[string]any{"project": map[string]any{"projectId": "p1"}, "environment": map[string]any{"environmentId": "env1"}})
	case route == "application.create":
		if body["environmentId"] != "env1" {
			reply(400, map[string]any{"message": "env"})
			return
		}
		id := f.id("app")
		a := map[string]any{"applicationId": id, "name": body["name"], "appName": fmt.Sprint(body["appName"]) + "-x1y2z3"}
		f.apps[id] = a
		e := f.env()
		e["applications"] = append(e["applications"].([]any), map[string]any{"applicationId": id, "name": body["name"]})
		reply(200, a)
	case route == "application.one":
		reply(200, f.apps[q.Get("applicationId")])
	case strings.HasPrefix(route, "application.save") || route == "application.update":
		if _, ok := f.apps[fmt.Sprint(body["applicationId"])]; !ok {
			reply(404, map[string]any{"message": "no app"})
			return
		}
		if route == "application.saveEnvironment" {
			f.apps[fmt.Sprint(body["applicationId"])]["env"] = body["env"]
		}
		reply(200, true)
	case route == "application.reload":
		a, ok := f.apps[fmt.Sprint(body["applicationId"])]
		if !ok || a["appName"] != body["appName"] {
			reply(400, map[string]any{"message": "reload needs the application's id and appName"})
			return
		}
		reply(200, true)
	case strings.HasSuffix(route, ".create") && (strings.HasPrefix(route, "postgres") || strings.HasPrefix(route, "redis") || strings.HasPrefix(route, "mysql")):
		kind := strings.TrimSuffix(route, ".create")
		id := f.id(kind)
		d := map[string]any{kind + "Id": id, "name": body["name"], "appName": fmt.Sprint(body["name"]) + "-abc", "databaseUser": body["databaseUser"],
			"databasePassword": body["databasePassword"], "databaseName": body["databaseName"], "applicationStatus": "idle",
			"dockerImage": body["dockerImage"], "databaseRootPassword": body["databaseRootPassword"]}
		f.dbs[id] = d
		e := f.env()
		e[kind] = append(e[kind].([]any), map[string]any{kind + "Id": id, "name": body["name"]})
		reply(200, d)
	case strings.HasSuffix(route, ".one"):
		for _, d := range f.dbs {
			for k, v := range q {
				if d[k] == v[0] {
					reply(200, d)
					return
				}
			}
		}
		reply(404, map[string]any{"message": "no db"})
	case strings.HasSuffix(route, ".deploy") && !strings.HasPrefix(route, "application"):
		for _, d := range f.dbs {
			d["applicationStatus"] = "done"
		}
		reply(200, true)
	case route == "mounts.create": // fields from Dokploy v0.31.7's openapi.json; application.one lists them as mounts
		a, ok := f.apps[fmt.Sprint(body["serviceId"])]
		for k := range body {
			ok = ok && strings.Contains(" type hostPath volumeName content mountPath filePath serviceType serviceId ", " "+k+" ")
		}
		if !ok || body["type"] != "volume" || body["serviceType"] != "application" || body["volumeName"] == nil || body["mountPath"] == nil {
			reply(400, map[string]any{"message": "bad mount"})
			return
		}
		ms, _ := a["mounts"].([]any)
		a["mounts"] = append(ms, map[string]any{"mountId": f.id("mnt"), "type": "volume", "volumeName": body["volumeName"], "mountPath": body["mountPath"]})
		reply(200, true)
	case route == "domain.byApplicationId":
		reply(200, f.domains[q.Get("applicationId")])
	case route == "domain.create":
		app := fmt.Sprint(body["applicationId"])
		f.domains[app] = append(f.domains[app], map[string]any{"domainId": f.id("dom"), "host": body["host"], "path": body["path"]})
		reply(200, body)
	case route == "domain.update":
		reply(200, body)
	case route == "schedule.list":
		reply(200, f.scheds[q.Get("id")])
	case route == "schedule.create":
		app := fmt.Sprint(body["applicationId"])
		f.scheds[app] = append(f.scheds[app], map[string]any{"scheduleId": f.id("sch"), "name": body["name"]})
		reply(200, body)
	case route == "schedule.update":
		reply(200, body)
	case route == "sshKey.all":
		reply(200, f.keys)
	case route == "sshKey.create":
		f.keys = append(f.keys, map[string]any{"sshKeyId": f.id("ssh"), "name": body["name"]})
		reply(200, true)
	case route == "deployment.all":
		list := f.deps[q.Get("applicationId")]
		for _, d := range list {
			d["status"] = "done" // finished by the next poll
		}
		reply(200, list)
	case route == "application.deploy":
		app := fmt.Sprint(body["applicationId"])
		f.deps[app] = append([]map[string]any{{"deploymentId": f.id("dep"), "status": "running"}}, f.deps[app]...)
		reply(200, true)
	default:
		reply(404, map[string]any{"message": "no route " + route})
	}
}

func (f *fakeDokploy) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// Volumes become Dokploy volume mounts once: a redeploy leaves them (and their data) alone, and
// a volume two applications share has one name.
func TestVolumesAgainstFakeDokploy(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	fd := &fakeDokploy{bodies: map[string][]map[string]any{}, apps: map[string]map[string]any{}, dbs: map[string]map[string]any{},
		domains: map[string][]map[string]any{}, scheds: map[string][]map[string]any{}, deps: map[string][]map[string]any{}}
	ts := httptest.NewServer(fd)
	defer ts.Close()
	b := adaptertest.Runtime(t, Runtime{}, adaptertest.VolumesApp())
	srv := fake.New()
	sessionJar = filepath.Join(t.TempDir(), "session")
	var log bytes.Buffer
	for range 2 {
		if err := (Runtime{}).Deploy(context.Background(), &runtimes.Deployment{Server: srv, Bundle: b, Settings: map[string]string{"DOKPLOY_URL": ts.URL},
			Address: "203.0.113.10", Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) }, Output: &log}); err != nil {
			t.Fatalf("deploy: %v\n%s", err, log.String())
		}
	}
	got := map[string][]string{}
	for _, a := range fd.apps {
		ms, _ := a["mounts"].([]any)
		for _, m := range ms {
			mm := m.(map[string]any)
			got[a["name"].(string)] = append(got[a["name"].(string)], mm["volumeName"].(string)+":"+mm["mountPath"].(string))
		}
	}
	if strings.Join(got["acme-shop-web"], ",") != "acme-shop--uploads:/app/uploads,acme-shop--acme-db:/data" || strings.Join(got["acme-shop-worker"], ",") != "acme-shop--uploads:/app/uploads" {
		t.Errorf("mounts: %v\n%s", got, log.String())
	}
}

func TestDeployAgainstFakeDokploy(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml"} {
		t.Run(fx, func(t *testing.T) {
			fd := &fakeDokploy{bodies: map[string][]map[string]any{}, apps: map[string]map[string]any{}, dbs: map[string]map[string]any{},
				domains: map[string][]map[string]any{}, scheds: map[string][]map[string]any{}, deps: map[string][]map[string]any{}}
			ts := httptest.NewServer(fd)
			defer ts.Close()
			selfhosted.GitHubAPI = ts.URL + "/github"
			b := generate(t, fx)
			srv := fake.New()
			jar := filepath.Join(t.TempDir(), "session")
			sessionJar = jar
			installs := 0
			var hooks []string
			srv.Handle = func(script string, out io.Writer) error {
				switch {
				case strings.Contains(script, "/etc/dokploy ] && echo PAASOUT_INSTALLED"):
					if installs > 0 {
						fmt.Fprintln(out, "PAASOUT_INSTALLED=1")
					}
				case strings.Contains(script, "dokploy-install.sh"):
					installs++
				case strings.Contains(script, "docker exec"):
					hooks = append(hooks, script)
					fmt.Fprintln(out, "Migrated.")
				}
				return nil
			}
			appEnv := map[string]string{}
			for i, k := range b.SecretKeys {
				appEnv[k] = fmt.Sprintf("secret-value-%d-%s", i, k)
			}
			settings := map[string]string{"DOKPLOY_URL": ts.URL}
			if fx == "node-buildpack.yaml" {
				settings["PAASOUT_GIT_TOKEN"] = "ghp_gittokenvalue"
			}
			var log bytes.Buffer
			run := func() {
				err := Runtime{}.Deploy(context.Background(), &runtimes.Deployment{
					Server: srv, Bundle: b, AppEnv: appEnv, Settings: settings, Address: "203.0.113.10",
					Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) }, Output: &log,
				})
				if err != nil {
					t.Fatalf("deploy: %v\n%s\n%v", err, log.String(), fd.calls)
				}
			}
			run()
			run()
			spec := selfhosted.ReadRecord(b, RecordFile).Spec
			if installs != 1 || string(srv.Files[KeyPath]) != "dokploykeyvalue123\n" || srv.Modes[AdminPath] != 0o600 {
				t.Errorf("installs %d, key %q", installs, srv.Files[KeyPath])
			}
			if fd.count("POST project.create") != 1 || fd.count("POST application.create") != len(spec.Applications) || fd.count("POST auth/sign-up/email") != 1 {
				t.Errorf("calls %v", fd.calls)
			}
			if fd.count("POST application.deploy") != 2*len(spec.Applications) {
				t.Errorf("%d deploys", fd.count("POST application.deploy"))
			}
			if fd.count("POST domain.create") != fd.count("POST domain.update") {
				t.Errorf("domains: %d created, %d updated (want the same: created once, updated on the rerun)", fd.count("POST domain.create"), fd.count("POST domain.update"))
			}
			if _, ok := srv.Files[runtimes.ManifestPath(spec.App)]; !ok {
				t.Error("no manifest on the server")
			}
			for _, v := range appEnv {
				if strings.Contains(log.String(), v) {
					t.Errorf("secret value in output:\n%s", log.String())
				}
			}
			for _, v := range []string{"dokploykeyvalue123", "ghp_gittokenvalue", "fakeprivatekeymaterial"} {
				if strings.Contains(log.String(), v) {
					t.Errorf("%s in output", v)
				}
			}
			if fx == "laravel-multi.yaml" {
				if len(hooks) != 2 || !strings.Contains(hooks[0], "acme-shop-web-x1y2z3") || !strings.Contains(hooks[0], "php artisan migrate --force") {
					t.Errorf("hooks %v", hooks)
				}
				for _, a := range fd.apps {
					if a["name"] == "acme-shop-web" && !strings.Contains(fmt.Sprint(a["env"]), "PRICE_NOTE='costs $5 a month'") {
						t.Errorf("env %v", a["env"])
					}
				}
			} else {
				var api map[string]any
				for _, a := range fd.apps {
					if a["name"] == "notes-api" {
						api = a
					}
				}
				env := fmt.Sprint(api["env"])
				if !strings.Contains(env, "DATABASE_URL=postgresql://app:") || !strings.Contains(env, "@notes-db-abc:5432/app") ||
					!strings.Contains(env, "PUBLIC_URL=https://notes.203.0.113.10.sslip.io") || !strings.Contains(env, "MYSTERY=secret-value-") {
					t.Errorf("env %s", env)
				}
				if fd.count("POST postgres.create") != 1 || fd.count("POST postgres.deploy") != 1 || fd.count("POST schedule.create") != 1 || fd.count("POST schedule.update") != 1 {
					t.Errorf("calls %v", fd.calls)
				}
				git := fd.bodies["application.saveGitProvider"][0]
				if git["customGitUrl"] != "git@github.com:acme/notes.git" || git["customGitSSHKeyId"] == nil || fd.ghKeys != 1 || len(fd.keys) != 1 {
					t.Errorf("private repo: %v, github keys %d", git, fd.ghKeys)
				}
			}
		})
	}
}

// movedApp is an app whose MySQL database (reached through DB_HOST-style variables) is moved
// onto the server, as `--databases move` does.
func movedApp(t *testing.T) *model.App {
	t.Helper()
	spec := `name: blog
services:
  - name: web
    image: { registry_type: DOCKER_HUB, repository: nginx, tag: 1.27-alpine }
    http_port: 80
envs:
  - { key: DB_CONNECTION, value: mysql }
  - { key: DB_HOST, type: SECRET }
  - { key: DB_PASSWORD, type: SECRET }
`
	app, err := digitalocean.ParseSpec([]byte(spec), "blog.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if dbenv.Infer(app, map[string]string{"DB_HOST": "db-mysql-acme.example.com", "DB_PORT": "25060"}) == nil {
		t.Fatal("no database inferred")
	}
	dbenv.Move(app)
	return app
}

func TestDataMoveAgainstFakeDokploy(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	if !(Runtime{}).Info().DataMove {
		t.Error("DataMove off")
	}
	blog, err := Runtime{}.Generate(movedApp(t), runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []*runtimes.Bundle{generate(t, "node-buildpack.yaml"), blog} {
		fd := &fakeDokploy{bodies: map[string][]map[string]any{}, apps: map[string]map[string]any{}, dbs: map[string]map[string]any{},
			domains: map[string][]map[string]any{}, scheds: map[string][]map[string]any{}, deps: map[string][]map[string]any{}}
		ts := httptest.NewServer(fd)
		selfhosted.GitHubAPI = ts.URL + "/github"
		sessionJar = filepath.Join(t.TempDir(), "session")
		srv := fake.New()
		srv.Handle = func(script string, out io.Writer) error {
			if strings.Contains(script, "/etc/dokploy ] && echo PAASOUT_INSTALLED") {
				fmt.Fprintln(out, "PAASOUT_INSTALLED=1")
			}
			return nil
		}
		appEnv := map[string]string{}
		for _, k := range b.SecretKeys {
			appEnv[k] = "secret-value-" + k
		}
		var log bytes.Buffer
		var added []string
		d := &runtimes.Deployment{Server: srv, Bundle: b, AppEnv: appEnv, Settings: map[string]string{"DOKPLOY_URL": ts.URL}, Address: "203.0.113.10",
			Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) }, Output: &log,
			AddSecret: func(v ...string) { added = append(added, v...) }}
		if err := (Runtime{}).Deploy(context.Background(), d); err != nil {
			t.Fatalf("deploy: %v\n%s", err, log.String())
		}
		var db map[string]any
		for _, x := range fd.dbs {
			db = x
		}
		pw := fmt.Sprint(db["databasePassword"])
		want := runtimes.DBEndpoint{Engine: model.EnginePostgres, Version: "16", Network: "dokploy-network", Host: "notes-db-abc", Port: "5432",
			User: "app", Password: pw, Database: "app"}
		if b == blog {
			want = runtimes.DBEndpoint{Engine: model.EngineMySQL, Version: "8.4", Network: "dokploy-network", Host: "blog-db-abc", Port: "3306",
				User: "root", Password: fmt.Sprint(db["databaseRootPassword"]), Database: "app"}
			// The app's rewired variables resolve to the new database.
			var env string
			for _, a := range fd.apps {
				env = fmt.Sprint(a["env"])
			}
			for _, v := range []string{"DB_HOST=blog-db-abc", "DB_PORT=3306", "DB_DATABASE=app", "DB_USERNAME=app", "DB_PASSWORD=" + pw} {
				if !strings.Contains(env, v) {
					t.Errorf("blog's variables lack %s: %s", v, env)
				}
			}
		}
		if d.DBEndpoints["db"] != want || want.Password == "" || !strings.Contains(strings.Join(added, " "), want.Password) {
			t.Errorf("%s: deploy reported %+v, want %+v", b.App, d.DBEndpoints, want)
		}
		// Cutover finds them again with the key PaaSOut kept (no settings), changing nothing.
		fd.mu.Lock()
		fd.calls = nil
		fd.mu.Unlock()
		for i := 0; i < 2; i++ {
			again := &runtimes.Deployment{Server: srv, Bundle: b, Settings: map[string]string{"DOKPLOY_URL": ts.URL}, Output: &log}
			if err := (Runtime{}).FindDatabases(context.Background(), again); err != nil || again.DBEndpoints["db"] != want {
				t.Errorf("%s: find %d: %+v %v", b.App, i, again.DBEndpoints, err)
			}
		}
		for _, c := range fd.snapshot() {
			if strings.HasPrefix(c, "POST") {
				t.Errorf("FindDatabases changed something: %s", c)
			}
		}
		if err := (Runtime{}).Restart(context.Background(), &runtimes.Deployment{Server: srv, Bundle: b, Settings: map[string]string{"DOKPLOY_URL": ts.URL}, Output: &log}); err != nil {
			t.Fatal(err)
		}
		spec := selfhosted.ReadRecord(b, RecordFile).Spec
		if fd.count("POST application.reload") != len(spec.Applications) || fd.count("POST application.deploy") != 0 {
			t.Errorf("%s: calls %v", b.App, fd.calls)
		}
		for _, v := range append([]string{"dokploykeyvalue123"}, added...) {
			if len(v) >= 6 && strings.Contains(log.String(), v) {
				t.Errorf("a secret reached the output:\n%s", log.String())
			}
		}
		ts.Close()
	}
}

// snapshot returns the calls so far, under the lock the fake server holds while serving.
func (f *fakeDokploy) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}
