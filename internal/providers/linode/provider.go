package linode

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/providers"
)

func init() { providers.Register(Provider{}) }

// Provider is Akamai (Linode) compute instances.
type Provider struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

var info = providers.Info{
	Name: "linode", Title: "Akamai Linode",
	TokenEnv:  []string{"LINODE_TOKEN"},
	TokenHelp: "Create a personal access token at https://cloud.linode.com/profile/tokens with Linodes: Read/Write (plus VPCs: Read/Write if you use --vpc; everything else No Access), then export LINODE_TOKEN=...",
	SSHUser:   "root",
	Features:  []string{"vpc"},
	SizeHelp:  "https://www.linode.com/pricing/#compute-shared",
}

func (Provider) Info() providers.Info { return info }

func (p Provider) Client() (providers.Client, error) {
	t := providers.Token(info.TokenEnv...)
	if t == "" {
		return nil, &providers.MissingTokenError{Info: info}
	}
	return &client{c: &Client{Token: t, BaseURL: p.BaseURL}, every: 5 * time.Second}, nil
}

// regions are Linode region ids (Newark, Dallas, Fremont, Toronto, São Paulo, London,
// Frankfurt, Stockholm, Mumbai, Singapore, Tokyo, Sydney).
var regions = map[providers.Area]string{
	providers.USEast: "us-east", providers.USCentral: "us-central", providers.USWest: "us-west", providers.Canada: "ca-central",
	providers.SouthAmerica: "br-gru", providers.EUWest: "eu-west", providers.EUCentral: "eu-central", providers.EUNorth: "se-sto",
	providers.India: "ap-west", providers.AsiaSE: "ap-south", providers.AsiaNE: "ap-northeast", providers.Australia: "ap-southeast",
	providers.Unknown: "us-east",
}

func (Provider) RegionFor(area providers.Area) string { return providers.Nearest(area, regions) }

type client struct {
	c     *Client
	every time.Duration
}

// Sizes lists instance types. Shared CPU types are the Nanode and the g6-standard ones. The
// price is Linode's base price; a few regions (e.g. Jakarta, São Paulo) cost a little more.
func (c *client) Sizes(ctx context.Context) ([]providers.Size, error) {
	types, err := c.c.Types(ctx)
	if err != nil {
		return nil, err
	}
	var out []providers.Size
	for _, t := range types {
		if t.Successor != nil && *t.Successor != "" {
			continue // retired
		}
		out = append(out, providers.Size{Slug: t.ID, MemoryMB: t.Memory, VCPUs: t.VCPUs, DiskGB: t.Disk / 1024, PriceMonthly: t.Price.Monthly,
			Shared: t.ID == "g6-nanode-1" || strings.HasPrefix(t.ID, "g6-standard-"), Arch: "x86_64"})
	}
	return out, nil
}

// EnsureSSHKey checks the key and returns it as its own id: Linode takes the public key itself
// at creation (authorized_keys), so nothing is stored on the account and the token needs no
// account scope.
func (c *client) EnsureSSHKey(_ context.Context, _ string, pub string) (string, error) {
	return keyBody(pub)
}

func (c *client) FindServer(ctx context.Context, name, _ string) (*providers.Server, error) {
	in, err := c.c.FindInstance(ctx, name)
	if err != nil || in == nil {
		return nil, err
	}
	return server(in), nil
}

func (c *client) CreateServer(ctx context.Context, r providers.CreateRequest) (*providers.Server, error) {
	key, err := keyBody(r.SSHKeyID)
	if err != nil {
		return nil, fmt.Errorf("the Linode ssh key id is the public key itself: %w", err)
	}
	pass, err := RootPassword()
	if err != nil {
		return nil, err
	}
	tags := []string{"paasout"}
	for _, t := range r.Tags {
		if !contains(tags, t) {
			tags = append(tags, t)
		}
	}
	req := CreateRequest{Label: r.Name, Region: r.Region, Type: r.Size, Image: "linode/ubuntu24.04", RootPass: pass, AuthorizedKeys: []string{key},
		Metadata: Metadata{UserData: base64.StdEncoding.EncodeToString([]byte(r.UserData))}, Tags: tags, Booted: true}
	if r.VPC != "" {
		subnet, err := strconv.Atoi(strings.TrimSpace(r.VPC))
		if err != nil {
			return nil, fmt.Errorf("on Linode, --vpc takes a numeric VPC subnet id, not %q", r.VPC)
		}
		req.InterfaceGeneration = "legacy_config"
		req.Interfaces = []Interface{{Purpose: "public"}, {Purpose: "vpc", SubnetID: subnet}}
	}
	in, err := c.c.CreateInstance(ctx, req)
	if err != nil {
		return nil, err
	}
	return server(in), nil
}

func (c *client) WaitReady(ctx context.Context, id string) (*providers.Server, error) {
	n, err := strconv.Atoi(id)
	if err != nil {
		return nil, fmt.Errorf("bad Linode id %q", id)
	}
	in, err := c.c.WaitRunning(ctx, n, c.every)
	if err != nil {
		return nil, err
	}
	return server(in), nil
}

func server(in *Instance) *providers.Server {
	return &providers.Server{ID: strconv.Itoa(in.ID), Name: in.Label, Status: in.Status, PublicIP: in.PublicIP(), Region: in.Region,
		Size: in.Type, MemoryMB: in.Specs.Memory}
}
