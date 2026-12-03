package vercel

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// Kind is this source's Origin.Kind (API and vercel.json alike).
const Kind = "vercel"

// ServicePort is the port server frameworks listen on (the runtime sets PORT to it).
const ServicePort = 3000

// Spec is what the API or a vercel.json (plus the repo) says about a project.
type Spec struct {
	Name           string
	ID             string
	Ref            string
	Framework      string // Vercel's framework slug, "" for Other
	RootDirectory  string
	BuildCommand   string
	InstallCommand string
	OutputDir      string
	Git            *model.GitSource
	Crons          []Cron
	Env            []model.EnvVar
	Domains        []model.Domain
	// From a checkout, when there is one.
	StartScript bool   // package.json has a start script
	Lockfile    string // npm, pnpm, yarn, bun
	SPA         bool   // a catch-all rewrite to /index.html
	Extra       map[string]string
}

// staticOutput is Vercel's default output directory per static framework preset.
var staticOutput = map[string]string{
	"vite": "dist", "create-react-app": "build", "astro": "dist", "gatsby": "public", "hugo": "public",
	"jekyll": "_site", "eleventy": "_site", "docusaurus": "build", "docusaurus-2": "build",
	"vitepress": "docs/.vitepress/dist", "vuepress": "docs/.vuepress/dist", "svelte": "public", "vue": "dist",
	"angular": "dist", "ember": "dist", "preact": "build", "parcel": "dist", "zola": "public",
	"storybook": "storybook-static", "gridsome": "dist", "hexo": "public", "stencil": "www", "polymer": "build",
	"ionic-react": "build", "ionic-angular": "www", "umijs": "dist", "scully": "dist/static", "brunch": "public",
	"middleman": "build", "saber": "public", "dojo": "output/dist", "sanity": "dist", "sanity-v2": "dist", "": "public",
}

// nonNodeStatic are static generators whose build needs a toolchain other than Node.
var nonNodeStatic = map[string]string{"hugo": "hugo", "jekyll": "bundle exec jekyll build", "zola": "zola build", "middleman": "bundle exec middleman build"}

// nodeServers are server frameworks that run as a Node process with npm start.
var nodeServers = map[string]bool{
	"nextjs": true, "nuxtjs": true, "sveltekit": true, "sveltekit-1": true, "remix": true, "react-router": true,
	"solidstart": true, "solidstart-1": true, "tanstack-start": true, "redwoodjs": true, "blitzjs": true,
	"hydrogen": true, "sapper": true, "express": true, "hono": true, "fastify": true, "nestjs": true, "koa": true,
	"h3": true, "nitro": true, "elysia": true, "node": true, "bun": true,
}

// vercelAdapters are server frameworks whose Vercel build uses a Vercel-specific adapter.
var vercelAdapters = map[string]bool{"sveltekit": true, "sveltekit-1": true, "remix": true, "react-router": true, "solidstart": true, "solidstart-1": true, "tanstack-start": true, "hydrogen": true}

// Translate maps a project spec to the canonical model: a static site for static frameworks,
// a Node service for server ones, and one scheduled job per cron that calls the path.
func Translate(s *Spec) (*model.App, error) {
	if s.Git == nil {
		return nil, fmt.Errorf("project %s isn't connected to a git repository (deployed with the vercel CLI?): connect it under Settings > Git, or analyze the repo's vercel.json", s.Name)
	}
	app := &model.App{Name: s.Name, Source: model.Origin{Kind: Kind, Ref: s.Ref, ID: s.ID}, Env: s.Env, Domains: s.Domains, Extra: map[string]string{}}
	for k, v := range s.Extra {
		app.Extra[k] = v
	}
	app.Extra["framework"] = s.Framework
	if s.Framework == "" {
		app.Extra["framework"] = "other"
	}
	build := model.Build{Git: s.Git, SourceDir: strings.Trim(s.RootDirectory, "/")}
	install := s.InstallCommand
	if install == "" {
		install = InstallFor(s.Lockfile)
	} else if (strings.HasPrefix(install, "pnpm") || strings.HasPrefix(install, "yarn")) && !strings.Contains(install, "corepack") {
		install = "corepack enable && " + install // the node image has npm only; Vercel had all three
	}

	var main model.Component
	_, static := staticOutput[s.Framework]
	switch {
	case static && !nodeServers[s.Framework]:
		main = model.Component{Name: "site", Kind: model.KindStaticSite, Build: build, OutputDir: s.OutputDir}
		if main.OutputDir == "" {
			main.OutputDir = staticOutput[s.Framework]
		}
		cmd := s.BuildCommand
		if tool, ok := nonNodeStatic[s.Framework]; ok {
			app.Extra["static_toolchain"] = s.Framework
			if cmd == "" {
				cmd = tool
			}
		} else {
			if cmd == "" {
				cmd = "npm run build"
			}
			// Vercel runs build commands with the project's node_modules/.bin on PATH.
			cmd = `export PATH="$PWD/node_modules/.bin:$PATH" && ` + install + " && " + cmd
		}
		main.Build.Command = cmd
		if s.SPA {
			main.CatchAll = "index.html"
		}
	default:
		main = model.Component{Name: "web", Kind: model.KindService, Build: build, HTTPPort: ServicePort, Instances: 1}
		main.Build.Buildpack = "node-js"
		main.Build.Command = s.BuildCommand
		main.Command = "npm start"
		if s.Framework == "nextjs" && s.Lockfile != "" && !s.StartScript {
			main.Command = "npx next start" // a checkout without a start script
		}
		if s.InstallCommand != "" {
			app.Unmapped = append(app.Unmapped, "installCommand")
		}
		if !nodeServers[s.Framework] {
			app.Extra["framework_unsupported"] = s.Framework // python, go, ruby, ...: a buildpack guess
			main.Command = ""
		}
		if vercelAdapters[s.Framework] {
			app.Extra["vercel_adapter"] = s.Framework
		}
	}
	app.Components = append(app.Components, main)

	// Vercel calls each cron path with a GET on production (https://vercel.com/docs/cron-jobs);
	// here a job in the web image does the same against the service over the app's network.
	if len(s.Crons) > 0 {
		app.Extra["vercel_crons"] = fmt.Sprint(len(s.Crons))
		if main.Kind != model.KindService {
			app.Extra["vercel_crons_without_server"] = "set"
		}
	}
	if main.Kind == model.KindService {
		secret := false
		for _, e := range s.Env {
			secret = secret || e.Key == "CRON_SECRET"
		}
		seen := map[string]bool{}
		for _, c := range s.Crons {
			name := cronName(c.Path)
			for i := 2; seen[name]; i++ {
				name = fmt.Sprintf("%s-%d", cronName(c.Path), i)
			}
			seen[name] = true
			app.Components = append(app.Components, model.Component{
				Name: name, Kind: model.KindJob, Trigger: model.TriggerSchedule, Schedule: c.Schedule, TimeZone: "UTC",
				Build: main.Build, Command: cronCommand(main.Name, c.Path, secret),
			})
		}
	}
	sort.Strings(app.Unmapped)
	return app, nil
}

// StaticOutputDir is a static framework's default output directory (ok is false for a
// framework that isn't a static generator). Other sources that use Vercel's framework slugs
// (Netlify) share these tables.
func StaticOutputDir(framework string) (dir string, ok bool) {
	dir, ok = staticOutput[framework]
	return dir, ok && !nodeServers[framework]
}

// NodeServer reports whether a framework runs as a Node server started with npm start.
func NodeServer(framework string) bool { return nodeServers[framework] }

// StaticToolchain is the build command of a static generator that needs a toolchain other
// than Node (hugo, jekyll, ...).
func StaticToolchain(framework string) (cmd string, ok bool) {
	cmd, ok = nonNodeStatic[framework]
	return cmd, ok
}

// InstallFor is the install command for a lockfile (npm, pnpm, yarn, bun, "" for none).
func InstallFor(lockfile string) string {
	switch lockfile {
	case "pnpm":
		return "corepack enable && pnpm install --frozen-lockfile"
	case "yarn":
		return "corepack enable && yarn install --frozen-lockfile"
	case "npm":
		return "npm ci"
	}
	return "npm install"
}

var cronNameRe = regexp.MustCompile(`[^a-z0-9]+`)

func cronName(p string) string {
	path, _, _ := strings.Cut(p, "?")
	n := strings.Trim(cronNameRe.ReplaceAllString(strings.ToLower(path), "-"), "-")
	if n == "" {
		n = "root"
	}
	return "cron-" + n
}

var safePath = regexp.MustCompile(`^/[A-Za-z0-9/_\-.~%?=&]*$`)

// cronCommand calls the path on the service with Node's fetch (every Node image has it; not
// every image has curl), sending the same User-Agent as Vercel and, when the project has a
// CRON_SECRET, the same Authorization header. It uses no shell variables, so the runtime's
// files needn't escape anything.
func cronCommand(service, path string, secret bool) string {
	if !safePath.MatchString(path) {
		path = "/"
	}
	js := `const h={"user-agent":"vercel-cron/1.0"};`
	if secret {
		js += `if(process.env.CRON_SECRET)h.authorization="Bearer "+process.env.CRON_SECRET;`
	}
	js += fmt.Sprintf(`fetch("http://%s:%d%s",{headers:h}).then(r=>{console.log(r.status);process.exit(r.ok?0:1)},e=>{console.error(e.message);process.exit(1)})`, service, ServicePort, path)
	return "node -e '" + js + "'"
}
