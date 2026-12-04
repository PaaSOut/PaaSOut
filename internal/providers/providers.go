// Package providers is the registry of cloud providers PaaSOut can create a new server on
// (DigitalOcean, Hetzner, Vultr, Linode, Lightsail, Scaleway). Existing servers need no
// provider: PaaSOut reaches them over ssh (package providers/ssh). A provider only creates
// and finds servers; everything after the server is up is the same for every provider.
package providers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Provider is one cloud.
type Provider interface {
	Info() Info
	// Client reads the provider's credentials from the environment. It returns *MissingTokenError
	// when they aren't set.
	Client() (Client, error)
	// RegionFor picks the provider's region nearest to a geographic area (see AreaOf).
	RegionFor(area Area) string
}

// Info describes a provider for people and agents.
type Info struct {
	Name  string `json:"name"`  // e.g. "hetzner"
	Title string `json:"title"` // e.g. "Hetzner Cloud"
	// TokenEnv lists the env vars credentials are read from: alternatives (the first set one
	// wins), unless TokenAllRequired says every one is needed (an id and a secret).
	TokenEnv         []string `json:"token_env"`
	TokenAllRequired bool     `json:"token_all_required,omitempty"`
	// TokenHelp says where to create the token and which permissions it needs.
	TokenHelp string `json:"token_help"`
	// SSHUser is the user the provider's Ubuntu image lets in with the SSH key.
	SSHUser string `json:"ssh_user"`
	// Features lists optional capabilities: "vpc", "firewall", "dns", "backups".
	Features []string `json:"features,omitempty"`
	// SizeHelp points to the list of size slugs.
	SizeHelp string `json:"size_help,omitempty"`
	// Regions are the regions PaaSOut picks from when --region isn't given (the nearest to
	// where the app runs now), each with the areas whose apps land there, and DefaultRegion the
	// one used with nothing to go by. All() fills both from RegionFor.
	Regions       []RegionChoice `json:"regions,omitempty"`
	DefaultRegion string         `json:"default_region,omitempty"`
}

// RegionChoice is a region PaaSOut picks, and the areas whose apps it picks it for (the
// nearest the provider has).
type RegionChoice struct {
	Region string `json:"region"`
	For    []Area `json:"for"`
}

// Size is a server size, normalised across providers.
type Size struct {
	Slug         string   `json:"slug"`
	MemoryMB     int      `json:"memory_mb"`
	VCPUs        int      `json:"vcpus"`
	DiskGB       int      `json:"disk_gb"`
	PriceMonthly float64  `json:"price_monthly_usd"`  // converted to USD when the provider bills in EUR
	Currency     string   `json:"currency,omitempty"` // the provider's own currency, if not USD
	Regions      []string `json:"regions"`            // where it can be created; empty = everywhere
	// Shared is true for shared-CPU ("basic") sizes, the sensible default for most apps.
	Shared bool `json:"shared"`
	// Arch is "x86_64" or "arm64".
	Arch string `json:"arch,omitempty"`
}

// CreateRequest is a server to create.
type CreateRequest struct {
	Name     string
	Region   string
	Size     string
	SSHKeyID string // from EnsureSSHKey
	UserData string // cloud-init
	VPC      string // provider-specific private network id; "" for none
	Tags     []string
}

// Server is a server at a provider.
type Server struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	PublicIP string `json:"public_ip"`
	Region   string `json:"region"`
	Size     string `json:"size"`
	MemoryMB int    `json:"memory_mb"`
}

// Client is an authenticated provider API.
type Client interface {
	// Sizes lists sizes (all regions).
	Sizes(ctx context.Context) ([]Size, error)
	// EnsureSSHKey adds the public key to the account unless it's there; returns its id.
	EnsureSSHKey(ctx context.Context, name, publicKey string) (string, error)
	// FindServer returns a PaaSOut-created server by name (nil if none), so an interrupted
	// apply reuses it instead of creating a second one. region is where the plan creates it:
	// a provider that lists servers per region must search it too.
	FindServer(ctx context.Context, name, region string) (*Server, error)
	CreateServer(ctx context.Context, r CreateRequest) (*Server, error)
	// WaitReady polls until the server is running with a public IPv4.
	WaitReady(ctx context.Context, id string) (*Server, error)
}

// MissingTokenError means a provider's credentials aren't in the environment.
type MissingTokenError struct{ Info Info }

func (e *MissingTokenError) Error() string {
	sep := " or "
	if e.Info.TokenAllRequired {
		sep = " and "
	}
	return fmt.Sprintf("no %s credentials: set %s", e.Info.Title, strings.Join(e.Info.TokenEnv, sep))
}

// Hint says how to get them.
func (e *MissingTokenError) Hint() string { return e.Info.TokenHelp + " PaaSOut never prints it." }

// Token returns the first non-empty env var of names.
func Token(names ...string) string {
	for _, k := range names {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

var registry = map[string]Provider{}

// Register adds a provider.
func Register(p Provider) { registry[p.Info().Name] = p }

// Get returns a provider by name.
func Get(name string) (Provider, bool) {
	p, ok := registry[name]
	return p, ok
}

// All lists every provider's info, by name.
func All() []Info {
	var out []Info
	for _, p := range registry {
		info := p.Info()
		info.DefaultRegion = p.RegionFor(Unknown)
		at := map[string]int{}
		for _, a := range Areas {
			r := p.RegionFor(a)
			if r == "" {
				continue
			}
			i, ok := at[r]
			if !ok {
				i = len(info.Regions)
				at[r] = i
				info.Regions = append(info.Regions, RegionChoice{Region: r})
			}
			if a != Unknown {
				info.Regions[i].For = append(info.Regions[i].For, a)
			}
		}
		sort.Slice(info.Regions, func(i, j int) bool { return info.Regions[i].Region < info.Regions[j].Region })
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names lists provider names.
func Names() []string {
	var out []string
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// PickSize returns the cheapest shared-CPU x86 size available in the region with at least memMB.
func PickSize(sizes []Size, region string, memMB int) (Size, bool) {
	var fit []Size
	for _, s := range sizes {
		if !s.Shared || s.MemoryMB < memMB || (s.Arch != "" && s.Arch != "x86_64") {
			continue
		}
		if len(s.Regions) > 0 && !contains(s.Regions, region) {
			continue
		}
		fit = append(fit, s)
	}
	sort.SliceStable(fit, func(i, j int) bool {
		if fit[i].PriceMonthly != fit[j].PriceMonthly {
			return fit[i].PriceMonthly < fit[j].PriceMonthly
		}
		return fit[i].MemoryMB > fit[j].MemoryMB
	})
	if len(fit) == 0 {
		return Size{}, false
	}
	return fit[0], true
}

// FindSize returns a size by slug.
func FindSize(sizes []Size, slug string) (Size, bool) {
	for _, s := range sizes {
		if s.Slug == slug {
			return s, true
		}
	}
	return Size{}, false
}

// CloudInit is every new server's first-boot setup: Docker, git/curl/openssl, a firewall that
// lets in only ssh and web traffic, swap so builds don't run out of memory, and PaaSOut's
// directories. The same on every provider (Ubuntu 24.04). security adds automatic security
// updates (unattended-upgrades, never rebooting on its own so apps aren't restarted
// unexpectedly) and key-only SSH: the provider has already installed the key, root keeps key
// login (prohibit-password), and a config sshd rejects is removed instead of applied.
// Only package_update, a packages list and `[sh, -c, "..."]` runcmd items: Lightsail turns it
// into a shell script (lightsail.launchScript).
func CloudInit(security bool) string {
	pkgs := "git, curl, openssl, ufw"
	if security {
		pkgs += ", unattended-upgrades"
	}
	s := "#cloud-config\npackage_update: true\npackages: [" + pkgs + "]\nruncmd:\n" + cloudInitRun
	if security {
		s += securityRun
	}
	return s
}

const cloudInitRun = `  - [sh, -c, "curl -fsSL https://get.docker.com | sh"]
  - [sh, -c, "ufw allow OpenSSH && ufw allow 80/tcp && ufw allow 443/tcp && ufw allow 443/udp && ufw --force enable"]
  - [sh, -c, "if [ ! -f /swapfile ]; then fallocate -l 2G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile && echo '/swapfile none swap sw 0 0' >> /etc/fstab; fi"]
  - [sh, -c, "mkdir -p /opt/paasout/apps && (docker network inspect paasout >/dev/null 2>&1 || docker network create paasout)"]
`

// securityRun turns on daily security updates without automatic reboots, and key-only SSH.
// sshd keeps the first value it reads, so 00-paasout.conf wins over a provider's
// 50-cloud-init.conf.
const securityRun = `  - [sh, -c, "printf 'APT::Periodic::Update-Package-Lists \"1\";\\nAPT::Periodic::Unattended-Upgrade \"1\";\\n' > /etc/apt/apt.conf.d/20auto-upgrades && printf 'Unattended-Upgrade::Automatic-Reboot \"false\";\\n' > /etc/apt/apt.conf.d/52paasout-no-reboot && systemctl enable --now unattended-upgrades"]
  - [sh, -c, "printf 'PasswordAuthentication no\\nKbdInteractiveAuthentication no\\nPermitRootLogin prohibit-password\\n' > /etc/ssh/sshd_config.d/00-paasout.conf && if sshd -t; then systemctl reload ssh || systemctl reload sshd || true; else rm -f /etc/ssh/sshd_config.d/00-paasout.conf; fi"]
`

// LocalPublicKey finds the user's public key (explicit path, or ~/.ssh/id_ed25519.pub,
// id_ecdsa.pub, id_rsa.pub).
func LocalPublicKey(path string) (keyPath, key string, err error) {
	candidates := []string{path}
	if path == "" {
		home, _ := os.UserHomeDir()
		candidates = []string{filepath.Join(home, ".ssh", "id_ed25519.pub"), filepath.Join(home, ".ssh", "id_ecdsa.pub"), filepath.Join(home, ".ssh", "id_rsa.pub")}
	}
	for _, p := range candidates {
		if data, err := os.ReadFile(p); err == nil {
			return p, strings.TrimSpace(string(data)), nil
		}
	}
	return "", "", fmt.Errorf("no SSH public key found (looked for %s); create one with ssh-keygen -t ed25519, or pass --ssh-key", strings.Join(candidates, ", "))
}

// ErrNotFound is returned by API helpers for a 404.
var ErrNotFound = errors.New("not found")

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
