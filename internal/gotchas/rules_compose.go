package gotchas

import (
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

const composeKind = "docker-compose"

func init() {
	register(Rule{ID: "compose-volumes", Title: "Services write to volumes", Sources: []string{composeKind}, Check: checkComposeVolumes})
	register(Rule{ID: "compose-database-data", Title: "Database data lives in a local volume", Sources: []string{composeKind}, Check: checkComposeDBData})
	register(Rule{ID: "compose-database-engine", Title: "Database image PaaSOut runs differently", Sources: []string{composeKind}, Check: checkComposeEngine})
	register(Rule{ID: "compose-env-files", Title: "Values from env files and the shell", Sources: []string{composeKind}, Check: checkComposeEnv})
	register(Rule{ID: "compose-hostnames", Title: "Services get new hostnames", Sources: []string{composeKind}, Check: checkComposeHostnames})
	register(Rule{ID: "compose-no-http", Title: "No service publishes an HTTP port", Sources: []string{composeKind}, Check: checkComposeNoHTTP})
	register(Rule{ID: "compose-healthcheck-command", Title: "Command health checks", Sources: []string{composeKind}, Check: checkComposeHealth})
}

func extraList(app *model.App, key string) []string {
	if v := app.Extra[key]; v != "" {
		return strings.Split(v, ",")
	}
	return nil
}

func checkComposeVolumes(in Input) []Finding {
	// Run on the old host, in the compose project's directory. A named volume is
	// <project>_<name> in Docker (unless the file gives it a name: or makes it external: the
	// source says which, in docker_volumes); a host directory is a path.
	docker := map[string]string{}
	for _, kv := range extraList(in.App, "docker_volumes") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			docker[k] = v
		}
	}
	out := volumeFindings(in, "the old host", func(c *model.Component, v model.Volume) string {
		if strings.HasPrefix(v.Name, ".") || strings.HasPrefix(v.Name, "/") || strings.HasPrefix(v.Name, "~") {
			return "tar cz -C " + v.Name + " . > " + volumeArchive(v)
		}
		name := docker[v.Name]
		if name == "" {
			name = in.App.Name + "_" + v.Name
		}
		return "docker run --rm -v " + name + ":/v alpine tar cz -C /v . > " + volumeArchive(v)
	})
	if files := extraList(in.App, "host_files"); len(files) > 0 {
		out = append(out, Finding{Severity: Warning, Title: "Files read from the old host",
			Detail: "These services mount files or directories from the old host read-only (" + strings.Join(files, ", ") + "). They aren't on the server.",
			Fix:    "Build them into the image (COPY in the Dockerfile), or set what they configure through environment variables."})
	}
	return out
}

func checkComposeDBData(in Input) []Finding {
	dbs := extraList(in.App, "database_volumes")
	if len(dbs) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Databases " + strings.Join(dbs, ", ") + " keep their data in a volume next to the old containers. PaaSOut starts a fresh, empty database on the server: unlike a PaaS dev database, this one may hold real data.",
		Fix:    "Dump and restore before cutover (pg_dump | psql, mysqldump | mysql, or redis-cli --rdb), with writes stopped on the old host.",
	}}
}

func checkComposeEngine(in Input) []Finding {
	var out []Finding
	if db := in.App.Extra["mariadb"]; db != "" {
		out = append(out, Finding{Severity: Warning,
			Detail: "Database " + db + " used the mariadb image. PaaSOut runs MySQL 8.4, which is compatible for most apps but not identical (JSON types, some functions, system tables).",
			Fix:    "Test the app against the preview URL; for strict MariaDB, change the database image in the generated compose.yml."})
	}
	return out
}

func checkComposeEnv(in Input) []Finding {
	files, interp := extraList(in.App, "env_files"), extraList(in.App, "interpolated_env")
	if len(files) == 0 && len(interp) == 0 {
		return nil
	}
	var parts []string
	if len(files) > 0 {
		parts = append(parts, "env_file "+strings.Join(dedupeStrings(files), ", ")+" (only the variable names were read)")
	}
	if len(interp) > 0 {
		parts = append(parts, "values interpolated from your shell or .env: "+strings.Join(dedupeStrings(interp), ", "))
	}
	return []Finding{{Severity: Info,
		Detail: "Some values come from outside the compose file: " + strings.Join(parts, "; ") + ". They're treated as secrets.",
		Fix:    "Put them in the file you pass with --env-file.",
	}}
}

func checkComposeHostnames(in Input) []Finding {
	if len(in.App.Components) < 2 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "In the compose file, services reached each other by service name (api, worker, ...). On the server each component is <app>-<name>; databases keep their names. Variables that pointed at another service were rewritten, but hostnames hard-coded in code or config files weren't.",
		Fix:    "Search the code and config files for the old service names and read them from environment variables instead.",
	}}
}

func checkComposeNoHTTP(in Input) []Finding {
	if in.App.Extra["no_http_service"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "No service publishes a port that looks like HTTP, so nothing is routed from the web: every service runs as a worker.",
		Fix:    "If one service serves HTTP, add a ports: entry (e.g. \"8080:8080\") to it in the compose file and analyze again.",
	}}
}

func checkComposeHealth(in Input) []Finding {
	comps := extraList(in.App, "healthcheck_commands")
	if len(comps) == 0 {
		return nil
	}
	return []Finding{{Severity: Info, Components: comps,
		Detail: "These services' health checks run a command rather than an HTTP URL on localhost, which PaaSOut can't turn into a proxy health check.",
		Fix:    "Add an HTTP health endpoint, or add the healthcheck back to the generated compose.yml.",
	}}
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
