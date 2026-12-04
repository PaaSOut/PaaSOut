package cmds

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/providers/ssh"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/state"
)

type noIn struct{}

type serverAddIn struct {
	Name string `json:"name" cli:"arg" jsonschema:"a short name for the server, used with --server"`
	Host string `json:"host" jsonschema:"user@address for ssh"`
	// Replace lets a known name point at another machine. Over MCP a person must do it.
	Replace bool `json:"replace,omitempty" jsonschema:"re-point a server name you already have at a different host (plans and approvals for it must then be redone); over MCP a person runs it in a terminal"`
}

type serverNameIn struct {
	Name string `json:"name" cli:"arg" jsonschema:"the server's name, as paasout servers list shows it"`
}

type verifyIn struct {
	App    string `json:"app" cli:"arg" jsonschema:"the app's name on the server"`
	Server string `json:"server" jsonschema:"the server's name, as paasout servers list shows it"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "servers list", Effect: commands.EffectRead,
		Summary: "List your servers and the apps on each: the ones you moved apps to (created by PaaSOut or reached with --host) and the ones you saved with servers add",
		Input:   &noIn{},
		Run: func(ctx context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			servers, err := state.Servers()
			if err != nil {
				return nil, err
			}
			if len(servers) == 0 {
				return &commands.Result{OK: true, Summary: "No servers yet. After your first move (paasout apply), its server shows up here. To save a server you already run, use `paasout servers add`.", Data: servers,
					Next: []commands.Next{{Why: "Save a server you already run", CLI: "paasout servers add <name> --host root@<ip>", Tool: "servers_add"}}}, nil
			}
			var b strings.Builder
			for _, s := range servers {
				fmt.Fprintf(&b, "%s  %s  %s", s.Name, s.Host, s.Provider)
				if s.Size != "" {
					fmt.Fprintf(&b, " %s", s.Size)
				}
				if s.MemoryMB > 0 {
					fmt.Fprintf(&b, " (%d MB)", s.MemoryMB)
				}
				fmt.Fprintf(&b, "  apps: %s\n", orNone(s.Apps))
			}
			return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: servers}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "servers add", Effect: commands.EffectLocal,
		Summary:  "Save a server you already run under a name, to use with --server (checks SSH works; changes nothing on it)",
		Examples: []commands.Example{{Description: "Save a VPS you run", CLI: "paasout servers add apps-1 --host root@203.0.113.10"}},
		Input:    &serverAddIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*serverAddIn)
			old, err := state.FindServer(in.Name)
			if err != nil {
				return nil, err
			}
			repoint := old != nil && old.Host != in.Host
			if repoint && !in.Replace {
				return nil, commands.Errorf("SERVER_EXISTS", commands.ExitUsage,
					"choose another name, or pass --replace if "+in.Name+" really is "+in.Host+" now (plans and approvals made for it must be redone)",
					"%s is already saved, for %s", in.Name, old.Host)
			}
			if repoint && e.Via == commands.ViaMCP && e.Approve != commands.ApproveAuto {
				return nil, &commands.Error{Code: "NEEDS_APPROVAL", Exit: commands.ExitNeedsApproval,
					Message:      fmt.Sprintf("re-pointing %s from %s to %s needs a person: every plan and approval for %s would then act on the other machine", in.Name, old.Host, in.Host, in.Name),
					Hint:         "ask the person to run `paasout servers add " + in.Name + " --host " + quote(in.Host) + " --replace` in their terminal",
					RetryCommand: "paasout servers list"}
			}
			facts, err := ssh.Server{Target: in.Host}.Probe(ctx)
			if err != nil {
				return nil, err
			}
			s := state.Server{Name: in.Name, Host: in.Host, Address: facts.PublicIP, Provider: "ssh", MemoryMB: facts.MemoryMB}
			if old != nil && !repoint {
				s.Provider, s.ID, s.Region, s.Size, s.CreatedBy, s.PlanID = old.Provider, old.ID, old.Region, old.Size, old.CreatedBy, old.PlanID
			}
			for _, m := range facts.Apps {
				s.Apps = append(s.Apps, m.App)
			}
			if err := state.SaveServer(s); err != nil {
				return nil, err
			}
			return &commands.Result{OK: true, Summary: fmt.Sprintf("Saved %s (%s): %s, %d MB RAM, Docker %s.", in.Name, in.Host, facts.OS, facts.MemoryMB, orNone(nonEmpty(facts.Docker))),
				Data: map[string]any{"server": s, "facts": facts},
				Next: []commands.Next{{Why: "Plan moving an app to it", CLI: "paasout plan <app> --server " + in.Name, Tool: "plan", Args: map[string]any{"server": in.Name}}}}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "servers remove", Effect: commands.EffectLocal,
		Summary: "Forget a server: PaaSOut stops listing it, and the machine and its apps are untouched",
		Input:   &serverNameIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*serverNameIn)
			ok, err := state.RemoveServer(in.Name)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, commands.Errorf("UNKNOWN_SERVER", commands.ExitUsage, "`paasout servers list` shows your servers", "no server named %q", in.Name)
			}
			return &commands.Result{OK: true, Summary: "Forgot " + in.Name + ". Nothing on the machine changed."}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "servers inspect", Effect: commands.EffectRead,
		Summary: "Inspect a server read-only: OS, RAM, disk, Docker, ports 80/443, security updates, password SSH, and the apps PaaSOut deployed there",
		Input:   &serverNameIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*serverNameIn)
			s, err := findServer(in.Name)
			if err != nil {
				return nil, err
			}
			facts, err := ssh.Server{Target: s.Host}.Probe(ctx)
			if err != nil {
				return nil, err
			}
			used := 0
			var apps []string
			for _, m := range facts.Apps {
				used += m.MemoryMB
				apps = append(apps, fmt.Sprintf("%s (%d MB, %s)", m.App, m.MemoryMB, orNone(m.Domains)))
			}
			sort.Strings(apps)
			text := fmt.Sprintf("%s (%s): %s %s, %d MB RAM (%d available), %d GB disk free, Docker %s. Apps reserve %d MB: %s.",
				s.Name, s.Host, facts.OS, facts.Arch, facts.MemoryMB, facts.MemoryFreeMB, facts.DiskFreeGB, orNone(nonEmpty(facts.Docker)), used, orNone(apps))
			findings := ssh.SecurityFindings(facts)
			for _, f := range findings {
				text += fmt.Sprintf("\n%s: %s. %s", f.Severity, f.Title, f.Fix)
			}
			return &commands.Result{OK: true, Summary: text, Data: struct {
				*ssh.Facts
				Findings []gotchas.Finding `json:"findings,omitempty"`
			}{facts, findings}}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "verify", Effect: commands.EffectRead,
		Summary:     "Check a deployed app: containers, the preview URL and health check over HTTPS, and whether each domain's DNS points at the server yet",
		Description: "Use it before and after switching DNS. Reads only.",
		Examples:    []commands.Example{{Description: "Verify after apply", CLI: "paasout verify shop --server apps-1"}},
		Input:       &verifyIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*verifyIn)
			s, err := findServer(in.Server)
			if err != nil {
				return nil, err
			}
			srv := ssh.Server{Target: s.Host}
			dir := compose.AppDir(compose.Slug(in.App))
			out, err := srv.Output(ctx, verifyScript(dir))
			if err != nil {
				return nil, commands.Errorf("APP_NOT_FOUND", commands.ExitUsage, "`paasout servers inspect "+in.Server+"` lists its apps", "%s isn't deployed on %s: %v", in.App, in.Server, err)
			}
			manifestJSON, ps, _ := strings.Cut(out, "---")
			var m runtimes.Manifest
			_ = json.Unmarshal([]byte(manifestJSON), &m)
			res := verifyResult{App: m.App, Server: s.Name, Address: s.Address, Runtime: m.Runtime}
			for _, line := range strings.Split(strings.TrimSpace(ps), "\n") {
				if line != "" {
					res.Containers = append(res.Containers, line)
				}
			}
			addr := s.Address
			if addr == "" {
				addr = s.Host[strings.LastIndex(s.Host, "@")+1:]
			}
			preview := "https://" + m.App + "." + addr + ".sslip.io"
			res.Checks = append(res.Checks, httpCheck(ctx, preview+"/"))
			if m.Health != "" {
				res.Checks = append(res.Checks, httpCheck(ctx, preview+m.Health))
			}
			for _, d := range m.Domains {
				res.DNS = append(res.DNS, dnsCheck(d, addr))
			}
			return &commands.Result{OK: res.healthy(), Summary: res.text(), Data: res}, nil
		},
	})
}

type check struct {
	URL    string `json:"url"`
	Status int    `json:"status,omitempty"`
	MS     int64  `json:"ms,omitempty"`
	Error  string `json:"error,omitempty"`
}

type dnsResult struct {
	Domain     string   `json:"domain"`
	Addresses  []string `json:"addresses,omitempty"`
	PointsHere bool     `json:"points_here"`
	Note       string   `json:"note,omitempty"`
}

type verifyResult struct {
	App        string      `json:"app"`
	Runtime    string      `json:"runtime,omitempty"`
	Server     string      `json:"server"`
	Address    string      `json:"address"`
	Containers []string    `json:"containers"`
	Checks     []check     `json:"checks"`
	DNS        []dnsResult `json:"dns,omitempty"`
}

func (r verifyResult) healthy() bool {
	for _, c := range r.Checks {
		if c.Error != "" || c.Status >= 500 {
			return false
		}
	}
	return true
}

func (r verifyResult) text() string {
	var b strings.Builder
	if r.Runtime != "" && r.Runtime != "compose" {
		// Coolify, Dokploy, Kamal and Dokku run the containers: their own tools list them.
		fmt.Fprintf(&b, "%s on %s: containers run by %s (see its dashboard or CLI).\n", r.App, r.Server, r.Runtime)
	} else {
		fmt.Fprintf(&b, "%s on %s: containers: %s.\n", r.App, r.Server, orNone(r.Containers))
	}
	for _, c := range r.Checks {
		if c.Error != "" {
			fmt.Fprintf(&b, "  FAIL %s: %s\n", c.URL, c.Error)
		} else {
			fmt.Fprintf(&b, "  %d %s (%d ms)\n", c.Status, c.URL, c.MS)
		}
	}
	for _, d := range r.DNS {
		state := "points elsewhere (" + orNone(d.Addresses) + "): not cut over yet"
		if d.PointsHere {
			state = "points here"
		}
		if d.Note != "" {
			state += "; " + d.Note
		}
		fmt.Fprintf(&b, "  DNS %s %s\n", d.Domain, state)
	}
	return strings.TrimRight(b.String(), "\n")
}

func httpCheck(ctx context.Context, url string) check {
	c := check{URL: url}
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		c.Error = err.Error()
		if strings.Contains(c.Error, "certificate") {
			c.Error += " (the certificate may still be issuing; try again in a minute)"
		}
		return c
	}
	resp.Body.Close()
	c.Status, c.MS = resp.StatusCode, time.Since(start).Milliseconds()
	return c
}

func dnsCheck(domain, addr string) dnsResult {
	r := dnsResult{Domain: domain}
	if strings.HasPrefix(domain, "*.") {
		domain = "paasout-check" + domain[1:]
	}
	ips, err := net.LookupHost(domain)
	if err != nil {
		r.Note = "lookup failed: " + err.Error()
		return r
	}
	r.Addresses = ips
	for _, ip := range ips {
		if ip == addr {
			r.PointsHere = true
		}
	}
	if !r.PointsHere && len(ips) > 0 {
		r.Note = "if it's proxied through Cloudflare, these are Cloudflare's addresses; check the origin in Cloudflare's DNS settings"
	}
	return r
}

func findServer(name string) (*state.Server, error) {
	s, err := state.FindServer(name)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, commands.Errorf("UNKNOWN_SERVER", commands.ExitUsage, "`paasout servers list` shows your servers; `paasout servers add` saves one you already run", "no server named %q", name)
	}
	return s, nil
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

// verifyScript reads the app's manifest (every runtime writes one) and, for an app that is a
// Docker Compose project, its containers. Other runtimes' apps have no compose.yml there.
func verifyScript(dir string) string {
	return fmt.Sprintf("cat %s/paasout.json && echo '---' && if [ -f %s/compose.yml ]; then cd %s && docker compose ps --format '{{.Service}} {{.State}} {{.Status}}'; fi", dir, dir, dir)
}
