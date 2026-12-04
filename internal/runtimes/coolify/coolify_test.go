package coolify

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

	"github.com/paasout/paasout/internal/adaptertest"
	"github.com/paasout/paasout/internal/dbenv"
	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
	"github.com/paasout/paasout/internal/runtimes/selfhosted/fake"
	"github.com/paasout/paasout/internal/sources/digitalocean"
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

func record(t *testing.T, b *runtimes.Bundle) *selfhosted.Record {
	t.Helper()
	r := selfhosted.ReadRecord(b, RecordFile)
	if r == nil {
		t.Fatal("no record")
	}
	return r
}

func TestContract(t *testing.T) {
	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml"} {
		adaptertest.Runtime(t, Runtime{}, load(t, fx))
	}
}

func TestLaravelSpec(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
	s := record(t, b).Spec
	if len(s.Applications) != 3 || s.Project != "acme-shop" {
		t.Fatalf("applications %d project %s", len(s.Applications), s.Project)
	}
	web := s.Application("acme-shop-web")
	body := appBody(web, domainList(web, func(h string) string { return h }), hookCommand(s, web), gitAccess{Mode: "public"})
	if body["build_pack"] != "dockerfile" || body["dockerfile_location"] != "/.do/Dockerfile" || body["base_directory"] != "/" || body["ports_exposes"] != "8080" {
		t.Errorf("web body %v", body)
	}
	if body["post_deployment_command"] != "php artisan migrate --force" || body["health_check_path"] != "/up" {
		t.Errorf("hook or health missing: %v", body)
	}
	if body["domains"] != "https://shop.example.com,https://"+selfhosted.PreviewPlaceholder {
		t.Errorf("domains %v", body["domains"])
	}
	q := s.Application("acme-shop-queue")
	qb := appBody(q, "", "", gitAccess{Mode: "public"})
	if qb["custom_docker_run_options"] != `--entrypoint 'sh -c "php artisan queue:work --tries=3"'` {
		t.Errorf("worker command: %v", qb["custom_docker_run_options"])
	}
	sch := appBody(s.Application("acme-shop-scheduler"), "", "", gitAccess{Mode: "public"})
	if got := sch["custom_docker_run_options"].(string); !strings.Contains(got, "base64 -d") || !shellSafe.MatchString(got) {
		t.Errorf("a command with quotes must be encoded: %v", got)
	}
	if !strings.Contains(string(file(t, b, RecordFile)), `"value": "costs $5 a month"`) {
		t.Error("literal $ not kept")
	}
	if strings.Contains(string(file(t, b, RecordFile)), "EV[1:abc:def]") {
		t.Error("a secret value reached the record")
	}
	if len(b.SecretKeys) != 4 {
		t.Errorf("secret keys %v", b.SecretKeys)
	}
	var pre, push bool
	for _, p := range s.Problems {
		pre = pre || strings.Contains(p.Title, "runs after the new version starts")
		push = push || strings.Contains(p.Title, "deploys on push")
	}
	if !pre || !push {
		t.Errorf("problems %+v", s.Problems)
	}
}

func TestNodeSpec(t *testing.T) {
	s := record(t, generate(t, "node-buildpack.yaml")).Spec
	api := s.Application("notes-api")
	if !api.Buildpack() || api.Replicas != 2 || len(api.Domains) != 1 || api.Domains[0].Path != "/api" || !api.Domains[0].StripPrefix {
		t.Errorf("api %+v", api)
	}
	body := appBody(api, "", "", gitAccess{Mode: "public"})
	if body["build_pack"] != "nixpacks" || body["start_command"] != "npm start" || body["base_directory"] != "/api" {
		t.Errorf("api body %v", body)
	}
	front := s.Application("notes-frontend")
	fb := appBody(front, "", "", gitAccess{Mode: "public"})
	if fb["is_static"] != true || fb["publish_directory"] != "/dist" || fb["is_spa"] != true {
		t.Errorf("static body %v", fb)
	}
	if len(s.Tasks) != 1 || s.Tasks[0].RunsIn != "notes-api" || s.Tasks[0].Schedule != "0 3 * * *" {
		t.Errorf("tasks %+v", s.Tasks)
	}
	if len(s.Databases) != 1 || s.Databases[0].Engine != model.EnginePostgres {
		t.Errorf("dbs %+v", s.Databases)
	}
	var dburl, mystery bool
	for _, e := range api.Env {
		dburl = dburl || (e.Key == "DATABASE_URL" && e.Value == selfhosted.DBPlaceholder("db", "url"))
		mystery = mystery || (e.Key == "MYSTERY" && e.Secret)
	}
	if !dburl || !mystery {
		t.Errorf("env %+v", api.Env)
	}
	if b := dbBody(s.Databases[0], "p", "s", "production"); b["image"] != "postgres:16-alpine" || b["postgres_db"] != "app" {
		t.Errorf("db body %v", b)
	}
}

func TestPlanServer(t *testing.T) {
	b := generate(t, "laravel-multi.yaml")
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
	if ids(fresh) != "install-coolify,coolify-token,upload,deploy" || blockers(fresh) != 0 {
		t.Errorf("fresh: %s %+v", ids(fresh), fresh.Findings)
	}
	installed := Runtime{}.PlanServer(runtimes.ServerState{Bundle: b, Settings: map[string]bool{"COOLIFY_API_TOKEN": true},
		Facts: &runtimes.Facts{MemoryMB: 4096, Port80: "docker-proxy", Port443: "docker-proxy", Markers: map[string]bool{"coolify": true}}})
	if ids(installed) != "upload,deploy" || blockers(installed) != 0 {
		t.Errorf("installed: %s %+v", ids(installed), installed.Findings)
	}
	for _, f := range []*runtimes.Facts{
		{Markers: map[string]bool{"edge": true}},
		{Markers: map[string]bool{"dokploy": true}},
		{Port80: "nginx", Markers: map[string]bool{}},
	} {
		p := Runtime{}.PlanServer(runtimes.ServerState{Bundle: b, Facts: f, Settings: map[string]bool{}})
		if blockers(p) == 0 {
			t.Errorf("no blocker for %+v", f)
		}
	}
}

func file(t *testing.T, b *runtimes.Bundle, path string) []byte {
	t.Helper()
	for _, f := range b.Files {
		if f.Path == path {
			return f.Content
		}
	}
	t.Fatalf("no %s", path)
	return nil
}

// ---- a fake Coolify API ----

type call struct {
	Method, Path string
	Body         map[string]any
}

type fakeCoolify struct {
	t        *testing.T
	mu       sync.Mutex
	calls    []call
	projects []map[string]any
	apps     []map[string]any
	dbs      []map[string]any
	keys     []map[string]any
	envs     map[string]map[string]string
	tasks    map[string][]map[string]any
	storages map[string][]map[string]any
	deploys  map[string]int
	// depApp is each deployment's application uuid; health each application's
	// health_check_enabled; failLogs, by application name, the log of a deployment that fails
	// (with the health check on, if noCheckTool).
	depApp      map[string]string
	health      map[string]bool
	failLogs    map[string]string
	noCheckTool bool
	ghKeys      int
	n           int
}

// Allowed request fields, from Coolify v4.7.10's ApplicationsController.
var createFields = strings.Fields(`project_uuid environment_name environment_uuid server_uuid destination_uuid type name description is_static is_spa
 is_auto_deploy_enabled is_force_https_enabled is_preview_deployments_enabled domains git_repository git_branch git_commit_sha
 git_https_username git_https_password private_key_uuid docker_registry_image_name docker_registry_image_tag build_pack install_command
 build_command start_command ports_exposes ports_mappings custom_network_aliases base_directory publish_directory health_check_enabled
 health_check_path health_check_port health_check_host health_check_method health_check_return_code health_check_scheme
 health_check_response_text health_check_interval health_check_timeout health_check_retries health_check_start_period limits_memory
 custom_docker_run_options post_deployment_command pre_deployment_command instant_deploy dockerfile_location autogenerate_domain
 is_stripprefix_enabled`)

func (f *fakeCoolify) id(prefix string) string {
	f.n++
	return fmt.Sprintf("%s%d", prefix, f.n)
}

func (f *fakeCoolify) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	f.calls = append(f.calls, call{r.Method, path, body})
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if strings.HasPrefix(r.URL.Path, "/github/") {
		if r.Header.Get("Authorization") != "Bearer ghp_gittokenvalue" {
			reply(401, map[string]any{"message": "bad"})
			return
		}
		if r.Method == "POST" {
			f.ghKeys++
			reply(201, map[string]any{"id": 1})
			return
		}
		if f.ghKeys > 0 {
			reply(200, []map[string]any{{"key": "ssh-ed25519 AAAAfakepublickey"}})
			return
		}
		reply(200, []any{})
		return
	}
	if r.Header.Get("Authorization") != "Bearer 1|coolifytokenvalue" {
		reply(401, map[string]any{"message": "Unauthenticated."})
		return
	}
	seg := strings.Split(strings.Trim(path, "/"), "/")
	allowed := map[string]bool{}
	for _, k := range createFields {
		allowed[k] = true
	}
	checkFields := func() bool {
		for k := range body {
			if !allowed[k] {
				reply(422, map[string]any{"message": "Validation failed.", "errors": map[string]any{k: "This field is not allowed."}})
				return false
			}
		}
		return true
	}
	switch {
	case r.Method == "GET" && path == "/version":
		_, _ = w.Write([]byte("4.7.10"))
	case r.Method == "GET" && path == "/servers":
		reply(200, []map[string]any{{"id": 0, "uuid": "srv0", "name": "localhost", "ip": "host.docker.internal", "settings": map[string]any{"is_reachable": true, "is_usable": true}}})
	case r.Method == "GET" && path == "/projects":
		reply(200, f.projects)
	case r.Method == "POST" && path == "/projects":
		p := map[string]any{"uuid": f.id("proj"), "name": body["name"]}
		f.projects = append(f.projects, p)
		reply(201, map[string]any{"uuid": p["uuid"]})
	case r.Method == "GET" && len(seg) == 3 && seg[0] == "projects":
		reply(200, map[string]any{"id": 7, "name": seg[2]})
	case r.Method == "GET" && path == "/databases":
		reply(200, f.dbs)
	case r.Method == "POST" && seg[0] == "databases" && len(seg) == 2:
		if body["server_uuid"] != "srv0" || body["environment_name"] != "production" || body["name"] == nil {
			reply(422, map[string]any{"message": "bad db body"})
			return
		}
		uuid := f.id("db")
		d := map[string]any{"uuid": uuid, "name": body["name"], "environment_id": 7, "status": "running:healthy",
			"internal_db_url": "postgres://app:dbpassword12345@" + "db-host:5432/app", "image": body["image"],
			"destination": map[string]any{"uuid": "dest0", "network": "coolify"}}
		if seg[1] == "mysql" { // StandaloneMysql: the container is named after the uuid
			d["internal_db_url"], d["mysql_root_password"] = "mysql://app:mysqlpw12345@"+uuid+":3306/app", "mysqlrootpw999"
		}
		f.dbs = append(f.dbs, d)
		reply(201, map[string]any{"uuid": d["uuid"]})
	case r.Method == "GET" && seg[0] == "databases" && len(seg) == 2:
		for _, d := range f.dbs {
			if d["uuid"] == seg[1] {
				reply(200, d)
				return
			}
		}
		reply(404, map[string]any{"message": "not found"})
	case r.Method == "GET" && path == "/security/keys":
		reply(200, f.keys)
	case r.Method == "POST" && path == "/security/keys":
		k := map[string]any{"uuid": f.id("key"), "name": body["name"]}
		f.keys = append(f.keys, k)
		reply(201, map[string]any{"uuid": k["uuid"]})
	case r.Method == "GET" && path == "/applications":
		reply(200, f.apps)
	case r.Method == "POST" && seg[0] == "applications" && len(seg) == 2:
		if !checkFields() {
			return
		}
		for _, k := range []string{"project_uuid", "server_uuid", "environment_name", "build_pack", "git_repository", "git_branch"} {
			if body[k] == nil && !(seg[1] == "dockerimage" && (k == "build_pack" || strings.HasPrefix(k, "git_"))) {
				reply(422, map[string]any{"message": "missing " + k})
				return
			}
		}
		a := map[string]any{"uuid": f.id("app"), "name": body["name"], "environment_id": 7, "via": seg[1]}
		f.apps = append(f.apps, a)
		f.setHealth(a["uuid"].(string), body)
		reply(201, map[string]any{"uuid": a["uuid"]})
	case r.Method == "PATCH" && seg[0] == "applications" && len(seg) == 2:
		if !checkFields() {
			return
		}
		for _, k := range []string{"project_uuid", "server_uuid", "instant_deploy", "private_key_uuid"} {
			if body[k] != nil {
				reply(422, map[string]any{"message": "Validation failed.", "errors": map[string]any{k: "This field is not allowed."}})
				return
			}
		}
		f.setHealth(seg[1], body)
		reply(200, map[string]any{"uuid": seg[1]})
	case r.Method == "POST" && len(seg) == 3 && seg[0] == "applications" && seg[2] == "restart":
		id := f.id("dep")
		f.deploys[id] = 0
		reply(200, map[string]any{"message": "Restart request queued.", "deployment_uuid": id})
	case r.Method == "PATCH" && len(seg) == 4 && seg[2] == "envs" && seg[3] == "bulk":
		if f.envs[seg[1]] == nil {
			f.envs[seg[1]] = map[string]string{}
		}
		for _, item := range body["data"].([]any) {
			m := item.(map[string]any)
			if m["is_literal"] != true {
				reply(422, map[string]any{"message": "expected literal"})
				return
			}
			f.envs[seg[1]][m["key"].(string)] = m["value"].(string)
		}
		reply(201, []any{})
	case len(seg) == 3 && seg[2] == "storages": // the openapi.yaml of Coolify's v4.x branch
		if r.Method == "GET" {
			reply(200, map[string]any{"persistent_storages": f.storages[seg[1]], "file_storages": []any{}})
			return
		}
		for k := range body {
			if !strings.Contains(" type name mount_path content is_directory fs_path ", " "+k+" ") {
				reply(422, map[string]any{"message": "Validation failed.", "errors": map[string]any{k: "This field is not allowed."}})
				return
			}
		}
		if body["type"] != "persistent" || body["name"] == nil || body["mount_path"] == nil {
			reply(422, map[string]any{"message": "bad storage body"})
			return
		}
		if f.storages == nil {
			f.storages = map[string][]map[string]any{}
		}
		f.storages[seg[1]] = append(f.storages[seg[1]], map[string]any{"uuid": f.id("st"), "name": body["name"], "mount_path": body["mount_path"]})
		reply(201, map[string]any{})
	case len(seg) >= 3 && seg[2] == "scheduled-tasks":
		switch r.Method {
		case "GET":
			reply(200, f.tasks[seg[1]])
		case "POST":
			f.tasks[seg[1]] = append(f.tasks[seg[1]], map[string]any{"uuid": f.id("task"), "name": body["name"]})
			reply(201, map[string]any{})
		default:
			reply(200, map[string]any{})
		}
	case r.Method == "POST" && path == "/deploy":
		var deps []map[string]any
		for _, u := range strings.Split(r.URL.Query().Get("uuid"), ",") {
			id := f.id("dep")
			f.deploys[id] = 0
			if f.depApp == nil {
				f.depApp = map[string]string{}
			}
			f.depApp[id] = u
			deps = append(deps, map[string]any{"deployment_uuid": id, "resource_uuid": u, "message": "queued"})
		}
		reply(200, map[string]any{"deployments": deps})
	case r.Method == "GET" && seg[0] == "deployments":
		f.deploys[seg[1]]++
		status, logs := "in_progress", "[]"
		if f.deploys[seg[1]] > 1 {
			status = "finished"
			app := f.depApp[seg[1]]
			for _, a := range f.apps {
				if l, ok := f.failLogs[fmt.Sprint(a["name"])]; ok && a["uuid"] == app && (!f.noCheckTool || f.health[app]) {
					status = "failed"
					entries, _ := json.Marshal([]map[string]any{{"output": "Starting deployment.", "hidden": false}, {"output": l, "hidden": false}, {"output": "secret internals", "hidden": true}})
					logs = string(entries)
				}
			}
		}
		reply(200, map[string]any{"status": status, "logs": logs})
	default:
		reply(404, map[string]any{"message": "no route " + r.Method + " " + path})
	}
}

// setHealth records an application's health_check_enabled from a create or update body.
func (f *fakeCoolify) setHealth(uuid string, body map[string]any) {
	if v, ok := body["health_check_enabled"].(bool); ok {
		if f.health == nil {
			f.health = map[string]bool{}
		}
		f.health[uuid] = v
	}
}

func (f *fakeCoolify) count(method, prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Method == method && strings.HasPrefix(c.Path, prefix) {
			n++
		}
	}
	return n
}

func TestDeployAgainstFakeCoolify(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	fc := &fakeCoolify{t: t, envs: map[string]map[string]string{}, tasks: map[string][]map[string]any{}, deploys: map[string]int{}}
	ts := httptest.NewServer(fc)
	defer ts.Close()
	selfhosted.GitHubAPI = ts.URL + "/github"

	for _, fx := range []string{"laravel-multi.yaml", "node-buildpack.yaml"} {
		t.Run(fx, func(t *testing.T) {
			b := generate(t, fx)
			srv := fake.New()
			installs := 0
			srv.Handle = func(script string, out io.Writer) error {
				switch {
				case strings.Contains(script, "/data/coolify/source ] && echo PAASOUT_INSTALLED"):
					if installs > 0 {
						fmt.Fprintln(out, "PAASOUT_INSTALLED=1")
					}
				case strings.Contains(script, "coolify/install.sh"):
					installs++
					fmt.Fprintln(out, "installing coolify...")
				case strings.Contains(script, "createToken"):
					fmt.Fprintln(out, "PAASOUT_TOKEN=1|coolifytokenvalue")
				}
				return nil
			}
			appEnv := map[string]string{}
			for i, k := range b.SecretKeys {
				appEnv[k] = fmt.Sprintf("secret-value-%d-%s", i, k)
			}
			settings := map[string]string{"COOLIFY_URL": ts.URL}
			if fx == "node-buildpack.yaml" {
				settings["PAASOUT_GIT_TOKEN"] = "ghp_gittokenvalue" // a private GitHub repo: deploy key
			}
			var log bytes.Buffer
			run := func() {
				err := Runtime{}.Deploy(context.Background(), &runtimes.Deployment{
					Server: srv, Bundle: b, AppEnv: appEnv, Settings: settings, Address: "203.0.113.10",
					Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) },
					Output:   &log,
				})
				if err != nil {
					t.Fatalf("deploy: %v\n%s", err, log.String())
				}
			}
			fc.mu.Lock()
			fc.calls = nil
			fc.mu.Unlock()
			run()
			run() // idempotent: finds everything by name the second time
			spec := record(t, b).Spec
			if installs != 1 {
				t.Errorf("installed %d times", installs)
			}
			if !srv.RanScript("createToken") || string(srv.Files[TokenPath]) != "1|coolifytokenvalue\n" || srv.Modes[TokenPath] != 0o600 {
				t.Error("token not created and kept 0600")
			}
			if got := fc.count("POST", "/projects"); got != 1 {
				t.Errorf("%d projects created", got)
			}
			creates := fc.count("POST", "/applications/public") + fc.count("POST", "/applications/private-deploy-key")
			if creates != len(spec.Applications) || fc.count("PATCH", "/applications/app") < len(spec.Applications) {
				t.Errorf("%d applications created for %d, %d updates", creates, len(spec.Applications), fc.count("PATCH", "/applications/app"))
			}
			if got := fc.count("POST", "/databases/"); got != len(spec.Databases) {
				t.Errorf("%d databases created", got)
			}
			if fc.count("POST", "/deploy") != 2 {
				t.Error("not deployed twice")
			}
			if _, ok := srv.Files[runtimes.ManifestPath(spec.App)]; !ok {
				t.Error("no manifest on the server")
			}
			// Secrets reach Coolify, never the log.
			for _, v := range appEnv {
				if strings.Contains(log.String(), v) {
					t.Errorf("secret value in output:\n%s", log.String())
				}
			}
			for _, v := range []string{"1|coolifytokenvalue", "ghp_gittokenvalue", "dbpassword12345", "fakeprivatekeymaterial"} {
				if strings.Contains(log.String(), v) {
					t.Errorf("%s in output", v)
				}
			}
			found := false
			for _, env := range fc.envs {
				for k, v := range env {
					found = found || v == appEnv[k]
				}
			}
			if !found {
				t.Error("secret values never reached Coolify")
			}
			if fx == "node-buildpack.yaml" {
				api := ""
				for _, a := range fc.apps {
					if a["name"] == "notes-api" {
						api = a["uuid"].(string)
						if a["via"] != "private-deploy-key" {
							t.Errorf("private repo created via %v", a["via"])
						}
					}
				}
				if got := fc.envs[api]["DATABASE_URL"]; got != "postgres://app:dbpassword12345@db-host:5432/app?sslmode=disable" {
					t.Errorf("DATABASE_URL %q", got)
				}
				if got := fc.envs[api]["PUBLIC_URL"]; got != "https://notes.203.0.113.10.sslip.io" {
					t.Errorf("PUBLIC_URL %q", got)
				}
				if got := fc.envs[api]["SENTRY_RELEASE"]; got != "0123456789ab" {
					t.Errorf("commit %q", got)
				}
				if len(fc.tasks[api]) != 1 || fc.ghKeys != 1 || len(fc.keys) != 1 {
					t.Errorf("tasks %v, github keys %d, coolify keys %d", fc.tasks[api], fc.ghKeys, len(fc.keys))
				}
			}
		})
	}
}

// Volumes become persistent storages once: a redeploy leaves them (and their data) alone, and
// a volume two applications share has one name.
func TestVolumesAgainstFakeCoolify(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	fc := &fakeCoolify{t: t, envs: map[string]map[string]string{}, tasks: map[string][]map[string]any{}, deploys: map[string]int{}}
	ts := httptest.NewServer(fc)
	defer ts.Close()
	b := adaptertest.Runtime(t, Runtime{}, adaptertest.VolumesApp())
	srv := fake.New()
	srv.Files[TokenPath] = []byte("1|coolifytokenvalue\n")
	srv.Handle = func(script string, out io.Writer) error {
		if strings.Contains(script, "PAASOUT_INSTALLED") {
			fmt.Fprintln(out, "PAASOUT_INSTALLED=1")
		}
		if strings.Contains(script, TokenPath) {
			fmt.Fprintln(out, "PAASOUT_TOKEN=1|coolifytokenvalue")
		}
		return nil
	}
	var log bytes.Buffer
	for range 2 {
		if err := (Runtime{}).Deploy(context.Background(), &runtimes.Deployment{Server: srv, Bundle: b, Settings: map[string]string{"COOLIFY_URL": ts.URL},
			Address: "203.0.113.10", Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) }, Output: &log}); err != nil {
			t.Fatalf("deploy: %v\n%s", err, log.String())
		}
	}
	got := map[string][]string{}
	for _, a := range fc.apps {
		for _, s := range fc.storages[a["uuid"].(string)] {
			got[a["name"].(string)] = append(got[a["name"].(string)], s["name"].(string)+":"+s["mount_path"].(string))
		}
	}
	if strings.Join(got["acme-shop-web"], ",") != "acme-shop--uploads:/app/uploads,acme-shop--acme-db:/data" || strings.Join(got["acme-shop-worker"], ",") != "acme-shop--uploads:/app/uploads" {
		t.Errorf("storages: %v\n%s", got, log.String())
	}
}

func TestCommandsPassCoolifyValidation(t *testing.T) {
	for _, cmd := range []string{"npm start", "php artisan queue:work --tries=3", `echo "$HOME" && echo it's`, "a; b | c > d", "x\ny", `say "hi" $X`} {
		for _, got := range []string{entrypointOption(cmd), safeCommand(cmd)} {
			if !shellSafe.MatchString(got) {
				t.Errorf("%q -> %q fails Coolify's validation", cmd, got)
			}
		}
	}
	if got := entrypointOption(`say "hi" $X`); got != `--entrypoint 'sh -c "say \"hi\" $$X"'` {
		t.Errorf("%s", got)
	}
	if got := safeCommand("npm ci && npm run build"); got != "npm ci && npm run build" {
		t.Errorf("%s", got)
	}
	if got := safeCommand("a; b"); got != "sh -c 'a; b'" {
		t.Errorf("%s", got)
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

func TestDataMoveAgainstFakeCoolify(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	if !(Runtime{}).Info().DataMove {
		t.Error("DataMove off")
	}
	fc := &fakeCoolify{t: t, envs: map[string]map[string]string{}, tasks: map[string][]map[string]any{}, deploys: map[string]int{}}
	ts := httptest.NewServer(fc)
	defer ts.Close()
	blog, err := Runtime{}.Generate(movedApp(t), runtimes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		b    *runtimes.Bundle
		want runtimes.DBEndpoint // Host is filled below for MySQL (the database's uuid)
	}{
		{generate(t, "node-buildpack.yaml"), runtimes.DBEndpoint{Engine: model.EnginePostgres, Version: "16", Network: "coolify", Host: "db-host", Port: "5432",
			User: "app", Password: "dbpassword12345", Database: "app"}},
		{blog, runtimes.DBEndpoint{Engine: model.EngineMySQL, Network: "coolify", Port: "3306", User: "root", Password: "mysqlrootpw999", Database: "app"}},
	}
	for _, c := range cases {
		srv := fake.New()
		srv.Handle = func(script string, out io.Writer) error {
			switch {
			case strings.Contains(script, "/data/coolify/source ] && echo PAASOUT_INSTALLED"):
				fmt.Fprintln(out, "PAASOUT_INSTALLED=1")
			case strings.Contains(script, "createToken"):
				fmt.Fprintln(out, "PAASOUT_TOKEN=1|coolifytokenvalue")
			}
			return nil
		}
		appEnv := map[string]string{}
		for _, k := range c.b.SecretKeys {
			appEnv[k] = "secret-value-" + k
		}
		var log bytes.Buffer
		var added []string
		d := &runtimes.Deployment{Server: srv, Bundle: c.b, AppEnv: appEnv, Settings: map[string]string{"COOLIFY_URL": ts.URL}, Address: "203.0.113.10",
			Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) }, Output: &log,
			AddSecret: func(v ...string) { added = append(added, v...) }}
		if err := (Runtime{}).Deploy(context.Background(), d); err != nil {
			t.Fatalf("deploy: %v\n%s", err, log.String())
		}
		want := c.want
		if want.Engine == model.EngineMySQL {
			for _, x := range fc.dbs {
				if x["name"] == "blog-db" {
					want.Host = x["uuid"].(string)
				}
			}
			// The app's rewired variables resolve to the new database.
			var web string
			for _, a := range fc.apps {
				if a["name"] == "blog-web" {
					web = a["uuid"].(string)
				}
			}
			got := fc.envs[web]
			if got["DB_HOST"] != want.Host || got["DB_PORT"] != "3306" || got["DB_DATABASE"] != "app" || got["DB_USERNAME"] != "app" || got["DB_PASSWORD"] != "mysqlpw12345" {
				t.Errorf("blog's variables: %v", got)
			}
		}
		if d.DBEndpoints["db"] != want || !strings.Contains(strings.Join(added, " "), want.Password) {
			t.Errorf("%s: deploy reported %+v", c.b.App, d.DBEndpoints)
		}
		// Cutover finds them again (with the token PaaSOut kept, no settings), changing nothing.
		fc.mu.Lock()
		fc.calls = nil
		fc.mu.Unlock()
		for i := 0; i < 2; i++ {
			again := &runtimes.Deployment{Server: srv, Bundle: c.b, Output: &log}
			again.Settings = map[string]string{"COOLIFY_URL": ts.URL}
			if err := (Runtime{}).FindDatabases(context.Background(), again); err != nil || again.DBEndpoints["db"] != want {
				t.Errorf("%s: find %d: %+v %v", c.b.App, i, again.DBEndpoints, err)
			}
		}
		for _, call := range fc.snapshot() {
			if call.Method != "GET" {
				t.Errorf("FindDatabases changed something: %s %s", call.Method, call.Path)
			}
		}
		if err := (Runtime{}).Restart(context.Background(), &runtimes.Deployment{Server: srv, Bundle: c.b, Settings: map[string]string{"COOLIFY_URL": ts.URL}, Output: &log}); err != nil {
			t.Fatal(err)
		}
		spec := record(t, c.b).Spec
		if got := fc.count("POST", "/applications/"); got != len(spec.Applications) || !restarted(fc, len(spec.Applications)) {
			t.Errorf("%s: %d restarts for %d applications", c.b.App, got, len(spec.Applications))
		}
		for _, v := range []string{"dbpassword12345", "mysqlpw12345", "mysqlrootpw999", "1|coolifytokenvalue"} {
			if strings.Contains(log.String(), v) {
				t.Errorf("%s in output", v)
			}
		}
	}
	// No project yet: FindDatabases says so instead of creating one.
	empty := &fakeCoolify{t: t, envs: map[string]map[string]string{}, tasks: map[string][]map[string]any{}, deploys: map[string]int{}}
	ts2 := httptest.NewServer(empty)
	defer ts2.Close()
	srv := fake.New()
	if err := srv.Upload(context.Background(), TokenPath, []byte("1|coolifytokenvalue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Runtime{}.FindDatabases(context.Background(), &runtimes.Deployment{Server: srv, Bundle: blog, Settings: map[string]string{"COOLIFY_URL": ts2.URL}})
	if err == nil || !strings.Contains(err.Error(), "no project blog") || len(empty.projects) != 0 {
		t.Errorf("missing project: %v", err)
	}
}

// restarted reports whether n restarts were requested and every deployment was polled to the end.
func restarted(fc *fakeCoolify, n int) bool {
	restarts := 0
	for _, c := range fc.snapshot() {
		if c.Method == "POST" && strings.HasSuffix(c.Path, "/restart") {
			restarts++
		}
	}
	for _, polls := range fc.deploys {
		if polls < 2 {
			return false
		}
	}
	return restarts == n
}

// snapshot returns the calls so far, under the lock the fake server holds while serving.
func (f *fakeCoolify) snapshot() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}
