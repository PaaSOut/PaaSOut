package migrate

import (
	"context"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/providers"
)

// MinNewServerMB is the least RAM plan picks for a new server: image builds want headroom.
const MinNewServerMB = 2048

// SizeChoice is one size a new server could have, for choosing before planning.
type SizeChoice struct {
	providers.Size
	// Fits says the size has the RAM needed.
	Fits bool `json:"fits"`
	// Suggested marks the size plan picks when no --size is given.
	Suggested bool `json:"suggested"`
}

// SizeList is a provider's sizes in one region, cheapest first.
type SizeList struct {
	Provider string       `json:"provider"`
	Region   string       `json:"region"`
	NeedMB   int          `json:"need_mb"`
	Sizes    []SizeChoice `json:"sizes"`
}

// Sizes lists the sizes plan chooses from for a new server: the provider's shared-CPU x86 sizes
// offered in region (the filter PickSize uses), cheapest first, with which have needMB (at
// least MinNewServerMB, as plan asks) and which plan would pick. region "" means the
// provider's region nearest near (a platform's region name such as nyc; "" for its default).
// It only reads.
func Sizes(ctx context.Context, provider, region, near string, needMB int) (*SizeList, error) {
	prov, ok := getProvider(provider)
	if !ok {
		return nil, commands.Errorf("UNKNOWN_PROVIDER", commands.ExitUsage, "available: "+strings.Join(providers.Names(), ", "), "no provider %q", provider)
	}
	if region == "" {
		region = prov.RegionFor(providers.AreaOf(near))
	}
	if needMB < MinNewServerMB {
		needMB = MinNewServerMB
	}
	c, err := prov.Client()
	if err != nil {
		return nil, commands.AsError(err)
	}
	all, err := c.Sizes(ctx)
	if err != nil {
		return nil, err
	}
	pick, picked := providers.PickSize(all, region, needMB)
	out := &SizeList{Provider: prov.Info().Name, Region: region, NeedMB: needMB, Sizes: []SizeChoice{}}
	for _, s := range all {
		// PickSize's filter, without the memory floor: a size too small is listed as not fitting.
		if _, ok := providers.PickSize([]providers.Size{s}, region, 0); !ok {
			continue
		}
		out.Sizes = append(out.Sizes, SizeChoice{Size: s, Fits: s.MemoryMB >= needMB, Suggested: picked && s.Slug == pick.Slug})
	}
	sort.SliceStable(out.Sizes, func(i, j int) bool {
		a, b := out.Sizes[i], out.Sizes[j]
		if a.PriceMonthly != b.PriceMonthly {
			return a.PriceMonthly < b.PriceMonthly
		}
		return a.MemoryMB > b.MemoryMB
	})
	return out, nil
}
