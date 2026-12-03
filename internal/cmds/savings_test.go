package cmds

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/pricing"
)

func TestSavingsShareText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	p := &migrate.Plan{App: "acme-shop", Source: model.Origin{Kind: "digitalocean-app-platform"},
		Savings: pricing.Compare(&pricing.Current{MonthlyUSD: 40, Basis: "your bill"}, 25, "a new DigitalOcean s-2vcpu-4gb")}
	share := func() string {
		t.Helper()
		if err := migrate.SavePlan(p, path); err != nil {
			t.Fatal(err)
		}
		res, err := runCmd(t, "savings", &savingsIn{Plan: path})
		if err != nil {
			t.Fatal(err)
		}
		return res.Summary
	}
	if got := share(); got != "Moved acme-shop off App Platform with PaaSOut: $40 → $25 a month. https://paasout.com" {
		t.Errorf("share: %q", got)
	}
	// Never claim a saving that wasn't computed, or that isn't one.
	p.Savings = nil
	if got := share(); strings.Contains(got, "$") || !strings.Contains(got, "--current-cost") {
		t.Errorf("unknown cost: %q", got)
	}
	p.Savings = pricing.Compare(&pricing.Current{MonthlyUSD: 20, Basis: "your bill"}, 24, "a new server")
	if got := share(); strings.Contains(got, "$") || !strings.Contains(got, "doesn't lower") {
		t.Errorf("no saving: %q", got)
	}
}
