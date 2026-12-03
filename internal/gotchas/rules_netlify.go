package gotchas

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const netlifyKind = "netlify"

func init() {
	src := []string{netlifyKind}
	register(Rule{ID: "netlify-functions", Title: "Netlify Functions, Edge Functions and scheduled functions", Sources: src, Check: checkNetlifyFunctions})
	register(Rule{ID: "netlify-forms", Title: "Netlify Forms", Sources: src, Check: checkNetlifyForms})
	register(Rule{ID: "netlify-identity", Title: "Netlify Identity", Sources: src, Check: checkNetlifyIdentity})
	register(Rule{ID: "netlify-blobs", Title: "Netlify Blobs", Sources: src, Check: checkNetlifyBlobs})
	register(Rule{ID: "netlify-image-cdn", Title: "Netlify Image CDN", Sources: src, Check: checkNetlifyImages})
	register(Rule{ID: "netlify-split-testing", Title: "Split testing", Sources: src, Check: checkNetlifySplit})
	register(Rule{ID: "netlify-build-plugins", Title: "Netlify build plugins", Sources: src, Check: checkNetlifyPlugins})
	register(Rule{ID: "netlify-redirects", Title: "Redirects, rewrites, proxies and headers", Sources: src, Check: checkNetlifyRedirects})
	register(Rule{ID: "netlify-deploy-previews", Title: "Deploy Previews and branch deploys", Sources: src, Check: checkNetlifyPreviews})
	register(Rule{ID: "netlify-env-contexts", Title: "Variable scopes, deploy contexts and secret values", Sources: src, Check: checkNetlifyEnv})
	register(Rule{ID: "netlify-system-env", Title: "Netlify's read-only build variables", Sources: src, Check: checkNetlifySystemEnv})
	register(Rule{ID: "netlify-adapter", Title: "Framework built with a Netlify adapter", Sources: src, Check: checkNetlifyAdapter})
	register(Rule{ID: "netlify-static-toolchain", Title: "Static generator that isn't Node", Sources: src, Check: checkVercelToolchain})
	register(Rule{ID: "netlify-toml-only", Title: "netlify.toml holds no site variables or domains", Sources: src, Check: checkNetlifyTOMLOnly})
	register(Rule{ID: "netlify-base-dir", Title: "Which folder the site builds from", Sources: src, Check: checkNetlifyBaseDir})
}

// webExts are the files a site's pages and code live in.
var webExts = []string{".html", ".htm", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".mts", ".vue", ".svelte", ".astro", ".md", ".mdx", ".njk", ".liquid", ".hbs"}

// netlifyDir is the checkout to look in: --repo, or the directory of the netlify.toml read.
func netlifyDir(in Input) string {
	if in.RepoDir == "" && in.App.Extra["netlify_toml"] != "" {
		return filepath.Dir(in.App.Source.Ref)
	}
	return in.RepoDir
}

// netlifyGrep looks for re in the checkout's pages and code (and files with exts).
func netlifyGrep(in Input, re *regexp.Regexp, exts ...string) string {
	dir := netlifyDir(in)
	if dir == "" {
		return ""
	}
	return grepFiles(dir, re, append(exts, webExts...)...)
}

// netlifyFunctionDirs finds Netlify's default functions directories, and the one the site's
// build settings name, in a checkout (an API analysis with --repo).
func netlifyFunctionDirs(in Input) []string {
	var out []string
	dirs := []string{"netlify/functions", "netlify/edge-functions"}
	if d := strings.Trim(in.App.Extra["netlify_functions_dir"], "/"); d != "" && d != dirs[0] {
		dirs = append(dirs, d)
	}
	for _, d := range dirs {
		for _, root := range projectDirs(in) {
			if entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(d))); err == nil && len(entries) > 0 {
				rel, _ := filepath.Rel(in.RepoDir, filepath.Join(root, filepath.FromSlash(d)))
				out = append(out, filepath.ToSlash(rel)+"/")
				break
			}
		}
	}
	return out
}

func checkNetlifyFunctions(in Input) []Finding {
	x := in.App.Extra
	var found []string
	if f := x["netlify_functions"]; f != "" {
		found = append(found, "Netlify Functions in "+f)
	}
	if f := x["netlify_edge_functions"]; f != "" {
		found = append(found, "Edge Functions ("+strings.ReplaceAll(f, ",", ", ")+")")
	}
	if s := x["netlify_scheduled"]; s != "" {
		found = append(found, "scheduled functions "+strings.ReplaceAll(s, ",", ", "))
	}
	if x["netlify_toml"] == "" && len(found) == 0 {
		for _, d := range netlifyFunctionDirs(in) {
			found = append(found, "functions in "+d)
		}
	}
	if len(found) == 0 {
		if in.RepoDir == "" && x["netlify_toml"] == "" {
			return []Finding{{Severity: Info,
				Detail: "The API doesn't say whether the site has Netlify Functions or Edge Functions (netlify/functions, netlify/edge-functions).",
				Fix:    "Analyze with the repo checked out (--repo) so PaaSOut can look."}}
		}
		return nil
	}
	return []Finding{{Severity: Blocker,
		Detail: "The site has " + strings.Join(found, ", ") + ". They run only on Netlify's serverless and edge runtimes (scheduled ones on Netlify's scheduler, in UTC); PaaSOut doesn't move them, and the server has nothing to run them. Routes such as /.netlify/functions/* stop answering.",
		Fix:    "Move them into a small Node server (e.g. Express or Hono routes, deployed as a service) and their schedules into cron jobs that call it, or keep them on Netlify and migrate the rest.",
	}}
}

var netlifyFormRe = regexp.MustCompile(`<form[^>]*\s(data-netlify(=["']?true["']?)?|netlify)[\s>=/]|netlify-honeypot`)

func checkNetlifyForms(in Input) []Finding {
	where := ""
	if f := in.App.Extra["netlify_forms"]; f != "" {
		where = "forms " + strings.ReplaceAll(f, ",", ", ")
	} else if f := netlifyGrep(in, netlifyFormRe); f != "" {
		where = "a Netlify form (" + f + ")"
	}
	if where == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The site has " + where + ". Netlify found the forms at build time, stored their submissions and sent the notifications; on the server nothing handles the POST, and past submissions stay on Netlify.",
		Fix:    "Point the forms at a form backend (Formspree, Basin, a route in your own service), and export past submissions from Netlify before you close the site.",
	}}
}

var netlifyIdentityRe = regexp.MustCompile(`netlify-identity-widget|@netlify/identity|gotrue-js|/\.netlify/identity`)

func checkNetlifyIdentity(in Input) []Finding {
	var why []string
	if f := netlifyGrep(in, netlifyIdentityRe); f != "" {
		why = append(why, "the code uses it ("+f+")")
	}
	if strings.Contains(in.App.Extra["netlify_redirect_conditions"], "Role") {
		why = append(why, "redirects are gated by Role")
	}
	if len(why) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The site uses Netlify Identity: " + strings.Join(why, ", ") + ". Its users, logins and role-based redirects exist only on Netlify.",
		Fix:    "Move sign-in to an auth provider or library you run (e.g. Auth.js, Clerk, Supabase Auth), and export the users from Netlify first.",
	}}
}

var netlifyBlobsRe = regexp.MustCompile(`@netlify/blobs`)

func checkNetlifyBlobs(in Input) []Finding {
	f := netlifyGrep(in, netlifyBlobsRe, ".json")
	if f == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The site uses Netlify Blobs (" + f + "), Netlify's key-value store. It isn't available off Netlify, and its data isn't copied.",
		Fix:    "Switch to S3-compatible storage or a database, and copy the blobs out with the Netlify CLI (netlify blobs:list, blobs:get) before cutover.",
	}}
}

var netlifyImagesRe = regexp.MustCompile(`/\.netlify/images`)

func checkNetlifyImages(in Input) []Finding {
	var where []string
	if f := in.App.Extra["netlify_image_cdn"]; f != "" {
		where = append(where, f)
	}
	if f := netlifyGrep(in, netlifyImagesRe); f != "" {
		where = append(where, "/.netlify/images in "+f)
	}
	if len(where) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The site resizes images with Netlify Image CDN (" + strings.Join(where, ", ") + "). /.netlify/images URLs return 404 on the server.",
		Fix:    "Serve pre-sized images, use the framework's own optimizer (next/image with sharp under next start), or an image proxy such as imgproxy.",
	}}
}

func checkNetlifySplit(in Input) []Finding {
	if in.App.Extra["netlify_split_test"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The site has an active split test: Netlify sent a share of visitors to another branch's deploy. The server deploys the production branch only.",
		Fix:    "End the test on Netlify and merge the winner before cutover, or run the experiment in the app (a feature flag).",
	}}
}

func checkNetlifyPlugins(in Input) []Finding {
	p := in.App.Extra["netlify_plugins"]
	if p == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "netlify.toml runs build plugins (" + strings.ReplaceAll(p, ",", ", ") + "). They hook into Netlify's build and don't run on the server.",
		Fix:    "Replace each with a step in the build command, or drop it if it only reported to Netlify (Lighthouse, cache, sitemap submit).",
	}}
}

func checkNetlifyRedirects(in Input) []Finding {
	x := in.App.Extra
	var out []Finding
	if r := x["netlify_routing"]; r != "" {
		out = append(out, Finding{Severity: Warning,
			Detail: "Netlify's edge applied the site's " + strings.ReplaceAll(r, ",", ", ") + " (netlify.toml, _redirects, _headers). The server's Caddy doesn't (a single-page-app /* /index.html 200 rule is the exception, and is handled).",
			Fix:    "Add them to the app's Caddyfile.tmpl (redir, rewrite, header directives), or to the framework's own config (next.config redirects/rewrites/headers).",
		})
	}
	if c := x["netlify_redirect_conditions"]; c != "" {
		out = append(out, Finding{Severity: Warning, Title: "Redirects with conditions",
			Detail: "Some redirects only apply for a " + strings.ReplaceAll(c, ",", ", ") + " condition. Netlify's edge knew the visitor's country, language, Identity role and cookies; Caddy has none of that built in.",
			Fix:    "Handle them in the app (Accept-Language, a GeoIP lookup, your own auth), or with a Caddy plugin such as a MaxMind GeoIP matcher.",
		})
	}
	if p := x["netlify_proxies"]; p != "" {
		out = append(out, Finding{Severity: Warning, Title: "Proxy rewrites to other sites",
			Detail: "Netlify proxied " + strings.ReplaceAll(p, ",", ", ") + " (a 200 rewrite to an external URL; signed ones carried a JWS header). Without them those paths return 404.",
			Fix:    "Add a reverse_proxy block per path to the app's Caddyfile.tmpl (with header_up Host for the upstream), or call the upstream from the app.",
		})
	}
	return out
}

func checkNetlifyPreviews(in Input) []Finding {
	on := false
	for _, c := range in.App.Components {
		on = on || (c.Build.Git != nil && c.Build.Git.DeployOnPush)
	}
	if !on {
		return nil
	}
	f := Finding{Severity: Info,
		Detail: "Netlify built a Deploy Preview for every pull request and could build branch deploys. The server runs the production branch only; see deploy-on-push for how pushes to it redeploy.",
		Fix:    "Keep previews on Netlify while you test, or use your CI to build pull requests.",
	}
	if c := in.App.Extra["netlify_contexts"]; c != "" {
		f.Detail += " netlify.toml has settings for other contexts (" + strings.ReplaceAll(c, ",", ", ") + "): only [build] and [context.production] are used."
	}
	return []Finding{f}
}

func checkNetlifyEnv(in Input) []Finding {
	x := in.App.Extra
	var out []Finding
	if u := x["netlify_unreadable_env"]; u != "" {
		out = append(out, Finding{Severity: Warning, Title: "Secret values can't be read back",
			Detail: "These variables are marked Contains secret values, so Netlify's API returns no production value: " + strings.ReplaceAll(u, ",", ", ") + ".",
			Fix:    "Put their values in your --env-file.",
		})
	}
	if c := x["netlify_env_contexts"]; c != "" {
		out = append(out, Finding{Severity: Info, Handled: true,
			Detail: "Some variables have values for other deploy contexts (Deploy Previews, branch deploys, local dev): " + strings.ReplaceAll(c, ",", ", ") + ". Only the production value moves (or the all-contexts one); a variable with no production value is left out.",
		})
	}
	if s := x["netlify_env_scopes"]; s != "" {
		out = append(out, Finding{Severity: Info, Handled: true,
			Detail: "Some variables were limited to scopes: " + strings.ReplaceAll(s, ",", ", ") + ". Builds-only ones are set during the build, the others while the app runs.",
		})
	}
	if x["netlify_api"] != "" {
		out = append(out, Finding{Severity: Info,
			Detail: "Only variables set on the site are read. Shared variables set on the team (Team settings > Environment variables) aren't, nor ones in netlify.toml.",
			Fix:    "Add the shared ones the site needs to your --env-file.",
		})
	}
	return out
}

var netlifyEnvRe = regexp.MustCompile(`(process\.env|import\.meta\.env|Netlify\.env\.get\()\.?\(?["']?(NETLIFY|CONTEXT|DEPLOY_URL|DEPLOY_PRIME_URL|DEPLOY_ID|SITE_NAME|SITE_ID|BUILD_ID|COMMIT_REF|REVIEW_ID|PULL_REQUEST|HEAD|BRANCH)\b`)

func checkNetlifySystemEnv(in Input) []Finding {
	const names = "NETLIFY, CONTEXT, URL, DEPLOY_URL, DEPLOY_PRIME_URL, SITE_NAME, SITE_ID, BRANCH, COMMIT_REF and the other read-only build variables"
	if netlifyDir(in) == "" {
		return []Finding{{Severity: Info,
			Detail: "Netlify set " + names + " during builds. They aren't set on the server.",
			Fix:    "Analyze with the repo checked out (--repo) so PaaSOut can check whether the code reads them."}}
	}
	f := netlifyGrep(in, netlifyEnvRe)
	if f == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The code reads Netlify's build variables (" + f + "): Netlify set " + names + ". They aren't set on the server.",
		Fix:    "Set the ones it uses in --env-file (e.g. CONTEXT=production, URL=<your domain>), or switch the code to your own names.",
	}}
}

func checkNetlifyAdapter(in Input) []Finding {
	fw := in.App.Extra["netlify_adapter"]
	if fw == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: fw + " deploys to Netlify through a Netlify adapter (@astrojs/netlify, @sveltejs/adapter-netlify, @netlify/remix-adapter, ...), whose server output only runs on Netlify Functions.",
		Fix:    "Switch to the framework's Node adapter (e.g. @astrojs/node, @sveltejs/adapter-node) with a start script that listens on $PORT, and analyze again; a fully static build needs no adapter.",
	}}
}

func checkNetlifyTOMLOnly(in Input) []Finding {
	if in.App.Extra["netlify_toml"] == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "netlify.toml and the repo don't hold the site's environment variables (beyond [build.environment]) or its domains: those live on Netlify.",
		Fix:    "Analyze netlify:<site> (`paasout sources apps netlify` lists them) to read them, or supply the variables with --env-file.",
	}}
}

// checkNetlifyBaseDir: Netlify's API doesn't return a site's base directory, so a site read
// from the API is built from the repo root. A monorepo site built from a subfolder isn't.
func checkNetlifyBaseDir(in Input) []Finding {
	if in.App.Extra["netlify_api"] == "" || in.App.Extra["netlify_toml"] != "" {
		return nil
	}
	return []Finding{{Severity: Info,
		Detail: "Netlify's API doesn't say which folder of the repo the site builds from, so PaaSOut builds it from the repo root.",
		Fix:    "If the site lives in a subfolder (a monorepo), analyze its netlify.toml instead (`paasout analyze <checkout>/<subfolder>/netlify.toml`), or check the build in the plan's preview before cutover.",
	}}
}
