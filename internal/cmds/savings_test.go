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
	if got := share(); got != "Moved acme-shop off App Platform with PaaSOut: $40 → $25 a month. https://PaaSOut.com" {
		t.Errorf("share: %q", got)
	}
	// Never claim a saving that wasn't computed, or that isn't one.
	p.Savings = nil
	if got := share(); strings.Contains(got, "$") || !strings.Contains(got, "--current-cost") {
		t.Errorf("unknown cost: %q", got)
	}
	// Onto a server already running: nothing new to pay, but the old bill wasn't swapped for $0.
	p.Target = migrate.Target{Server: "apps-1"}
	p.Savings = pricing.Compare(&pricing.Current{MonthlyUSD: 40, Basis: "your bill"}, 0, "your existing server apps-1, already paid for")
	if got := share(); got != "Moved acme-shop off App Platform onto a server I already run with PaaSOut, saving about $40 a month. https://PaaSOut.com" {
		t.Errorf("existing server: %q", got)
	}
	// --keep with --current-cost: the bill includes parts that stay and still bill there.
	p.Target = migrate.Target{Server: "apps-1", New: true}
	p.Inputs = migrate.Inputs{CurrentCost: 40, Keep: []string{"docs"}}
	p.Savings = pricing.Compare(&pricing.Current{MonthlyUSD: 40, Basis: "your bill"}, 25, "a new DigitalOcean s-2vcpu-4gb")
	if got := share(); !strings.Contains(got, "docs") || !strings.Contains(got, "$40 → $25") || !strings.Contains(got, "still") {
		t.Errorf("kept parts: %q", got)
	}
	p.Inputs = migrate.Inputs{}
	p.Savings = pricing.Compare(&pricing.Current{MonthlyUSD: 20, Basis: "your bill"}, 24, "a new server")
	if got := share(); strings.Contains(got, "$") || !strings.Contains(got, "doesn't lower") {
		t.Errorf("no saving: %q", got)
	}
}
