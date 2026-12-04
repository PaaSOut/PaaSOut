package coolify

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/paasout/paasout/internal/gotchas"
	"github.com/paasout/paasout/internal/model"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
)

// gitAccess is how Coolify clones a repo.
type gitAccess struct {
	Mode          string // "public", "deploy-key" (GitHub + token) or "https" (other hosts + token)
	PrivateKeyID  string // Coolify private key uuid, for deploy-key
	HTTPSUser     string // for https
	HTTPSPassword string // the git token, for https (a secret)
}

// createPath is the endpoint that creates an application of this kind.
func createPath(a *selfhosted.Application, acc gitAccess) string {
	switch {
	case a.Image != "":
		return "/applications/dockerimage"
	case acc.Mode == "deploy-key":
		return "/applications/private-deploy-key"
	}
	return "/applications/public"
}

// appBody is the application's settings, for both create (POST) and update (PATCH). domains is
// the comma-separated URL list; postDeploy the hook commands that run in this application.
func appBody(a *selfhosted.Application, domains, postDeploy string, acc gitAccess) map[string]any {
	b := map[string]any{
		"name":                   a.Name,
		"description":            "Managed by PaaSOut, component " + a.Component,
		"domains":                domains,
		"custom_network_aliases": a.Name,
		"is_auto_deploy_enabled": a.DeployOnPush,
		"health_check_enabled":   a.Health != nil && !bareImage(a),
	}
	port := a.Port
	if port == 0 {
		port = 80 // workers listen on nothing; Coolify only exposes it inside the network
	}
	b["ports_exposes"] = strconv.Itoa(port)
	switch {
	case a.Image != "":
		name, tag := splitImage(a.Image)
		b["docker_registry_image_name"] = name
		b["docker_registry_image_tag"] = tag
	case a.Git != nil:
		b["git_branch"] = a.Git.Branch
		switch acc.Mode {
		case "deploy-key":
			b["git_repository"] = a.Git.SSHURL()
		default:
			b["git_repository"] = a.Git.URL
		}
		if acc.Mode == "https" {
			b["git_https_username"] = acc.HTTPSUser
			b["git_https_password"] = acc.HTTPSPassword
		}
		b["base_directory"] = "/" + a.SourceDir
		if a.Dockerfile != "" {
			b["build_pack"] = "dockerfile"
			rel := a.Dockerfile
			if a.SourceDir != "" && strings.HasPrefix(rel, a.SourceDir+"/") {
				rel = strings.TrimPrefix(rel, a.SourceDir+"/")
			}
			b["dockerfile_location"] = "/" + rel
		} else {
			b["build_pack"] = "nixpacks"
			if a.BuildCommand != "" {
				b["build_command"] = safeCommand(a.BuildCommand)
			}
		}
	}
	if a.Static != nil {
		b["is_static"] = true
		b["is_spa"] = a.Static.SPA
		b["publish_directory"] = "/" + a.Static.OutputDir
	}
	if a.Command != "" {
		if a.Buildpack() {
			b["start_command"] = safeCommand(a.Command)
		} else {
			b["custom_docker_run_options"] = entrypointOption(a.Command)
		}
	}
	if h := a.Health; h != nil {
		b["health_check_path"] = h.Path
		if h.Port != 0 && h.Port != a.Port {
			b["health_check_port"] = strconv.Itoa(h.Port)
		}
		if h.InitialDelay > 0 {
			b["health_check_start_period"] = h.InitialDelay
		}
		if h.Period > 0 {
			b["health_check_interval"] = h.Period
		}
		if h.Timeout > 0 {
			b["health_check_timeout"] = h.Timeout
		}
		if h.Retries > 0 {
			b["health_check_retries"] = h.Retries
		}
	}
	if a.MemoryMB > 0 {
		b["limits_memory"] = strconv.Itoa(a.MemoryMB) + "m"
	}
	if postDeploy != "" {
		b["post_deployment_command"] = postDeploy
	}
	for _, d := range a.Domains {
		if d.Path != "" && !d.StripPrefix {
			b["is_stripprefix_enabled"] = false
			break
		}
	}
	return b
}

// bareImage reports whether Nixpacks will run the application in an image without curl or
// wget, where Coolify's health check (run inside the container with one of them) can't pass:
// a Go or Rust buildpack app. Coolify adds curl and wget to Nixpacks' build stage only
// (ApplicationDeploymentJob::generate_nixpacks_confs, phases.setup.aptPkgs), and Nixpacks
// starts Go and Rust binaries in plain ubuntu:noble. Coolify itself turns the check off for
// Rust; for Go it doesn't, and the deploy fails ("curl: not found", "wget: not found").
func bareImage(a *selfhosted.Application) bool {
	return a.Buildpack() && a.Static == nil && gotchas.NixpacksBareImage(a.BuildpackHint)
}

// createOnly adds the fields only POST accepts.
func createOnly(b map[string]any, projectUUID, serverUUID, env string, acc gitAccess, a *selfhosted.Application) map[string]any {
	out := map[string]any{"project_uuid": projectUUID, "server_uuid": serverUUID, "environment_name": env, "instant_deploy": false}
	for k, v := range b {
		out[k] = v
	}
	if acc.Mode == "deploy-key" {
		out["private_key_uuid"] = acc.PrivateKeyID
	}
	if b["domains"] == "" {
		out["autogenerate_domain"] = false // workers get no sslip.io hostname
	}
	if a.Image != "" {
		delete(out, "is_auto_deploy_enabled")
	}
	return out
}

// domainList is Coolify's comma-separated URL list for an application.
func domainList(a *selfhosted.Application, resolve func(string) string) string {
	var urls []string
	seen := map[string]bool{}
	for _, d := range a.Domains {
		u := "https://" + resolve(d.Host) + d.Path
		if !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return strings.Join(urls, ",")
}

// hookCommand joins the deploy hooks that run in an application into one shell command.
func hookCommand(s *selfhosted.Spec, a *selfhosted.Application) string {
	var cmds []string
	for _, trig := range []model.JobTrigger{model.TriggerPreDeploy, model.TriggerPostDeploy} {
		for _, h := range s.Hooks {
			if h.RunsIn == a.Name && h.Trigger == trig {
				cmds = append(cmds, h.Command)
			}
		}
	}
	// Coolify validates the command (shellSafe): each goes through safeCommand.
	if len(cmds) == 1 {
		return safeCommand(cmds[0])
	}
	var q []string
	for _, c := range cmds {
		if strings.ContainsAny(c, "'\n\r") {
			q = append(q, "sh -c '"+decodeAndRun(c)+"'")
		} else {
			q = append(q, "sh -c "+selfhosted.Shq(c))
		}
	}
	return strings.Join(q, " && ")
}

// shellSafe is the pattern Coolify v4.7 accepts for commands and custom Docker options
// (ValidationPatterns::SHELL_SAFE_COMMAND_PATTERN): words of a limited alphabet, &&, ||,
// single-quoted strings, and double-quoted strings without $, quotes, backticks or backslashes.
var shellSafe = regexp.MustCompile(`^(?:[ \t]+|&&|\|\||"[^"$` + "`" + `\\\n\r]*"|'[^'\n\r]*'|[a-zA-Z0-9._\-/=:@,+\[\]{}#%^~*?!]+)+$`)

// safeCommand passes a command Coolify's validation accepts: as is when it can, else wrapped
// in sh -c '...', else base64-encoded (for commands with single quotes or newlines).
func safeCommand(cmd string) string {
	if shellSafe.MatchString(cmd) {
		return cmd
	}
	if !strings.ContainsAny(cmd, "'\n\r") {
		return "sh -c " + selfhosted.Shq(cmd)
	}
	return "sh -c '" + decodeAndRun(cmd) + "'"
}

// decodeAndRun is a shell snippet (no quotes, $ or backslashes) that runs a base64-encoded command.
func decodeAndRun(cmd string) string {
	return "echo " + base64.StdEncoding.EncodeToString([]byte(cmd)) + " | base64 -d > /tmp/.paasout-cmd && exec sh /tmp/.paasout-cmd"
}

// entrypointOption overrides an image's start command through Coolify's custom docker run
// options (--entrypoint). Three layers unwrap it: Coolify's option parser (one quoted string,
// no escapes in single quotes), Compose's interpolation ($$) and Compose's shell-word split. A
// command with a single quote or a newline is base64-encoded instead.
func entrypointOption(cmd string) string {
	if !strings.ContainsAny(cmd, "'\n\r") {
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "$$")
		return `--entrypoint 'sh -c "` + r.Replace(cmd) + `"'`
	}
	return `--entrypoint "sh -c '` + decodeAndRun(cmd) + `'"`
}

// splitImage splits an image reference into Coolify's name and tag.
func splitImage(ref string) (string, string) {
	if i := strings.Index(ref, "@"); i >= 0 {
		return ref[:i], ref[i+1:]
	}
	slash := strings.LastIndex(ref, "/")
	if i := strings.LastIndex(ref, ":"); i > slash {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}

func dbEndpoint(e model.Engine) string {
	switch e {
	case model.EnginePostgres:
		return "postgresql"
	case model.EngineMySQL:
		return "mysql"
	case model.EngineMongo:
		return "mongodb"
	}
	return "redis"
}

// dbBody is the create body for a database.
func dbBody(d selfhosted.Database, projectUUID, serverUUID, env string) map[string]any {
	b := map[string]any{"server_uuid": serverUUID, "project_uuid": projectUUID, "environment_name": env, "name": d.Name,
		"description": "Managed by PaaSOut, database " + d.Binding, "instant_deploy": true}
	major, _, _ := strings.Cut(d.Version, ".")
	switch d.Engine {
	case model.EnginePostgres:
		b["postgres_user"], b["postgres_db"] = d.User, d.DBName
		if major != "" {
			b["image"] = "postgres:" + major + "-alpine"
		}
	case model.EngineMySQL:
		b["mysql_user"], b["mysql_database"] = d.User, d.DBName
		if d.Version != "" {
			b["image"] = "mysql:" + d.Version
		}
	case model.EngineMongo:
		b["mongo_initdb_database"] = d.DBName
		if major != "" {
			b["image"] = "mongo:" + major
		}
	default:
		if major != "" {
			b["image"] = "redis:" + major + "-alpine"
		}
	}
	return b
}

// storageBody creates a persistent storage: a named Docker volume mounted at the path
// (POST /applications/{uuid}/storages).
func storageBody(v selfhosted.Volume) map[string]any {
	return map[string]any{"type": "persistent", "name": v.Name, "mount_path": v.Path}
}

func taskBody(t selfhosted.Task) map[string]any {
	return map[string]any{"name": t.Name, "command": t.Command, "frequency": t.Schedule}
}

// envBody is the bulk-update body. Values are literal (Coolify doesn't expand $ in them).
func envBody(vars []selfhosted.ResolvedEnv) map[string]any {
	var data []map[string]any
	for _, v := range vars {
		data = append(data, map[string]any{"key": v.Key, "value": v.Value, "is_preview": false, "is_literal": true,
			"is_multiline": strings.Contains(v.Value, "\n")})
	}
	return map[string]any{"data": data}
}

// plannedCalls lists the API calls Deploy makes, with placeholders, for the bundle's record.
func plannedCalls(s *selfhosted.Spec) []selfhosted.Call {
	keep := func(h string) string { return h }
	calls := []selfhosted.Call{
		{Method: "GET", Path: "/version", Purpose: "wait for the API"},
		{Method: "GET", Path: "/servers", Purpose: "find Coolify's localhost server (validated with POST /servers/{uuid}/validate if needed)"},
		{Method: "GET", Path: "/projects", Purpose: "find project " + s.Project},
		{Method: "POST", Path: "/projects", Purpose: "create it when missing", Body: map[string]any{"name": s.Project, "description": "Managed by PaaSOut"}},
		{Method: "GET", Path: "/projects/{project_uuid}/" + s.Environment, Purpose: "find environment " + s.Environment},
	}
	if len(s.Databases) > 0 {
		calls = append(calls, selfhosted.Call{Method: "GET", Path: "/databases", Purpose: "find the app's databases by name"})
	}
	for _, d := range s.Databases {
		calls = append(calls,
			selfhosted.Call{Method: "POST", Path: "/databases/" + dbEndpoint(d.Engine), Purpose: "create database " + d.Name + " when missing (Coolify generates its password)",
				Body: dbBody(d, "{project_uuid}", "{server_uuid}", s.Environment)},
			selfhosted.Call{Method: "GET", Path: "/databases/{" + d.Name + "}", Purpose: "read its internal URL for " + selfhosted.DBPlaceholder(d.Binding, "url")})
	}
	calls = append(calls, selfhosted.Call{Method: "GET", Path: "/applications", Purpose: "find the app's applications by name"})
	for _, a := range s.Applications {
		acc := gitAccess{Mode: "public"}
		body := appBody(a, domainList(a, keep), hookCommand(s, a), acc)
		calls = append(calls,
			selfhosted.Call{Method: "POST", Path: createPath(a, acc), Purpose: "create " + a.Name + " when missing (private repos: /applications/private-deploy-key on GitHub, HTTPS credentials elsewhere)",
				Body: createOnly(body, "{project_uuid}", "{server_uuid}", s.Environment, acc, a)},
			selfhosted.Call{Method: "PATCH", Path: "/applications/{" + a.Name + "}", Purpose: "or update it", Body: body})
		var env []map[string]any
		for _, e := range a.Env {
			v := e.Value
			if e.Secret {
				v = "<secret " + e.Key + ", from the env file>"
			}
			env = append(env, map[string]any{"key": e.Key, "value": v, "is_literal": true})
		}
		if len(env) > 0 {
			calls = append(calls, selfhosted.Call{Method: "PATCH", Path: "/applications/{" + a.Name + "}/envs/bulk", Purpose: "set its variables", Body: map[string]any{"data": env}})
		}
		if len(a.Volumes) > 0 {
			calls = append(calls, selfhosted.Call{Method: "GET", Path: "/applications/{" + a.Name + "}/storages", Purpose: "find its persistent storages"})
		}
		for _, v := range a.Volumes {
			calls = append(calls, selfhosted.Call{Method: "POST", Path: "/applications/{" + a.Name + "}/storages", Purpose: "mount volume " + v.Name + " when nothing is mounted at " + v.Path, Body: storageBody(v)})
		}
	}
	for _, t := range s.Tasks {
		calls = append(calls, selfhosted.Call{Method: "POST", Path: "/applications/{" + t.RunsIn + "}/scheduled-tasks", Purpose: "create or update (PATCH) scheduled task " + t.Name, Body: taskBody(t)})
	}
	var names []string
	for _, a := range s.Applications {
		names = append(names, "{"+a.Name+"}")
	}
	calls = append(calls,
		selfhosted.Call{Method: "POST", Path: "/deploy?uuid=" + strings.Join(names, ",") + "&force=false", Purpose: "deploy every application"},
		selfhosted.Call{Method: "GET", Path: "/deployments/{deployment_uuid}", Purpose: fmt.Sprintf("poll each of the %d deployments until finished", len(s.Applications))})
	return calls
}
