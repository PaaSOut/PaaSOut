// Package heroku reads Heroku apps, from the Platform API (heroku:<app>) or from a Heroku-style
// repo checkout (app.json, Procfile, heroku.yml). Both produce Origin.Kind "heroku".
//
// Documentation followed:
//   - Platform API reference: https://devcenter.heroku.com/articles/platform-api-reference
//     (App, Formation, Config Vars, Add-on, Domain, Buildpack Installations, Release, Slug;
//     Accept: application/vnd.heroku+json; version=3; Range/Next-Range paging; {id, message} errors)
//   - Dyno types and memory: https://devcenter.heroku.com/articles/dyno-types
//   - app.json: https://devcenter.heroku.com/articles/app-json-schema
//   - Procfile: https://devcenter.heroku.com/articles/procfile
//   - heroku.yml: https://devcenter.heroku.com/articles/build-docker-images-heroku-yml
//   - Release phase: https://devcenter.heroku.com/articles/release-phase
package heroku

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// Kind is the Origin.Kind of every Heroku app.
const Kind = "heroku"

// WebPort is the port web processes are given in $PORT (Heroku picks one at random; any works).
const WebPort = 5000

// dynoMB is each Cedar dyno type's memory (lower-cased names).
var dynoMB = map[string]int{
	"free": 512, "hobby": 512, "eco": 512, "basic": 512, "standard-1x": 512, "standard-2x": 1024,
	"performance-m": 2560, "performance-l": 14336, "performance-l-ram": 30720, "performance-xl": 63488, "performance-2xl": 129024,
	"private-s": 1024, "private-m": 2560, "private-l": 14336, "private-l-ram": 30720, "private-xl": 63488, "private-2xl": 129024,
	"shield-s": 1024, "shield-m": 2560, "shield-l": 14336, "shield-l-ram": 30720, "shield-xl": 63488, "shield-2xl": 129024,
}

var firRe = regexp.MustCompile(`^dyno-(\d+)c-([\d.]+)gb$`)

// Memory returns the memory (MB) and vCPUs (0 when Heroku gives only a relative share) of a
// dyno size. An empty size is the default (512 MB).
func Memory(size string) (memMB int, cpus float64, ok bool) {
	s := strings.ToLower(strings.TrimSpace(size))
	if s == "" {
		return 512, 0, true
	}
	if mb, ok := dynoMB[s]; ok {
		return mb, 0, true
	}
	if m := firRe.FindStringSubmatch(s); m != nil {
		c, _ := strconv.ParseFloat(m[1], 64)
		g, _ := strconv.ParseFloat(m[2], 64)
		return int(g * 1024), c, true
	}
	return 0, 0, false
}

// addonKind describes a data add-on: its engine and the config var it sets.
type addonKind struct {
	Engine model.Engine
	Var    string
}

var dataAddons = map[string]addonKind{
	"heroku-postgresql": {model.EnginePostgres, "DATABASE_URL"},
	"heroku-redis":      {model.EngineRedis, "REDIS_URL"}, // Heroku Key-Value Store
	"rediscloud":        {model.EngineRedis, "REDISCLOUD_URL"},
	"redistogo":         {model.EngineRedis, "REDISTOGO_URL"},
	"openredis":         {model.EngineRedis, "OPENREDIS_URL"},
	"redisgreen":        {model.EngineRedis, "REDISGREEN_URL"},
	"jawsdb":            {model.EngineMySQL, "JAWSDB_URL"},
	"jawsdb-maria":      {model.EngineMySQL, "JAWSDB_MARIA_URL"},
	"cleardb":           {model.EngineMySQL, "CLEARDB_DATABASE_URL"},
	"mongolab":          {model.EngineMongo, "MONGODB_URI"},
}

// addon is one add-on, from the API or from app.json/heroku.yml.
type addon struct {
	Service string   // e.g. heroku-postgresql
	Plan    string   // e.g. heroku-postgresql:essential-0
	Name    string   // the add-on's own name (API) or attachment name (as:)
	Vars    []string // config vars it sets, when known
	Version string
}

// applyAddons records add-ons on the app: data add-ons become managed databases (their data stays
// at Heroku), the Scheduler is flagged, and the rest are listed in Extra["addons"].
func applyAddons(app *model.App, addons []addon) []string {
	var dbVars, others []string
	used := map[string]bool{}
	for _, a := range addons {
		svc := a.Service
		if svc == "" {
			svc, _, _ = strings.Cut(a.Plan, ":")
		}
		if svc == "scheduler" {
			app.Extra["scheduler"] = "1"
			continue
		}
		k, ok := dataAddons[svc]
		if !ok {
			others = append(others, a.Plan)
			continue
		}
		v := k.Var
		if len(a.Vars) > 0 {
			v = a.Vars[0]
		}
		name := strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(v, "_URL"), "_URI"))
		name = strings.ReplaceAll(name, "_", "-")
		for base, i := name, 2; used[name]; i++ {
			name = base + "-" + strconv.Itoa(i)
		}
		used[name] = true
		cluster := a.Name
		if cluster == "" {
			cluster = a.Plan
		}
		app.Databases = append(app.Databases, model.Database{
			Name: name, Engine: k.Engine, Version: a.Version, Managed: true, ClusterName: cluster,
			EnvKeys: map[string]string{"url": v}, // the config var the add-on sets
		})
		switch svc {
		case "heroku-postgresql":
			app.Extra["heroku_postgres"] = appendList(app.Extra["heroku_postgres"], v)
		case "heroku-redis":
			app.Extra["heroku_redis"] = appendList(app.Extra["heroku_redis"], v)
		}
		dbVars = append(dbVars, v)
	}
	if len(others) > 0 {
		sort.Strings(others)
		app.Extra["addons"] = strings.Join(others, ", ")
	}
	return dbVars
}

func appendList(list, v string) string {
	if list == "" {
		return v
	}
	return list + "," + v
}

// process is one Heroku process type.
type process struct {
	Type     string
	Command  string
	Quantity int
	Size     string
	Build    model.Build
}

// components turns process types into components: web is a service on $PORT, release is the
// pre-deploy job, everything else is a worker. Process types scaled to 0 are left out and
// listed in Extra["scaled_to_zero"].
func components(app *model.App, procs []process) {
	sort.SliceStable(procs, func(i, j int) bool { return rank(procs[i].Type) < rank(procs[j].Type) })
	for _, p := range procs {
		c := model.Component{Name: p.Type, Command: strings.TrimSpace(p.Command), Build: p.Build, SizeSlug: p.Size}
		switch p.Type {
		case "release":
			c.Kind, c.Trigger = model.KindJob, model.TriggerPreDeploy
		case "web":
			c.Kind, c.HTTPPort = model.KindService, WebPort
		default:
			c.Kind = model.KindWorker
		}
		if c.Kind != model.KindJob {
			if p.Quantity == 0 {
				app.Extra["scaled_to_zero"] = appendList(app.Extra["scaled_to_zero"], p.Type)
				continue
			}
			c.Instances = p.Quantity
			if strings.EqualFold(p.Size, "eco") {
				app.Extra["eco"] = appendList(app.Extra["eco"], p.Type)
			}
		}
		if mb, cpus, ok := Memory(p.Size); ok {
			c.MemoryMB, c.CPUs = mb, cpus
		}
		app.Components = append(app.Components, c)
	}
}

func rank(t string) int {
	switch t {
	case "web":
		return 0
	case "release":
		return 2
	}
	return 1
}

// ParseProcfile reads "type: command" lines.
func ParseProcfile(data string) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, cmd, ok := strings.Cut(line, ":")
		if !ok || !procNameRe.MatchString(strings.TrimSpace(name)) {
			continue
		}
		out[strings.TrimSpace(name)] = strings.TrimSpace(cmd)
	}
	return out
}

var procNameRe = regexp.MustCompile(`^[-\w]{1,128}$`)

// ---- git ----

// GitSource normalizes a repository reference (https or ssh URL, or GitHub owner/name) into a
// clone URL without credentials.
func GitSource(raw, branch string) *model.GitSource {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	host, path := "", ""
	switch {
	case strings.Contains(raw, "://"):
		rest := raw[strings.Index(raw, "://")+3:]
		if at := strings.LastIndex(strings.SplitN(rest, "/", 2)[0], "@"); at >= 0 {
			rest = rest[at+1:] // drop user:token@
		}
		host, path, _ = strings.Cut(rest, "/")
	case strings.Contains(raw, ":") && !strings.Contains(strings.SplitN(raw, ":", 2)[0], "/"):
		// scp-like: git@github.com:owner/name.git
		h, p, _ := strings.Cut(raw, ":")
		if at := strings.LastIndex(h, "@"); at >= 0 {
			h = h[at+1:]
		}
		host, path = h, p
	case strings.Count(raw, "/") == 1:
		host, path = "github.com", raw
	default:
		return nil
	}
	host = strings.ToLower(strings.Split(host, ":")[0]) // drop an ssh/https port
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return nil
	}
	provider := "git"
	switch host {
	case "github.com":
		provider = "github"
	case "gitlab.com":
		provider = "gitlab"
	case "bitbucket.org":
		provider = "bitbucket"
	}
	g := &model.GitSource{Provider: provider, Repo: path, URL: "https://" + host + "/" + path + ".git", Branch: branch}
	if provider == "git" {
		g.Repo = g.URL
	}
	if g.Branch == "" {
		g.Branch = "main"
	}
	return g
}

// ReadGit finds the repository containing dir and returns its root, the origin URL (or the
// first remote's) and the checked-out branch.
func ReadGit(dir string) (root, remote, branch string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", ""
	}
	for d := abs; ; d = filepath.Dir(d) {
		gitPath := filepath.Join(d, ".git")
		st, err := os.Stat(gitPath)
		if err == nil {
			gitDir := gitPath
			if !st.IsDir() { // a worktree or submodule: "gitdir: <path>"
				data, _ := os.ReadFile(gitPath)
				p := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(data)), "gitdir:"))
				if !filepath.IsAbs(p) {
					p = filepath.Join(d, p)
				}
				gitDir = p
			}
			common := gitDir
			if data, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
				c := strings.TrimSpace(string(data))
				if !filepath.IsAbs(c) {
					c = filepath.Join(gitDir, c)
				}
				common = c
			}
			if head, err := os.ReadFile(filepath.Join(gitDir, "HEAD")); err == nil {
				branch = strings.TrimPrefix(strings.TrimSpace(string(head)), "ref: refs/heads/")
				if strings.HasPrefix(branch, "ref:") || len(branch) == 40 && !strings.Contains(branch, "/") {
					branch = "" // detached
				}
			}
			cfg, _ := os.ReadFile(filepath.Join(common, "config"))
			return d, remoteURL(string(cfg)), branch
		}
		if filepath.Dir(d) == d {
			return "", "", ""
		}
	}
}

var sectionRe = regexp.MustCompile(`^\[remote\s+"([^"]+)"\]$`)

// remoteURL returns origin's url from a git config, or the first other remote's. Heroku's own
// git remotes (git.heroku.com) are skipped: cloning them needs a Heroku API key.
func remoteURL(cfg string) string {
	urls := map[string]string{}
	var order []string
	cur := ""
	for _, line := range strings.Split(cfg, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			cur = ""
			if m := sectionRe.FindStringSubmatch(line); m != nil {
				cur = m[1]
			}
			continue
		}
		if cur == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "url" {
			if _, seen := urls[cur]; !seen {
				order = append(order, cur)
			}
			urls[cur] = strings.TrimSpace(v)
		}
	}
	isHeroku := func(u string) bool {
		return strings.Contains(u, "git.heroku.com") || strings.Contains(u, "heroku.com:")
	}
	if u := urls["origin"]; u != "" && !isHeroku(u) {
		return u
	}
	for _, r := range order {
		if !isHeroku(urls[r]) {
			return urls[r]
		}
	}
	return ""
}
