package gotchas

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

const vercelKind = "vercel"

func init() {
	register(Rule{ID: "vercel-functions", Title: "Vercel Functions and Edge Middleware", Sources: []string{vercelKind}, Check: checkVercelFunctions})
	register(Rule{ID: "vercel-image-optimization", Title: "Next.js image optimization needs sharp", Sources: []string{vercelKind}, Check: checkVercelImages})
	register(Rule{ID: "vercel-standalone", Title: "Next.js standalone output", Sources: []string{vercelKind}, Check: checkVercelStandalone})
	register(Rule{ID: "vercel-isr-cache", Title: "ISR and revalidation cache is per instance", Sources: []string{vercelKind}, Check: checkVercelISR})
	register(Rule{ID: "vercel-cron", Title: "Vercel Cron Jobs", Sources: []string{vercelKind}, Check: checkVercelCron})
	register(Rule{ID: "vercel-system-env", Title: "VERCEL_* system variables", Sources: []string{vercelKind}, Check: checkVercelEnv})
	register(Rule{ID: "vercel-routing", Title: "Rewrites, redirects and headers", Sources: []string{vercelKind}, Check: checkVercelRouting})
	register(Rule{ID: "vercel-adapter", Title: "Framework built with Vercel's adapter", Sources: []string{vercelKind}, Check: checkVercelAdapter})
	register(Rule{ID: "vercel-static-toolchain", Title: "Static generator that isn't Node", Sources: []string{vercelKind}, Check: checkVercelToolchain})
	register(Rule{ID: "vercel-framework-unsupported", Title: "Framework PaaSOut can only guess at", Sources: []string{vercelKind}, Check: checkVercelFramework})
	register(Rule{ID: "vercel-json-only", Title: "vercel.json holds no variables or domains", Sources: []string{vercelKind}, Check: checkVercelJSONOnly})
}

// projectDirs are the directories a Vercel project's files may be in: the repo root and the
// project's root directory.
func projectDirs(in Input) []string {
	if in.RepoDir == "" {
		return nil
	}
	dirs := []string{in.RepoDir}
	for _, c := range in.App.Components {
		if c.Build.SourceDir != "" {
			dirs = append(dirs, filepath.Join(in.RepoDir, filepath.FromSlash(c.Build.SourceDir)))
			break
		}
	}
	return dirs
}

func findFile(in Input, names ...string) string {
	for _, d := range projectDirs(in) {
		for _, n := range names {
			p := filepath.Join(d, n)
			if _, err := os.Stat(p); err == nil {
				rel, _ := filepath.Rel(in.RepoDir, p)
				return filepath.ToSlash(rel)
			}
		}
	}
	return ""
}

func readProjectFile(in Input, names ...string) string {
	if f := findFile(in, names...); f != "" {
		b, _ := os.ReadFile(filepath.Join(in.RepoDir, f))
		return string(b)
	}
	return ""
}

// apiFunctions reports a Vercel Functions api/ directory (outside Next.js's own pages/api).
func apiFunctions(in Input) string {
	for _, d := range projectDirs(in) {
		entries, err := os.ReadDir(filepath.Join(d, "api"))
		if err != nil {
			continue
		}
		for _, e := range entries {
			switch filepath.Ext(e.Name()) {
			case ".js", ".ts", ".mjs", ".cjs", ".py", ".go", ".rb":
				rel, _ := filepath.Rel(in.RepoDir, filepath.Join(d, "api"))
				return filepath.ToSlash(rel) + "/"
			}
		}
	}
	return ""
}

func checkVercelFunctions(in Input) []Finding {
	fw := in.App.Extra["framework"]
	var found []string
	if f := in.App.Extra["vercel_functions"]; f != "" {
		found = append(found, "functions in vercel.json ("+f+")")
	}
	if fw != "nextjs" && !strings.Contains(in.App.Extra["vercel_functions"], "api/") {
		if d := apiFunctions(in); d != "" {
			found = append(found, "functions in "+d)
		}
	}
	if m := in.App.Extra["vercel_middleware"]; m != "" {
		found = append(found, "Edge Middleware ("+m+")")
	} else if m := findFile(in, "middleware.ts", "middleware.js", "src/middleware.ts", "src/middleware.js"); m != "" {
		found = append(found, "Edge Middleware ("+m+")")
	}
	if len(found) == 0 {
		if in.RepoDir == "" && in.App.Extra["vercel_json"] == "" {
			return []Finding{{Severity: Info,
				Detail: "The API doesn't say whether the project has Vercel Functions (an api/ directory) or Edge Middleware.",
				Fix:    "Analyze with the repo checked out (--repo) so PaaSOut can look."}}
		}
		return nil
	}
	if fw == "nextjs" {
		return []Finding{{Severity: Warning,
			Detail: "The project has " + strings.Join(found, ", ") + ". With next start they run inside the Node server: route handlers and middleware keep working, but per-function settings (maxDuration, memory, regions) don't apply, and code written for the Edge runtime runs on Node.",
			Fix:    "Check routes that set `export const runtime = \"edge\"` or rely on Vercel-only APIs (@vercel/kv, @vercel/blob, geo/ip headers).",
		}}
	}
	return []Finding{{Severity: Blocker,
		Detail: "The project has " + strings.Join(found, ", ") + ". Outside Next.js these run only on Vercel's serverless and edge runtimes; a server has nothing to run them.",
		Fix:    "Move them into a small Node server (e.g. Express or Hono routes, deployed as a service), or keep them on Vercel and migrate the rest.",
	}}
}

func isNext(in Input) bool { return in.App.Extra["framework"] == "nextjs" }

var sharpRe = regexp.MustCompile(`"sharp"\s*:`)

func checkVercelImages(in Input) []Finding {
	if !isNext(in) {
		return nil
	}
	if pkg := readProjectFile(in, "package.json"); pkg != "" && sharpRe.MatchString(pkg) {
		return []Finding{{Severity: Info, Handled: true,
			Detail: "next/image is optimized by next start on the server, and sharp is installed."}}
	}
	return []Finding{{Severity: Warning,
		Detail: "On Vercel, next/image was optimized by Vercel's image service. On the server, next start optimizes images itself, which needs the sharp package in production (and uses the server's CPU and disk cache).",
		Fix:    "Add sharp to dependencies (npm install sharp), or set images.unoptimized / a custom loader in next.config.",
	}}
}

var standaloneRe = regexp.MustCompile(`output\s*:\s*["']standalone["']`)

func checkVercelStandalone(in Input) []Finding {
	if !isNext(in) {
		return nil
	}
	if cfg := readProjectFile(in, "next.config.js", "next.config.mjs", "next.config.ts", "next.config.cjs"); cfg != "" && standaloneRe.MatchString(cfg) {
		return []Finding{{Severity: Info, Handled: true,
			Detail: "next.config sets output: \"standalone\", so a Dockerfile can ship just the traced server files."}}
	}
	return []Finding{{Severity: Info,
		Detail: "The app is built with buildpacks and started with npm start (next start on port 3000), which ships the whole node_modules.",
		Fix:    "For a smaller, faster image, set output: \"standalone\" in next.config and add the Dockerfile from Next.js's with-docker example.",
	}}
}

func checkVercelISR(in Input) []Finding {
	if !isNext(in) {
		return nil
	}
	f := Finding{Severity: Info,
		Detail: "Incremental static regeneration, revalidatePath/revalidateTag and the fetch cache were shared across Vercel's regions. With next start they live in .next/cache on each container: emptied on every deploy, and not shared."}
	for _, c := range in.App.ComponentsOf(model.KindService) {
		if c.Instances > 1 {
			f.Severity = Warning
			f.Detail += " With several instances, each has its own cache, so a revalidation reaches only one of them."
			f.Fix = "Run one instance, or configure a shared cacheHandler (e.g. Redis) in next.config."
		}
	}
	return []Finding{f}
}

func checkVercelCron(in Input) []Finding {
	if in.App.Extra["vercel_crons"] == "" {
		return nil
	}
	if in.App.Extra["vercel_crons_without_server"] != "" {
		return []Finding{{Severity: Warning,
			Detail: "The project has Vercel Cron Jobs, but no server to call: the static site's functions can't run on the server.",
			Fix:    "Move the cron handlers into a service, or schedule them elsewhere."}}
	}
	return []Finding{{Severity: Info, Handled: true,
		Detail: "Vercel called each cron path with a GET on production (UTC, User-Agent vercel-cron/1.0, Authorization: Bearer $CRON_SECRET when set). PaaSOut adds a scheduled job per path that does the same against the web container (with node's fetch), from the server's cron in UTC.",
		Fix:    "Keep CRON_SECRET among the app's variables if the handlers check it."}}
}

var vercelEnvRe = regexp.MustCompile(`VERCEL_(ENV|URL|BRANCH_URL|PROJECT_PRODUCTION_URL|REGION|GIT_[A-Z_]+|DEPLOYMENT_ID|TARGET_ENV)|process\.env\.VERCEL\b`)

func checkVercelEnv(in Input) []Finding {
	f := Finding{Severity: Info,
		Detail: "Vercel sets VERCEL, VERCEL_ENV, VERCEL_URL, VERCEL_PROJECT_PRODUCTION_URL, VERCEL_GIT_COMMIT_SHA and other system variables. They aren't set on the server.",
		Fix:    "Code that checks VERCEL_ENV === \"production\" takes the other branch: set what it needs in --env-file."}
	if in.RepoDir != "" {
		if file := grepRepo(in.RepoDir, vercelEnvRe); file != "" {
			f.Severity = Warning
			f.Detail += " The code reads them (" + file + ")."
			f.Fix = "Set the ones it uses in --env-file (e.g. VERCEL_ENV=production, VERCEL_PROJECT_PRODUCTION_URL=<your domain>), or switch the code to your own names."
		}
	}
	return []Finding{f}
}

func checkVercelRouting(in Input) []Finding {
	var parts []string
	if r := in.App.Extra["vercel_routing"]; r != "" {
		parts = append(parts, "vercel.json "+strings.ReplaceAll(r, ",", ", "))
	}
	if r := in.App.Extra["domain_redirects"]; r != "" {
		parts = append(parts, "domain redirects "+strings.ReplaceAll(r, ",", ", "))
	}
	if len(parts) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Vercel's edge applied " + strings.Join(parts, "; ") + ". The server's Caddy doesn't (a single-page-app catch-all is the exception, and is handled).",
		Fix:    "Add them to the app's Caddyfile.tmpl (redir, rewrite, header directives), or to next.config's redirects/rewrites/headers for Next.js.",
	}}
}

func checkVercelAdapter(in Input) []Finding {
	fw := in.App.Extra["vercel_adapter"]
	if fw == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: fw + " projects deploy to Vercel through a Vercel adapter (adapter-vercel, @vercel/remix, adapter-auto, ...), whose output only runs on Vercel.",
		Fix:    "Switch to the framework's Node adapter (e.g. @sveltejs/adapter-node) with a start script that listens on $PORT, and check the build on the preview URL.",
	}}
}

func checkVercelToolchain(in Input) []Finding {
	fw := in.App.Extra["static_toolchain"]
	if fw == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The site is built with " + fw + ", but static sites are built in a Node container on the server, which doesn't have it.",
		Fix:    "Commit the built files and set the output directory, or add a Dockerfile that builds and serves the site (and analyze it as a service).",
	}}
}

func checkVercelFramework(in Input) []Finding {
	fw, ok := in.App.Extra["framework_unsupported"]
	if !ok {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The framework (" + fw + ") ran on Vercel's runtime for its language. PaaSOut builds it with buildpacks and has no start command for it.",
		Fix:    "Add a Procfile (web: <start command listening on $PORT>) or a Dockerfile to the repo.",
	}}
}

func checkVercelJSONOnly(in Input) []Finding {
	if in.App.Extra["vercel_json"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "vercel.json and the repo don't hold the project's environment variables or domains: those live in the Vercel project.",
		Fix:    "Analyze vercel:<project> (`paasout sources apps vercel` lists them) to read them, or supply the variables with --env-file.",
	}}
}
