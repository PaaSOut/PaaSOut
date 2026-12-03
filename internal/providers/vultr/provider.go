package vultr

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/providers"
)

func init() { providers.Register(Provider{}) }

// Provider is Vultr cloud compute instances.
type Provider struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

var info = providers.Info{
	Name: "vultr", Title: "Vultr",
	TokenEnv:  []string{"VULTR_API_KEY"},
	TokenHelp: "Enable the API and copy your personal access token at https://my.vultr.com/settings/#settingsapi (Vultr API keys have full account access; restrict them to your IP under Access Control), then export VULTR_API_KEY=...",
	SSHUser:   "root",
	Features:  []string{"vpc"},
	SizeHelp:  "https://www.vultr.com/pricing/#cloud-compute",
}

func (Provider) Info() providers.Info { return info }

func (p Provider) Client() (providers.Client, error) {
	t := providers.Token(info.TokenEnv...)
	if t == "" {
		return nil, &providers.MissingTokenError{Info: info}
	}
	return &client{c: &Client{Token: t, BaseURL: p.BaseURL}, every: 5 * time.Second}, nil
}

// regions are Vultr region ids.
var regions = map[providers.Area]string{
	providers.USEast: "ewr", providers.USCentral: "ord", providers.USWest: "lax", providers.Canada: "yto",
	providers.SouthAmerica: "sao", providers.EUWest: "lhr", providers.EUCentral: "fra", providers.EUNorth: "sto",
	providers.India: "bom", providers.AsiaSE: "sgp", providers.AsiaNE: "nrt", providers.Australia: "syd",
	providers.Africa: "jnb", providers.Unknown: "ewr",
}

func (Provider) RegionFor(area providers.Area) string { return providers.Nearest(area, regions) }

type client struct {
	c     *Client
	every time.Duration
}

// Sizes lists plans. The regular Cloud Compute plans (vc2-*) are the shared-CPU ones.
func (c *client) Sizes(ctx context.Context) ([]providers.Size, error) {
	plans, err := c.c.Plans(ctx)
	if err != nil {
		return nil, err
	}
	var out []providers.Size
	for _, p := range plans {
		if len(p.Locations) == 0 {
			continue // not orderable anywhere
		}
		out = append(out, providers.Size{Slug: p.ID, MemoryMB: p.RAM, VCPUs: p.VCPUCount, DiskGB: p.Disk, PriceMonthly: p.MonthlyCost,
			Regions: p.Locations, Shared: strings.HasPrefix(p.ID, "vc2-"), Arch: "x86_64"})
	}
	return out, nil
}

func (c *client) EnsureSSHKey(ctx context.Context, name, pub string) (string, error) {
	return c.c.EnsureKey(ctx, name, pub)
}

func (c *client) FindServer(ctx context.Context, name, _ string) (*providers.Server, error) {
	in, err := c.c.FindInstance(ctx, name)
	if err != nil || in == nil {
		return nil, err
	}
	return server(in), nil
}

func (c *client) CreateServer(ctx context.Context, r providers.CreateRequest) (*providers.Server, error) {
	osID, err := c.c.UbuntuOSID(ctx)
	if err != nil {
		return nil, err
	}
	req := CreateRequest{Region: r.Region, Plan: r.Size, OSID: osID, Label: r.Name, Hostname: r.Name, SSHKeyIDs: []string{r.SSHKeyID},
		UserData: base64.StdEncoding.EncodeToString([]byte(r.UserData)), Tags: tags(r.Tags), Backups: "disabled"}
	if r.VPC != "" {
		req.AttachVPC = []string{r.VPC}
	}
	in, err := c.c.CreateInstance(ctx, req)
	if err != nil {
		return nil, err
	}
	return server(in), nil
}

func (c *client) WaitReady(ctx context.Context, id string) (*providers.Server, error) {
	in, err := c.c.WaitActive(ctx, id, c.every)
	if err != nil {
		return nil, err
	}
	return server(in), nil
}

// tags is paasout plus the request's tags, without duplicates.
func tags(extra []string) []string {
	out := []string{"paasout"}
	for _, t := range extra {
		if !contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func server(in *Instance) *providers.Server {
	return &providers.Server{ID: in.ID, Name: in.Label, Status: in.Status, PublicIP: in.PublicIP(), Region: in.Region, Size: in.Plan, MemoryMB: in.RAM}
}
