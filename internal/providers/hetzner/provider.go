package hetzner

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/providers"
)

func init() { providers.Register(Provider{}) }

// EURToUSD converts Hetzner's EUR prices to the USD PaaSOut shows. It is a fixed, approximate
// rate (late 2025), not a live one: plans say "about $X (billed in EUR)".
const EURToUSD = 1.16

// Provider is Hetzner Cloud servers.
type Provider struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

var info = providers.Info{
	Name: "hetzner", Title: "Hetzner Cloud",
	TokenEnv:  []string{"HCLOUD_TOKEN"},
	TokenHelp: "Create an API token in https://console.hetzner.com/projects (open the project, then Security > API tokens) with Read & Write permission (Hetzner tokens are per project and have no finer scopes), then export HCLOUD_TOKEN=...",
	SSHUser:   "root",
	Features:  []string{"vpc"},
	SizeHelp:  "https://www.hetzner.com/cloud#pricing",
}

func (Provider) Info() providers.Info { return info }

func (p Provider) Client() (providers.Client, error) {
	t := providers.Token(info.TokenEnv...)
	if t == "" {
		return nil, &providers.MissingTokenError{Info: info}
	}
	return &client{c: &Client{Token: t, BaseURL: p.BaseURL}, every: 5 * time.Second}, nil
}

// regions are Hetzner locations: Ashburn, Hillsboro, Falkenstein, Nuremberg, Helsinki, Singapore.
var regions = map[providers.Area]string{
	providers.USEast: "ash", providers.USCentral: "ash", providers.USWest: "hil", providers.Canada: "ash",
	providers.EUWest: "nbg1", providers.EUCentral: "fsn1", providers.EUNorth: "hel1",
	providers.AsiaSE: "sin", providers.AsiaNE: "sin", providers.India: "sin", providers.Australia: "sin",
	providers.Unknown: "fsn1",
}

func (Provider) RegionFor(area providers.Area) string { return providers.Nearest(area, regions) }

type client struct {
	c     *Client
	every time.Duration
}

// Sizes lists current server types. Prices are the net (pre-VAT) monthly price converted to
// USD; where a type costs more in some locations, the highest price is shown, so the plan never
// understates the bill.
func (c *client) Sizes(ctx context.Context) ([]providers.Size, error) {
	types, err := c.c.ServerTypes(ctx)
	if err != nil {
		return nil, err
	}
	var out []providers.Size
	for _, t := range types {
		if t.Deprecation != nil {
			continue
		}
		var locs []string
		for _, l := range t.Locations {
			if (l.Available == nil || *l.Available) && l.Deprecation == nil {
				locs = append(locs, l.Name)
			}
		}
		eur := 0.0
		for _, p := range t.Prices {
			if v, err := strconv.ParseFloat(p.PriceMonthly.Net, 64); err == nil && v > eur {
				eur = v
			}
			if len(t.Locations) == 0 {
				locs = append(locs, p.Location)
			}
		}
		if eur == 0 || len(locs) == 0 {
			continue
		}
		arch := "x86_64"
		if t.Architecture == "arm" {
			arch = "arm64"
		}
		out = append(out, providers.Size{Slug: t.Name, MemoryMB: int(math.Round(t.Memory * 1024)), VCPUs: t.Cores, DiskGB: t.Disk,
			PriceMonthly: math.Round(eur*EURToUSD*100) / 100, Currency: "EUR", Regions: locs, Shared: t.CPUType == "shared", Arch: arch})
	}
	return out, nil
}

func (c *client) EnsureSSHKey(ctx context.Context, name, pub string) (string, error) {
	id, err := c.c.EnsureKey(ctx, name, pub)
	return strconv.FormatInt(id, 10), err
}

func (c *client) FindServer(ctx context.Context, name, _ string) (*providers.Server, error) {
	s, err := c.c.FindServer(ctx, name)
	if err != nil || s == nil {
		return nil, err
	}
	return server(s), nil
}

func (c *client) CreateServer(ctx context.Context, r providers.CreateRequest) (*providers.Server, error) {
	key, err := strconv.ParseInt(r.SSHKeyID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("bad ssh key id %q", r.SSHKeyID)
	}
	labels := map[string]string{"paasout": "true"}
	for _, t := range r.Tags {
		labels[t] = "true"
	}
	req := CreateRequest{Name: r.Name, ServerType: r.Size, Image: "ubuntu-24.04", Location: r.Region, SSHKeys: []int64{key},
		UserData: r.UserData, Labels: labels, StartAfterCreate: true}
	if r.VPC != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(r.VPC), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("a Hetzner private network is a numeric network id, not %q", r.VPC)
		}
		req.Networks = []int64{n}
	}
	s, err := c.c.CreateServer(ctx, req)
	if err != nil {
		return nil, err
	}
	return server(s), nil
}

func (c *client) WaitReady(ctx context.Context, id string) (*providers.Server, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("bad server id %q", id)
	}
	s, err := c.c.WaitRunning(ctx, n, c.every)
	if err != nil {
		return nil, err
	}
	return server(s), nil
}

func server(s *Server) *providers.Server {
	return &providers.Server{ID: strconv.FormatInt(s.ID, 10), Name: s.Name, Status: s.Status, PublicIP: s.PublicIP(),
		Region: s.Location.Name, Size: s.ServerType.Name, MemoryMB: int(math.Round(s.ServerType.Memory * 1024))}
}
