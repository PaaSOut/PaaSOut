package migrate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/providers"
)

// fakeSizesProvider is a provider whose client only lists sizes.
type fakeSizesProvider struct {
	sizes   []providers.Size
	noToken bool
}

func (f fakeSizesProvider) Info() providers.Info {
	return providers.Info{Name: "acme", Title: "Acme Cloud", TokenEnv: []string{"ACME_TOKEN"}}
}

func (f fakeSizesProvider) Client() (providers.Client, error) {
	if f.noToken {
		return nil, &providers.MissingTokenError{Info: f.Info()}
	}
	return fakeSizesClient{f.sizes}, nil
}

func (fakeSizesProvider) RegionFor(area providers.Area) string {
	if area == providers.EUCentral {
		return "fra1"
	}
	return "nyc1"
}

type fakeSizesClient struct{ sizes []providers.Size }

func (c fakeSizesClient) Sizes(context.Context) ([]providers.Size, error) { return c.sizes, nil }
func (fakeSizesClient) EnsureSSHKey(context.Context, string, string) (string, error) {
	return "", errors.New("read-only")
}
func (fakeSizesClient) FindServer(context.Context, string, string) (*providers.Server, error) {
	return nil, nil
}
func (fakeSizesClient) CreateServer(context.Context, providers.CreateRequest) (*providers.Server, error) {
	return nil, errors.New("read-only")
}
func (fakeSizesClient) WaitReady(context.Context, string) (*providers.Server, error) {
	return nil, errors.New("read-only")
}

func useProvider(t *testing.T, p providers.Provider) {
	t.Helper()
	getProvider = func(name string) (providers.Provider, bool) {
		if name == p.Info().Name {
			return p, true
		}
		return providers.Get(name)
	}
	t.Cleanup(func() { getProvider = providers.Get })
}

func TestSizes(t *testing.T) {
	list := []providers.Size{
		{Slug: "big", MemoryMB: 8192, VCPUs: 4, PriceMonthly: 48, Shared: true},
		{Slug: "small", MemoryMB: 1024, VCPUs: 1, PriceMonthly: 6, Shared: true},
		{Slug: "medium", MemoryMB: 4096, VCPUs: 2, PriceMonthly: 24, Shared: true},
		{Slug: "two", MemoryMB: 2048, VCPUs: 1, PriceMonthly: 12, Shared: true},
		{Slug: "dedicated", MemoryMB: 4096, VCPUs: 2, PriceMonthly: 20},                               // not shared
		{Slug: "arm", MemoryMB: 4096, VCPUs: 2, PriceMonthly: 10, Shared: true, Arch: "arm64"},        // not x86
		{Slug: "elsewhere", MemoryMB: 4096, PriceMonthly: 9, Shared: true, Regions: []string{"fra1"}}, // not in nyc1
	}
	useProvider(t, fakeSizesProvider{sizes: list})
	ctx := context.Background()
	slugs := func(l *SizeList) (all, fits, suggested string) {
		for _, s := range l.Sizes {
			all += s.Slug + " "
			if s.Fits {
				fits += s.Slug + " "
			}
			if s.Suggested {
				suggested += s.Slug
			}
		}
		return
	}

	// Exactly at a boundary: 2048 MB fits a 2048 MB size, as PickSize decides.
	l, err := Sizes(ctx, "acme", "nyc1", "", 2048)
	if err != nil {
		t.Fatal(err)
	}
	all, fits, suggested := slugs(l)
	if all != "small two medium big " || fits != "two medium big " || suggested != "two" || l.NeedMB != 2048 || l.Region != "nyc1" || l.Provider != "acme" {
		t.Errorf("2048: %+v (%q %q %q)", l, all, fits, suggested)
	}
	// One MB over picks the next size; below the floor still asks for 2048, as plan does.
	if l, _ = Sizes(ctx, "acme", "nyc1", "", 2049); func() string { _, _, s := slugs(l); return s }() != "medium" {
		t.Errorf("2049: %+v", l)
	}
	if l, _ = Sizes(ctx, "acme", "nyc1", "", 512); l.NeedMB != MinNewServerMB {
		t.Errorf("floor: %+v", l)
	}
	// Plan's pick and the suggestion agree.
	for _, need := range []int{512, 2048, 2049, 4096, 5000} {
		l, _ := Sizes(ctx, "acme", "nyc1", "", need)
		_, _, s := slugs(l)
		want, _ := providers.PickSize(list, "nyc1", max(need, MinNewServerMB))
		if s != want.Slug {
			t.Errorf("need %d: suggested %q, PickSize %q", need, s, want.Slug)
		}
	}
	// Nothing fits: listed, none suggested.
	if l, _ = Sizes(ctx, "acme", "nyc1", "", 16384); func() string { _, f, s := slugs(l); return f + s }() != "" || len(l.Sizes) != 4 {
		t.Errorf("too big: %+v", l)
	}
	// No region: the provider's nearest to the app's.
	if l, _ = Sizes(ctx, "acme", "", "fra", 2048); l.Region != "fra1" || len(l.Sizes) != 5 || l.Sizes[1].Slug != "elsewhere" || !l.Sizes[1].Suggested {
		t.Errorf("near fra: %+v", l)
	}

	if _, err := Sizes(ctx, "nope", "", "", 0); err == nil {
		t.Error("unknown provider")
	}
	useProvider(t, fakeSizesProvider{noToken: true})
	if _, err := Sizes(ctx, "acme", "", "", 0); err == nil || !strings.Contains(err.Error(), "set ACME_TOKEN") {
		t.Errorf("no token: %v", err)
	}
}
