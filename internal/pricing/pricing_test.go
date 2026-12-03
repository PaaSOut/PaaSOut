package pricing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
)

func app() *model.App {
	return &model.App{Name: "shop", Source: model.Origin{Kind: "digitalocean-app-platform"}, Components: []model.Component{
		{Name: "web", Kind: model.KindService, SizeSlug: "apps-s-1vcpu-1gb", Instances: 2},
		{Name: "worker", Kind: model.KindWorker, SizeSlug: "apps-s-1vcpu-0.5gb"},
		{Name: "migrate", Kind: model.KindJob, SizeSlug: "apps-s-1vcpu-1gb"},
	}}
}

func TestAppPlatformLivePrices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/apps/tiers/instance_sizes" || r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(`{"instance_sizes":[{"slug":"apps-s-1vcpu-0.5gb","usd_per_month":"5.00"},{"slug":"apps-s-1vcpu-1gb","usd_per_month":"12.00"}]}`))
	}))
	defer srv.Close()
	DOBaseURL = srv.URL
	t.Setenv("DIGITALOCEAN_TOKEN", "t")
	c := Estimate(context.Background(), app(), 0)
	if c == nil || c.MonthlyUSD != 29 || !strings.Contains(c.Basis, "3 containers") {
		t.Fatalf("%+v", c)
	}
	s := Compare(c, 12, "a new DigitalOcean s-1vcpu-2gb")
	if s.MonthlyUSD != 17 || s.AnnualUSD != 204 || !strings.Contains(s.Text(), "about $204 a year") {
		t.Errorf("%+v %s", s, s.Text())
	}
	// An unknown size gives no number rather than a wrong one.
	a := app()
	a.Components[0].SizeSlug = "apps-x-unknown"
	if Estimate(context.Background(), a, 0) != nil {
		t.Error("unknown size priced")
	}
}

func TestOverrideAndUnknown(t *testing.T) {
	t.Setenv("DIGITALOCEAN_TOKEN", "")
	if Estimate(context.Background(), app(), 0) != nil {
		t.Error("no token must mean no estimate")
	}
	c := Estimate(context.Background(), &model.App{Source: model.Origin{Kind: "fly"}}, 80)
	if c == nil || c.MonthlyUSD != 80 {
		t.Errorf("%+v", c)
	}
	if s := Compare(&Current{MonthlyUSD: 10, Basis: "x"}, 24, "y"); !strings.Contains(s.Text(), "no savings") {
		t.Errorf("%s", s.Text())
	}
}
