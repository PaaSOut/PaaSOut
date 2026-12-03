package migrate

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
)

// Opting out part by part: --keep NAME leaves a component on the old platform, or a database
// where it is, while the rest moves. Kept components are taken out of the model once, here,
// before any runtime generates files, so no runtime (and no export) ever sees them.

// Placement says whether one component or database moves to the server or stays.
type Placement struct {
	Name   string `json:"name"`
	Type   string `json:"type"` // component or database
	Kind   string `json:"kind"` // service, worker, job, static_site; or the database engine
	Moves  bool   `json:"moves"`
	Detail string `json:"detail"`         // e.g. "moves to the server", "stays on App Platform (--keep)"
	Hint   string `json:"hint,omitempty"` // how to change it, e.g. "--keep web leaves it on App Platform"
}

// Text renders a placement as "moves to the server (--keep web leaves it on ...)".
func (p Placement) Text() string {
	if p.Hint == "" {
		return p.Detail
	}
	return p.Detail + " (" + p.Hint + ")"
}

// Line renders a placement as one line of a list: "database db [postgres]: stays where it is ...".
func (p Placement) Line() string {
	what := p.Name
	if p.Type == "database" {
		what = "database " + p.Name
	}
	return what + " [" + p.Kind + "]: " + p.Text()
}

// Kept is the result of applying --keep to an app.
type Kept struct {
	// App is what moves: the app without the kept components (the full app when none is kept).
	App *model.App
	// Components stay on the old platform; PaaSOut neither generates nor deploys them.
	Components []model.Component
	// Findings explain what keeping them means for the parts that move.
	Findings  []gotchas.Finding
	Placement []Placement
	full      *model.App
}

// Keep applies --keep to an app read from its source (after dbenv.Infer, so inferred databases
// can be named): it checks the names, marks kept databases, and splits off kept components.
func Keep(app *model.App, names []string) (*Kept, error) {
	keep, err := markKept(app, names)
	if err != nil {
		return nil, err
	}
	return split(app, keep), nil
}

// KeepNames tidies --keep values: comma-separated lists split, blanks and duplicates dropped,
// sorted (so the order they're given in doesn't change the plan id).
func KeepNames(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		for _, part := range strings.Split(n, ",") {
			if part = strings.TrimSpace(part); part != "" && !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	sort.Strings(out)
	return out
}

// PlatformTitle names the old platform for people.
func PlatformTitle(kind string) string {
	switch kind {
	case "digitalocean-app-platform":
		return "App Platform"
	case "heroku":
		return "Heroku"
	case "render":
		return "Render"
	case "railway":
		return "Railway"
	case "fly-io":
		return "Fly.io"
	case "vercel":
		return "Vercel"
	case "netlify":
		return "Netlify"
	case "docker-compose":
		return "the old host"
	}
	if kind == "" {
		return "the old platform"
	}
	return kind
}

// markKept checks the --keep names and marks kept databases (before dbenv.Move, which then
// leaves them attached). It refuses unknown names, a database with nothing outside the app to
// keep, and keeping every component.
func markKept(app *model.App, names []string) (map[string]bool, error) {
	names = KeepNames(names)
	if len(names) == 0 {
		return nil, nil
	}
	plat := PlatformTitle(app.Source.Kind)
	keep := map[string]bool{}
	for _, n := range names {
		if app.Component(n) != nil {
			keep[n] = true
			continue
		}
		d := findDB(app, n)
		if d == nil {
			return nil, commands.Errorf("BAD_FLAG", commands.ExitUsage, "--keep takes the names `paasout analyze` shows: "+validNames(app),
				"--keep %s: the app has no component or database called %q", n, n)
		}
		if !d.Managed {
			return nil, commands.Errorf("BAD_FLAG", commands.ExitUsage,
				"drop --keep "+n+" (PaaSOut recreates it on the server, empty); if its data matters, move it to a managed database on "+plat+" first, then --keep keeps that one",
				"--keep %s: %s is a dev database that lives inside the app on %s, so there's no separate database to keep", n, n, plat)
		}
		d.Kept = true
		keep[n] = true
	}
	left := 0
	for _, c := range app.Components {
		if !keep[c.Name] {
			left++
		}
	}
	if left == 0 && len(app.Components) > 0 {
		return nil, commands.Errorf("BAD_FLAG", commands.ExitUsage, "keep fewer components: at least one must move to the server",
			"nothing left to move: --keep covers every component of %s", app.Name)
	}
	return keep, nil
}

func findDB(app *model.App, name string) *model.Database {
	for i := range app.Databases {
		if app.Databases[i].Name == name {
			return &app.Databases[i]
		}
	}
	return nil
}

func validNames(app *model.App) string {
	var comps, dbs []string
	for _, c := range app.Components {
		comps = append(comps, c.Name)
	}
	for _, d := range app.Databases {
		dbs = append(dbs, d.Name)
	}
	out := "components " + strings.Join(comps, ", ")
	if len(dbs) > 0 {
		out += "; databases " + strings.Join(dbs, ", ")
	}
	return out
}

// placements lists every component and database with where it ends up.
func placements(app *model.App, keep map[string]bool) []Placement {
	plat := PlatformTitle(app.Source.Kind)
	var out []Placement
	for _, c := range app.Components {
		p := Placement{Name: c.Name, Type: "component", Kind: string(c.Kind)}
		if keep[c.Name] {
			p.Detail = "stays on " + plat + " (--keep)"
		} else {
			p.Moves, p.Detail, p.Hint = true, "moves to the server", "--keep "+c.Name+" leaves it on "+plat
		}
		out = append(out, p)
	}
	for _, d := range app.Databases {
		p := Placement{Name: d.Name, Type: "database", Kind: string(d.Engine)}
		switch {
		case d.Kept:
			p.Detail = "stays where it is, attached (--keep)"
		case d.Moved:
			p.Moves, p.Detail, p.Hint = true, "moves to the server, data copied", "--keep "+d.Name+" leaves it where it is"
			if !dbenv.Copyable(d.Engine) {
				p.Detail = "moves to the server, starts empty"
			}
		case !d.Managed:
			p.Moves, p.Detail = true, "recreated on the server, empty"
		case movable(d.Engine):
			p.Detail, p.Hint = "stays where it is, attached", "--databases move moves it"
		default:
			p.Detail = "stays where it is, attached"
		}
		out = append(out, p)
	}
	return out
}

func movable(e model.Engine) bool {
	switch e {
	case model.EnginePostgres, model.EngineMySQL, model.EngineRedis, model.EngineValkey:
		return true
	}
	return false
}

// split takes the kept components out of the app. The returned App is a copy (the source app is
// left as it was): variables that pointed at a kept component are resolved to where it stays,
// or become values the user supplies; domains only kept components answer on stay behind.
func split(app *model.App, keep map[string]bool) *Kept {
	k := &Kept{App: app, full: app, Placement: placements(app, keep)}
	for _, c := range app.Components {
		if keep[c.Name] {
			k.Components = append(k.Components, c)
		}
	}
	if len(k.Components) == 0 {
		return k
	}
	plat := PlatformTitle(app.Source.Kind)
	eff := effectiveRoutes(app)
	moved := *app
	moved.Env = append([]model.EnvVar(nil), app.Env...)
	moved.Databases = append([]model.Database(nil), app.Databases...)
	moved.Components = nil
	var movedRoutes []model.Route
	for _, c := range app.Components {
		if keep[c.Name] {
			continue
		}
		c.Env = append([]model.EnvVar(nil), c.Env...)
		moved.Components = append(moved.Components, c)
		movedRoutes = append(movedRoutes, eff[c.Name]...)
	}

	// Domains: one moves when a moving component answers on it and no kept component owns it
	// whole (a host-specific route at /).
	ownedByKept := map[string]bool{}
	for _, c := range k.Components {
		for _, r := range eff[c.Name] {
			if r.Domain != "" && strings.TrimSuffix(r.Path, "/") == "" {
				ownedByKept[r.Domain] = true
			}
		}
	}
	moved.Domains = nil
	var stayDomains []string
	for _, d := range app.Domains {
		served := false
		for _, r := range movedRoutes {
			served = served || r.Domain == "" || r.Domain == d.Name
		}
		if served && !ownedByKept[d.Name] {
			moved.Domains = append(moved.Domains, d)
		} else {
			stayDomains = append(stayDomains, d.Name)
		}
	}

	// Paths of kept components on hosts that move: the new server won't serve them.
	for _, c := range k.Components {
		var paths []string
		for _, r := range eff[c.Name] {
			if r.Domain != "" && ownedByKept[r.Domain] {
				continue
			}
			for _, m := range movedRoutes {
				if r.Domain == "" || m.Domain == "" || r.Domain == m.Domain {
					paths = append(paths, routeLabel(r))
					break
				}
			}
		}
		if len(paths) > 0 {
			k.Findings = append(k.Findings, gotchas.Finding{Rule: "kept-shared-domain", Severity: gotchas.Warning, Components: []string{c.Name},
				Title:  "A kept component shares a domain with what moves",
				Detail: fmt.Sprintf("%s stays on %s but answers on %s, on the same host as components that move. Once DNS points at the new server, those paths aren't served there.", c.Name, plat, strings.Join(paths, ", ")),
				Fix:    fmt.Sprintf("Give %s its own domain on %s (e.g. %s.<your-domain>) and point links and callers at it before cutover; or don't keep it.", c.Name, plat, compSlug(c.Name))})
		}
	}

	// If no moving component has a route of its own, a runtime would make the first public one
	// the site. That's only right if it was the site on the platform.
	anyRoutes := false
	for _, c := range moved.Components {
		anyRoutes = anyRoutes || len(c.Routes) > 0
	}
	if !anyRoutes {
		for i := range moved.Components {
			c := &moved.Components[i]
			if isHTTP(c) && !c.Private && len(eff[c.Name]) == 0 {
				c.Private = true
			}
		}
	}

	// Variables of what moves that point at a kept component.
	urls := map[string]string{}
	for _, c := range k.Components {
		if u := keptPublicURL(app, c, eff[c.Name], stayDomains); u != "" {
			urls[c.Name] = u
		}
	}
	// Only kept components: a kept database's ${name.*} variables are handled like any database
	// that stays where it is (the env file supplies its connection values).
	keptComps := map[string]bool{}
	for _, c := range k.Components {
		keptComps[c.Name] = true
	}
	var resolved, ask, private []string
	fix := func(env []model.EnvVar) {
		for i := range env {
			e := &env[i]
			r, a, p := rewriteKeptRefs(e, keptComps, k.Components, urls)
			resolved, ask, private = append(resolved, r...), append(ask, a...), append(private, p...)
		}
	}
	fix(moved.Env)
	for i := range moved.Components {
		fix(moved.Components[i].Env)
	}
	if len(resolved) > 0 {
		k.Findings = append(k.Findings, gotchas.Finding{Rule: "kept-public-url", Severity: gotchas.Info, Handled: true,
			Title:  "URLs of kept components point where they stay",
			Detail: "These variables now hold the kept component's public URL on " + plat + ": " + strings.Join(dedupe(resolved), "; ") + "."})
	}
	if len(ask) > 0 {
		k.Findings = append(k.Findings, gotchas.Finding{Rule: "kept-public-url", Severity: gotchas.Warning,
			Title:  "Where does the kept component answer?",
			Detail: "These variables use a kept component's ${<name>.PUBLIC_URL}, and PaaSOut doesn't know that URL on " + plat + ": " + strings.Join(dedupe(ask), "; ") + ".",
			Fix:    "Put each one in your --env-file with the component's public URL on " + plat + "."})
	}
	if len(private) > 0 {
		k.Findings = append(k.Findings, gotchas.Finding{Rule: "kept-private-address", Severity: gotchas.Warning,
			Title:  "Moving components call a kept one on the platform's private network",
			Detail: "These variables reach a kept component by its private address on " + plat + ", which the new server isn't on: " + strings.Join(dedupe(private), "; ") + ". PaaSOut now asks you for their values.",
			Fix:    "Put each one in your --env-file with the kept component's public URL (the whole value, including any path or port it added). A component with no public route on " + plat + " needs one first, or don't keep it."})
	}

	// A kept component on a database that moves would write to the old one after cutover.
	for _, c := range k.Components {
		var dbs []string
		for _, e := range app.EffectiveEnv(&c) {
			for _, b := range e.Bindings {
				obj, _, _ := strings.Cut(b, ".")
				if d := findDB(app, obj); d != nil && d.Moved {
					dbs = append(dbs, d.Name)
				}
			}
		}
		if dbs = dedupe(dbs); len(dbs) > 0 {
			k.Findings = append(k.Findings, gotchas.Finding{Rule: "kept-uses-moved-database", Severity: gotchas.Warning, Components: []string{c.Name},
				Title:  "A kept component uses a database that moves",
				Detail: fmt.Sprintf("%s stays on %s and uses %s, which moves to the server. After cutover it keeps writing to the old database while the rest of the app uses the new one.", c.Name, plat, strings.Join(dbs, ", ")),
				Fix:    fmt.Sprintf("Add --keep %s so the database stays where it is for both; or don't keep %s.", strings.Join(dbs, " --keep "), c.Name)})
		}
	}

	var names []string
	for _, c := range k.Components {
		names = append(names, c.Name)
	}
	k.Findings = append(k.Findings, gotchas.Finding{Rule: "kept-components", Severity: gotchas.Info, Handled: true, Components: names,
		Title:  "Components that stay on " + plat,
		Detail: strings.Join(names, ", ") + " stay on " + plat + " (--keep). PaaSOut doesn't build, deploy or size the server for them; they keep running and billing there.",
		Fix:    "Keep them running on " + plat + ". To move one later, plan again without its --keep."})
	k.App = &moved
	return k
}

// effectiveRoutes are the routes each HTTP component answers on, including the implicit "/" of
// the first public one when the app has no routes at all (as every runtime does).
func effectiveRoutes(app *model.App) map[string][]model.Route {
	anyRoutes := false
	for _, c := range app.Components {
		anyRoutes = anyRoutes || len(c.Routes) > 0
	}
	out := map[string][]model.Route{}
	first := true
	for i := range app.Components {
		c := &app.Components[i]
		if !isHTTP(c) {
			continue
		}
		rs := c.Routes
		if !anyRoutes && first && !c.Private {
			rs, first = []model.Route{{Path: "/"}}, false
		}
		out[c.Name] = rs
	}
	return out
}

func isHTTP(c *model.Component) bool {
	return c.Kind == model.KindService || c.Kind == model.KindStaticSite
}

func routeLabel(r model.Route) string {
	p := r.Path
	if p == "" {
		p = "/"
	}
	if r.Domain != "" {
		return r.Domain + p
	}
	return p
}

// keptPublicURL is where a kept component still answers: a domain that stays on the platform,
// else the platform's own URL for the app (e.g. ondigitalocean.app), plus the route's path.
func keptPublicURL(app *model.App, c model.Component, routes []model.Route, stayDomains []string) string {
	if len(routes) == 0 || c.Private {
		return ""
	}
	stays := map[string]bool{}
	for _, d := range stayDomains {
		stays[d] = true
	}
	for _, r := range routes {
		p := strings.TrimSuffix(r.Path, "/")
		if r.Domain != "" && stays[r.Domain] {
			return "https://" + r.Domain + p
		}
		if r.Domain == "" && len(stayDomains) > 0 {
			host := stayDomains[0]
			for _, d := range app.Domains {
				if d.Primary && stays[d.Name] {
					host = d.Name
				}
			}
			if !strings.HasPrefix(host, "*.") {
				return "https://" + host + p
			}
		}
	}
	if base := app.Extra["platform_url"]; base != "" {
		return strings.TrimSuffix(base, "/") + strings.TrimSuffix(routes[0].Path, "/")
	}
	return ""
}

// rewriteKeptRefs fixes one variable of a moving component that points at a kept component:
// ${kept.PUBLIC_URL} becomes its known URL; anything else (a private URL or hostname, an unknown
// public URL) becomes a value the user supplies. It returns descriptions (names only) of what it did.
func rewriteKeptRefs(e *model.EnvVar, keep map[string]bool, kept []model.Component, urls map[string]string) (resolved, ask, private []string) {
	if e.Secret {
		return nil, nil, nil
	}
	var refs []string
	for _, b := range e.Bindings {
		if obj, _, _ := strings.Cut(b, "."); keep[obj] {
			refs = append(refs, b)
		}
	}
	if len(refs) == 0 {
		// A literal private hostname (api.internal, http://api:3000, ...) of a kept component.
		for _, c := range kept {
			if privateHostRe(c.Name).MatchString(e.Value) {
				private = append(private, e.Key+" (names "+c.Name+")")
				supplied(e)
				return nil, nil, private
			}
		}
		return nil, nil, nil
	}
	value, unresolved := e.Value, false
	var why []string
	for _, b := range refs {
		obj, field, _ := strings.Cut(b, ".")
		if u, ok := urls[obj]; ok && field == "PUBLIC_URL" {
			value = strings.ReplaceAll(value, "${"+b+"}", u)
			why = append(why, e.Key+" = "+u)
			continue
		}
		unresolved = true
		if field == "PUBLIC_URL" {
			ask = append(ask, e.Key+" (${"+b+"})")
		} else {
			private = append(private, e.Key+" (${"+b+"})")
		}
	}
	if unresolved {
		supplied(e)
		return nil, ask, private
	}
	e.Value = value
	var rest []string
	for _, b := range e.Bindings {
		if obj, _, _ := strings.Cut(b, "."); !keep[obj] {
			rest = append(rest, b)
		}
	}
	e.Bindings = rest
	return why, nil, nil
}

// supplied turns a variable into one whose value comes from the env file, like a secret.
func supplied(e *model.EnvVar) {
	e.Value, e.Secret, e.Bindings, e.FromSource = "", true, nil, false
}

func privateHostRe(name string) *regexp.Regexp {
	n := regexp.QuoteMeta(strings.ToLower(name))
	return regexp.MustCompile(`(?i)(^|[^a-z0-9.-])` + n + `(\.[a-z0-9-]+)*\.(internal|flycast)\b|://` + n + `(:\d+)?(/|$)|^` + n + `:\d+$`)
}

func compSlug(s string) string {
	return strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
