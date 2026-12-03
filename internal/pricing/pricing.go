// Package pricing estimates what an app costs on its PaaS today, to show the savings of a
// migration before anything is created. Prices come from the PaaS's own API where it publishes
// them (DigitalOcean App Platform) or from the person (--current-cost: their real bill), never
// from a hardcoded table that goes stale.
package pricing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/providers"
)

// Current is the app's monthly cost on its PaaS.
type Current struct {
	MonthlyUSD float64 `json:"monthly_usd"`
	// Basis says where the number comes from, in plain words.
	Basis string `json:"basis"`
	// Partial is true when parts of the bill aren't included (managed databases, bandwidth).
	Partial bool `json:"partial,omitempty"`
}

// Estimator prices one source kind.
type Estimator func(ctx context.Context, app *model.App) (*Current, error)

var estimators = map[string]Estimator{
	"digitalocean-app-platform": appPlatform,
}

// Register adds an estimator for a source kind.
func Register(kind string, e Estimator) { estimators[kind] = e }

// Estimate returns the app's current monthly cost: override (the person's own number) when
// set, else the source's estimator, else nil.
func Estimate(ctx context.Context, app *model.App, override float64) *Current {
	if override > 0 {
		return &Current{MonthlyUSD: override, Basis: "your bill"}
	}
	e, ok := estimators[app.Source.Kind]
	if !ok {
		return nil
	}
	c, err := e(ctx, app)
	if err != nil || c == nil {
		return nil
	}
	return c
}

// Savings compares the current cost with the new one.
type Savings struct {
	Current       *Current `json:"current,omitempty"`
	NewMonthlyUSD float64  `json:"new_monthly_usd"`
	NewBasis      string   `json:"new_basis"`
	MonthlyUSD    float64  `json:"monthly_savings_usd"`
	AnnualUSD     float64  `json:"annual_savings_usd"`
	// ExistingServer: the app goes onto a server already paid for, so the move adds no cost
	// (NewMonthlyUSD is 0, which isn't what the app costs from now on).
	ExistingServer bool `json:"existing_server,omitempty"`
	// KeptOnBill are the parts kept on the old platform (--keep) that the current cost includes
	// (it's the person's whole bill, --current-cost): they go on billing there, so the real
	// saving is smaller by their cost, which PaaSOut doesn't know.
	KeptOnBill []string `json:"kept_on_bill,omitempty"`
}

// KeptCost says what the kept parts still cost, e.g. "docs still costs" or "docs and cache
// still cost"; "" when the current cost doesn't include any.
func (s *Savings) KeptCost() string {
	if s == nil || len(s.KeptOnBill) == 0 {
		return ""
	}
	if len(s.KeptOnBill) == 1 {
		return s.KeptOnBill[0] + " still costs"
	}
	return strings.Join(s.KeptOnBill[:len(s.KeptOnBill)-1], ", ") + " and " + s.KeptOnBill[len(s.KeptOnBill)-1] + " still cost"
}

// keptNote is KeptCost as a clause for Text and Line.
func (s *Savings) keptNote() string {
	if s.KeptCost() == "" {
		return ""
	}
	return "today's cost is your whole bill, and what " + s.KeptCost() + " on the old platform isn't taken off it, so the real saving is smaller by that"
}

// Compare builds Savings; nil when the current cost is unknown.
func Compare(cur *Current, newMonthly float64, newBasis string) *Savings {
	if cur == nil {
		return nil
	}
	s := &Savings{Current: cur, NewMonthlyUSD: newMonthly, NewBasis: newBasis, MonthlyUSD: cur.MonthlyUSD - newMonthly}
	s.AnnualUSD = s.MonthlyUSD * 12
	return s
}

// Text renders savings in one line.
func (s *Savings) Text() string {
	if s == nil {
		return ""
	}
	partial := ""
	if s.Current.Partial {
		partial = ", not counting managed databases or bandwidth"
	}
	kept := ""
	if n := s.keptNote(); n != "" {
		kept = " Note: " + n + "."
	}
	if s.MonthlyUSD <= 0 {
		return fmt.Sprintf("Cost: $%.2f/month now (%s%s) vs $%.2f/month after (%s): no savings at this size.%s",
			s.Current.MonthlyUSD, s.Current.Basis, partial, s.NewMonthlyUSD, s.NewBasis, kept)
	}
	pct := 100 * s.MonthlyUSD / s.Current.MonthlyUSD
	return fmt.Sprintf("Savings: $%.2f/month now (%s%s) → $%.2f/month (%s): about $%.0f a year (%.0f%% less).%s",
		s.Current.MonthlyUSD, s.Current.Basis, partial, s.NewMonthlyUSD, s.NewBasis, s.AnnualUSD, pct, kept)
}

// Line is the saving in a few words, e.g. "acme-shop: $40 → $25/mo, about $180/yr saved (38%)";
// "" unless there is one.
func (s *Savings) Line(app string) string {
	if s == nil || s.Current == nil || s.MonthlyUSD <= 0 {
		return ""
	}
	line := fmt.Sprintf("%s: %s → %s/mo, about $%.0f/yr saved (%.0f%%)", app, USD(s.Current.MonthlyUSD), USD(s.NewMonthlyUSD),
		s.AnnualUSD, 100*s.MonthlyUSD/s.Current.MonthlyUSD)
	if s.ExistingServer {
		line = fmt.Sprintf("%s: about %s/mo saved ($%.0f/yr), onto a server already paid for", app, USD(s.MonthlyUSD), s.AnnualUSD)
	}
	if n := s.keptNote(); n != "" {
		line += "; " + n
	}
	return line
}

// USD shows a dollar amount, whole dollars without cents.
func USD(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("$%d", int64(v))
	}
	return fmt.Sprintf("$%.2f", v)
}

// DOBaseURL overrides the DigitalOcean API endpoint (tests).
var DOBaseURL = "https://api.digitalocean.com"

// appPlatform prices App Platform components from DigitalOcean's own instance-size list. It
// needs a DigitalOcean token (any read scope); without one the cost is unknown.
func appPlatform(ctx context.Context, app *model.App) (*Current, error) {
	token := providers.Token("DIGITALOCEAN_TOKEN", "DIGITALOCEAN_ACCESS_TOKEN")
	if token == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", DOBaseURL+"/v2/apps/tiers/instance_sizes", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("instance sizes: %s", resp.Status)
	}
	var out struct {
		InstanceSizes []struct {
			Slug        string `json:"slug"`
			USDPerMonth string `json:"usd_per_month"`
		} `json:"instance_sizes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	price := map[string]float64{}
	for _, s := range out.InstanceSizes {
		if v, err := strconv.ParseFloat(s.USDPerMonth, 64); err == nil {
			price[s.Slug] = v
		}
	}
	total, n := 0.0, 0
	for _, c := range app.Components {
		if c.Kind != model.KindService && c.Kind != model.KindWorker {
			continue // jobs bill per run and static sites are mostly free: left out
		}
		slug := c.SizeSlug
		if slug == "" {
			slug = "apps-s-1vcpu-0.5gb"
		}
		p, ok := price[slug]
		if !ok {
			return nil, nil // an unknown size: better no number than a wrong one
		}
		count := c.Instances
		if count < 1 {
			count = 1
		}
		total += p * float64(count)
		n += count
	}
	if n == 0 {
		return nil, nil
	}
	return &Current{MonthlyUSD: total, Basis: fmt.Sprintf("App Platform list prices for %d container%s", n, plural(n)),
		Partial: len(app.Databases) > 0 || app.HasEnv("DB_HOST") || app.HasEnv("DATABASE_URL")}, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Basis words for the new side.
func NewServerBasis(provider, size string) string {
	return fmt.Sprintf("a new %s %s", strings.TrimSpace(provider), size)
}
