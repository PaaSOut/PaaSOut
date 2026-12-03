package scaleway

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/providers"
)

func init() { providers.Register(Provider{}) }

// EURToUSD converts Scaleway's EUR prices to the USD PaaSOut shows. It is a fixed, approximate
// rate (late 2025), not a live one: plans say "about $X (billed in EUR)".
const EURToUSD = 1.16

// RootVolumeGB is the size of the block storage (SBS) root volume PaaSOut creates (unless the
// Instance type needs more). Image builds want more than the image's default 10 GB. The volume
// is billed separately from the Instance type's price.
const RootVolumeGB = 20

// Provider is Scaleway Instances.
type Provider struct {
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

var info = providers.Info{
	Name: "scaleway", Title: "Scaleway",
	TokenAllRequired: true,
	TokenEnv:         []string{"SCW_SECRET_KEY", "SCW_DEFAULT_PROJECT_ID"},
	TokenHelp: "Create an API key at https://console.scaleway.com/iam/api-keys for an IAM application or user whose policy grants, on your project, the InstancesFullAccess, BlockStorageFullAccess and SSHKeysFullAccess permission sets " +
		"(plus PrivateNetworksFullAccess if you use --vpc); then export SCW_SECRET_KEY=<secret key> and SCW_DEFAULT_PROJECT_ID=<project id from https://console.scaleway.com/project/settings>.",
	SSHUser:  "root",
	Features: []string{"vpc"},
	SizeHelp: "https://www.scaleway.com/en/pricing/virtual-instances/",
}

func (Provider) Info() providers.Info { return info }

func (p Provider) Client() (providers.Client, error) {
	key, project := providers.Token("SCW_SECRET_KEY"), providers.Token("SCW_DEFAULT_PROJECT_ID")
	if key == "" || project == "" {
		return nil, &providers.MissingTokenError{Info: info}
	}
	return &client{c: &Client{SecretKey: key, Project: project, BaseURL: p.BaseURL}, every: 5 * time.Second}, nil
}

// regions are Scaleway zones: Paris, Amsterdam, Warsaw. Scaleway is only in Europe, so every
// other area gets Paris. Frankfurt (eu-central) is closer to Amsterdam than to Warsaw.
var regions = map[providers.Area]string{
	providers.EUWest: "fr-par-1", providers.EUCentral: "nl-ams-1", providers.EUNorth: "nl-ams-1",
	providers.Unknown: "fr-par-1",
}

func (Provider) RegionFor(area providers.Area) string { return providers.Nearest(area, regions) }

type client struct {
	c     *Client
	every time.Duration
}

// isShared is true for the shared-vCPU (Cost-Optimized and Learning) types.
func isShared(t string) bool {
	for _, p := range []string{"DEV1-", "PLAY2-", "PRO2-", "STARDUST1-"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// Sizes lists Instance types across the zones, with the zones each is sold in. Prices are the
// monthly EUR price converted to USD; where zones differ, the highest is shown.
func (c *client) Sizes(ctx context.Context) ([]providers.Size, error) {
	bySlug := map[string]*providers.Size{}
	for _, zone := range Zones {
		types, err := c.c.ServerTypes(ctx, zone)
		if err != nil {
			return nil, err
		}
		for slug, t := range types {
			if t.EndOfService || t.MonthlyPrice <= 0 {
				continue
			}
			s := bySlug[slug]
			if s == nil {
				arch := t.Arch
				if arch == "arm" {
					arch = "arm64"
				}
				s = &providers.Size{Slug: slug, MemoryMB: int(t.RAM / (1 << 20)), VCPUs: t.NCPUs, DiskGB: rootGB(t), Currency: "EUR", Shared: isShared(slug), Arch: arch}
				bySlug[slug] = s
			}
			s.Regions = append(s.Regions, zone)
			s.PriceMonthly = math.Max(s.PriceMonthly, math.Round(t.MonthlyPrice*EURToUSD*100)/100)
		}
	}
	out := make([]providers.Size, 0, len(bySlug))
	for _, s := range bySlug {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

// rootGB is the root volume PaaSOut gives an Instance type: RootVolumeGB, or the type's
// minimum if larger.
func rootGB(t ServerType) int {
	minGB := int((t.VolumesConstraint.MinSize + 1e9 - 1) / 1e9)
	return max(RootVolumeGB, minGB)
}

func (c *client) EnsureSSHKey(ctx context.Context, name, pub string) (string, error) {
	return c.c.EnsureKey(ctx, name, pub)
}

// FindServer looks for a PaaSOut-tagged Instance by name in every zone (a plan's zone is
// always one of them: sizes are only listed there).
func (c *client) FindServer(ctx context.Context, name, _ string) (*providers.Server, error) {
	for _, zone := range Zones {
		s, err := c.c.FindServer(ctx, zone, name)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return server(s, zone), nil
		}
	}
	return nil, nil
}

// CreateServer creates the Instance (Ubuntu 24.04 on a block storage root volume, a public
// IPv4, tagged paasout), sets its cloud-init user data, attaches the Private Network if given,
// and powers it on. Its SSH access comes from the project's SSH keys (EnsureSSHKey).
func (c *client) CreateServer(ctx context.Context, r providers.CreateRequest) (*providers.Server, error) {
	zone := r.Region
	types, err := c.c.ServerTypes(ctx, zone)
	if err != nil {
		return nil, err
	}
	t, ok := types[r.Size]
	if !ok {
		return nil, fmt.Errorf("Scaleway has no Instance type %q in %s", r.Size, zone)
	}
	tags := []string{"paasout"}
	for _, x := range r.Tags {
		if !contains(tags, x) {
			tags = append(tags, x)
		}
	}
	s, err := c.c.CreateServer(ctx, zone, CreateRequest{Name: r.Name, CommercialType: r.Size, Image: "ubuntu_noble", Project: c.c.Project, Tags: tags,
		DynamicIPRequired: true, Volumes: map[string]Volume{"0": {Size: int64(rootGB(t)) * 1e9, VolumeType: "sbs_volume"}}})
	if err != nil {
		return nil, err
	}
	// A half-set-up Instance must not be left for the next apply to reuse (it would never
	// start properly): delete it, so retrying creates a fresh one.
	fail := func(step string, err error) (*providers.Server, error) {
		if derr := c.c.Delete(ctx, zone, s.ID); derr != nil {
			return nil, fmt.Errorf("Scaleway Instance %s (%s) was created but %s failed: %w; deleting it also failed (%v): delete it and its root volume in the console, then retry", r.Name, s.ID, step, err, derr)
		}
		return nil, fmt.Errorf("Scaleway Instance %s was created but %s failed: %w. PaaSOut deleted the Instance; its %d GB root volume may remain under Block Storage in the console (delete it to stop its billing). Retry when ready", r.Name, step, err, rootGB(t))
	}
	if err := c.c.SetUserData(ctx, zone, s.ID, "cloud-init", r.UserData); err != nil {
		return fail("setting its cloud-init", err)
	}
	if r.VPC != "" {
		if err := c.c.AttachPrivateNetwork(ctx, zone, s.ID, r.VPC); err != nil {
			return fail("attaching the Private Network", err)
		}
	}
	if err := c.c.Action(ctx, zone, s.ID, "poweron"); err != nil {
		return fail("powering it on", err)
	}
	return server(s, zone), nil
}

// stoppedGrace is how long WaitReady tolerates a stopped Instance.
var stoppedGrace = 90 * time.Second

// WaitReady polls until the Instance is running with a public IPv4. The id is zone/uuid.
func (c *client) WaitReady(ctx context.Context, id string) (*providers.Server, error) {
	zone, uuid, ok := strings.Cut(id, "/")
	if !ok || zone == "" || uuid == "" {
		return nil, fmt.Errorf("bad Scaleway server id %q (want zone/id)", id)
	}
	var stoppedSince time.Time
	for {
		s, err := c.c.Get(ctx, zone, uuid)
		if err != nil {
			return nil, err
		}
		if s.State == "running" && s.IPv4() != "" {
			return server(s, zone), nil
		}
		// Briefly "stopped" right after power-on is normal; staying stopped means it was left
		// by an interrupted create and will never come up by waiting.
		if s.State == "stopped" {
			if stoppedSince.IsZero() {
				stoppedSince = time.Now()
			} else if time.Since(stoppedSince) > stoppedGrace {
				return nil, fmt.Errorf("Scaleway Instance %s (%s) stays stopped; it was probably left by an interrupted create. Delete it (and its root volume) in the console, then apply again", s.Name, uuid)
			}
		} else {
			stoppedSince = time.Time{}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("Scaleway Instance %s not running in time (state %s)", uuid, s.State)
		case <-time.After(c.every):
		}
	}
}

func server(s *Server, zone string) *providers.Server {
	if zone == "" {
		zone = s.Zone
	}
	return &providers.Server{ID: zone + "/" + s.ID, Name: s.Name, Status: s.State, PublicIP: s.IPv4(), Region: zone, Size: s.CommercialType}
}
