package digitalocean

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/providers"
)

func init() { providers.Register(Provider{}) }

// Provider is DigitalOcean droplets.
type Provider struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

var info = providers.Info{
	Name: "digitalocean", Title: "DigitalOcean",
	TokenEnv:  []string{"DIGITALOCEAN_TOKEN", "DIGITALOCEAN_ACCESS_TOKEN"},
	TokenHelp: "Create a token at https://cloud.digitalocean.com/account/api/tokens with custom scopes droplet (create, read), ssh_key (create, read), sizes (read), then export DIGITALOCEAN_TOKEN=...",
	SSHUser:   "root",
	Features:  []string{"vpc", "monitoring"},
	SizeHelp:  "https://slugs.do-api.dev",
}

func (Provider) Info() providers.Info { return info }

func (p Provider) Client() (providers.Client, error) {
	t := providers.Token(info.TokenEnv...)
	if t == "" {
		return nil, &providers.MissingTokenError{Info: info}
	}
	return &client{c: &Client{Token: t, BaseURL: p.BaseURL}, every: 5 * time.Second}, nil
}

var regions = map[providers.Area]string{
	providers.USEast: "nyc1", providers.USWest: "sfo3", providers.Canada: "tor1",
	providers.EUWest: "lon1", providers.EUCentral: "fra1", providers.India: "blr1",
	providers.AsiaSE: "sgp1", providers.Australia: "syd1", providers.Unknown: "nyc1",
}

// appPlatformRegions are App Platform's own region names, mapped to the droplet region whose
// VPCs an app there can join (nyc apps attach only to NYC1 VPCs).
var appPlatformRegions = map[string]string{"nyc": "nyc1", "ams": "ams3", "sfo": "sfo3", "sgp": "sgp1", "lon": "lon1",
	"fra": "fra1", "tor": "tor1", "blr": "blr1", "syd": "syd1", "atl": "atl1"}

func (Provider) RegionFor(area providers.Area) string { return providers.Nearest(area, regions) }

// RegionForAppPlatform maps an App Platform region exactly, so a droplet can join the app's VPC.
func RegionForAppPlatform(r string) (string, bool) {
	d, ok := appPlatformRegions[r]
	return d, ok
}

type client struct {
	c     *Client
	every time.Duration
}

func (c *client) Sizes(ctx context.Context) ([]providers.Size, error) {
	sizes, err := c.c.Sizes(ctx)
	if err != nil {
		return nil, err
	}
	var out []providers.Size
	for _, s := range sizes {
		if !s.Available {
			continue
		}
		out = append(out, providers.Size{Slug: s.Slug, MemoryMB: s.MemoryMB, VCPUs: s.VCPUs, DiskGB: s.DiskGB,
			PriceMonthly: s.PriceMonthly, Regions: s.Regions, Shared: strings.HasPrefix(s.Slug, "s-"), Arch: "x86_64"})
	}
	return out, nil
}

func (c *client) EnsureSSHKey(ctx context.Context, name, pub string) (string, error) {
	id, err := c.c.EnsureKey(ctx, name, pub)
	return strconv.Itoa(id), err
}

func (c *client) FindServer(ctx context.Context, name, _ string) (*providers.Server, error) {
	d, err := c.c.FindDroplet(ctx, name)
	if err != nil || d == nil {
		return nil, err
	}
	return server(d), nil
}

func (c *client) CreateServer(ctx context.Context, r providers.CreateRequest) (*providers.Server, error) {
	key, err := strconv.Atoi(r.SSHKeyID)
	if err != nil {
		return nil, fmt.Errorf("bad ssh key id %q", r.SSHKeyID)
	}
	d, err := c.c.CreateDroplet(ctx, CreateRequest{Name: r.Name, Region: r.Region, Size: r.Size, Image: "ubuntu-24-04-x64",
		SSHKeys: []int{key}, UserData: r.UserData, Tags: append([]string{"paasout"}, r.Tags...), Monitoring: true, VPCUUID: r.VPC})
	if err != nil {
		return nil, err
	}
	return server(d), nil
}

func (c *client) WaitReady(ctx context.Context, id string) (*providers.Server, error) {
	n, err := strconv.Atoi(id)
	if err != nil {
		return nil, fmt.Errorf("bad droplet id %q", id)
	}
	d, err := c.c.WaitActive(ctx, n, c.every)
	if err != nil {
		return nil, err
	}
	return server(d), nil
}

func server(d *Droplet) *providers.Server {
	return &providers.Server{ID: strconv.Itoa(d.ID), Name: d.Name, Status: d.Status, PublicIP: d.PublicIP(),
		Region: d.Region.Slug, Size: d.SizeSlug, MemoryMB: d.MemoryMB}
}
