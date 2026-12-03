package netlify

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/sources/vercel"
)

// Kind is this source's Origin.Kind (API and netlify.toml alike).
const Kind = "netlify"

// ServicePort is the port server frameworks listen on (the runtime sets PORT to it).
const ServicePort = 3000

// Spec is what the API or a netlify.toml (plus the repo) says about a site.
type Spec struct {
	Name      string
	ID        string
	Ref       string
	Framework string // Vercel's framework slug (shared tables), "" for none
	Base      string // base directory, within the repo
	Publish   string // publish directory, relative to Base
	Command   string // build command
	Git       *model.GitSource
	Env       []model.EnvVar
	Domains   []model.Domain
	// From a checkout, when there is one.
	StartScript bool
	Lockfile    string
	SPA         bool // a /* /index.html 200 rewrite
	Extra       map[string]string
}

// apiFrameworks maps the framework ids Netlify reports for a deploy to Vercel's slugs, where
// they differ.
var apiFrameworks = map[string]string{
	"next": "nextjs", "nuxt": "nuxtjs", "nuxt3": "nuxtjs", "svelte-kit": "sveltekit", "solid-start": "solidstart",
	"cra": "create-react-app", "docusaurus-v2": "docusaurus-2", "react-router": "react-router",
}

// adapterFrameworks are server frameworks that deploy to Netlify through a Netlify adapter
// (its output only runs on Netlify). Next.js needs none (next start serves it), nor Nuxt
// (Nitro picks its Node preset off Netlify). A checkout says for sure (netlifyAdapters).
var adapterFrameworks = map[string]bool{"sveltekit": true, "remix": true, "react-router": true, "solidstart": true, "tanstack-start": true}

// Translate maps a site spec to the canonical model: a static site, or a Node service for a
// server framework. Functions aren't converted; gotcha rules flag them.
func Translate(s *Spec) (*model.App, error) {
	if s.Git == nil {
		return nil, fmt.Errorf("site %s isn't linked to a git repository (deployed with netlify deploy or drag and drop?): link it under Project configuration > Build & deploy, or analyze the repo's netlify.toml", s.Name)
	}
	app := &model.App{Name: s.Name, Source: model.Origin{Kind: Kind, Ref: s.Ref, ID: s.ID}, Env: s.Env, Domains: s.Domains, Extra: map[string]string{}}
	for k, v := range s.Extra {
		app.Extra[k] = v
	}
	app.Extra["framework"] = s.Framework
	if s.Framework == "" {
		app.Extra["framework"] = "other"
	}
	build := model.Build{Git: s.Git, SourceDir: strings.Trim(s.Base, "/")}

	var main model.Component
	if vercel.NodeServer(s.Framework) {
		main = model.Component{Name: "web", Kind: model.KindService, Build: build, HTTPPort: ServicePort, Instances: 1}
		main.Build.Buildpack = "node-js"
		main.Build.Command = s.Command
		main.Command = "npm start"
		if s.Framework == "nextjs" && s.Lockfile != "" && !s.StartScript {
			main.Command = "npx next start" // a checkout without a start script
		}
		if adapterFrameworks[s.Framework] && s.Extra["netlify_toml"] == "" {
			app.Extra["netlify_adapter"] = s.Framework // the API can't see the dependencies
		}
	} else {
		// Netlify serves anything else as files from the publish directory.
		main = model.Component{Name: "site", Kind: model.KindStaticSite, Build: build, OutputDir: strings.Trim(s.Publish, "/")}
		if main.OutputDir == "" {
			if dir, ok := vercel.StaticOutputDir(s.Framework); ok && s.Framework != "" {
				main.OutputDir = dir
			} else if s.Command == "" {
				main.OutputDir = "." // no build: the base directory is the site
			}
		}
		cmd := s.Command
		if tool, ok := vercel.StaticToolchain(s.Framework); ok {
			app.Extra["static_toolchain"] = s.Framework
			if cmd == "" {
				cmd = tool
			}
		} else if cmd != "" && s.Lockfile != "" {
			// Netlify installs the dependencies and puts node_modules/.bin on PATH.
			cmd = `export PATH="$PWD/node_modules/.bin:$PATH" && ` + vercel.InstallFor(s.Lockfile) + " && " + cmd
		} else if cmd != "" && s.Extra["netlify_toml"] == "" {
			// From the API, with no checkout to say whether there's a package.json.
			cmd = `export PATH="$PWD/node_modules/.bin:$PATH" && { [ ! -f package.json ] || npm install; } && ` + cmd
		}
		main.Build.Command = cmd
		if s.SPA {
			main.CatchAll = "index.html"
		}
	}
	app.Components = append(app.Components, main)
	sort.Strings(app.Unmapped)
	return app, nil
}

// joinSorted joins a set's keys.
func joinSorted(set map[string]bool) string {
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}
