package ui

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// The demo's stand-in price lists are the site's (site/prices.json), so the demo's numbers are
// the ones PaaSOut.com shows.
func TestDemoPricesMatchSite(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "site", "prices.json"))
	if err != nil {
		t.Fatal(err)
	}
	var prices struct {
		Platforms []struct {
			ID             string  `json:"id"`
			ManagedDBPrice float64 `json:"managed_db_price"`
			Sizes          []struct {
				RAM   int     `json:"ram_mb"`
				Price float64 `json:"price"`
			} `json:"sizes"`
		} `json:"platforms"`
		Providers []struct {
			ID      string `json:"id"`
			Servers []struct {
				RAM   int     `json:"ram_mb"`
				Price float64 `json:"price"`
			} `json:"servers"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(data, &prices); err != nil {
		t.Fatal(err)
	}
	price := map[string]map[int]float64{}
	for _, p := range prices.Providers {
		price[p.ID] = map[int]float64{}
		for _, s := range p.Servers {
			price[p.ID][s.RAM] = s.Price
		}
	}
	for id, list := range map[string][]demoSize{"hetzner": demoHetzner, "digitalocean": demoDroplet} {
		for _, s := range list {
			if want := price[id][s.MB]; want != s.USD {
				t.Errorf("%s %s: demo $%.2f, site $%.2f", id, s.Slug, s.USD, want)
			}
		}
	}
	for _, p := range prices.Platforms {
		if p.ID != "app-platform" {
			continue
		}
		byRAM := map[int]float64{}
		for _, s := range p.Sizes {
			byRAM[s.RAM] = s.Price
		}
		for _, s := range demoAppPlatform {
			if s.Slug == "apps-s-1vcpu-0.5gb" && s.USD != byRAM[512] || s.Slug == "apps-s-1vcpu-1gb-fixed" && s.USD != byRAM[1024] {
				t.Errorf("App Platform %s: demo $%.2f doesn't match the site", s.Slug, s.USD)
			}
		}
		if got := byRAM[1024] + 2*byRAM[512] + p.ManagedDBPrice; math.Abs(got-demoBill) > 0.001 {
			t.Errorf("demo bill $%.2f, site's web + 2 workers + managed Postgres $%.2f", demoBill, got)
		}
	}
}
