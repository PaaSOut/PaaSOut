package cmds

import (
	"context"
	"fmt"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/pricing"
)

type savingsIn struct {
	Plan string `json:"plan" cli:"arg" jsonschema:"path to the plan file"`
}

// platformNames are the PaaS names in a share text, by source kind.
var platformNames = map[string]string{
	"digitalocean-app-platform": "App Platform", "heroku": "Heroku", "render": "Render",
	"railway": "Railway", "fly-io": "Fly.io", "vercel": "Vercel", "netlify": "Netlify",
}

func init() {
	commands.Register(&commands.Command{
		Name: "savings", Effect: commands.EffectRead,
		Summary:     "A short text to share what moving an app saved, from its plan's cost estimate",
		Description: "Reads the plan file only. Says nothing about money when the plan doesn't know today's cost or the move saves nothing.",
		Examples:    []commands.Example{{Description: "After cutover", CLI: "paasout savings paasout-plan-shop.json"}},
		Input:       &savingsIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			p, err := migrate.ReadPlan(raw.(*savingsIn).Plan)
			if err != nil {
				return nil, err
			}
			s := p.Savings
			if s.Line(p.App) == "" {
				why := "the plan doesn't know what it costs today (plan with --current-cost and your monthly bill)"
				if s != nil {
					why = "the move doesn't lower its monthly cost"
				}
				return &commands.Result{OK: true, Summary: "No saving to share for " + p.App + ": " + why + ".", Data: map[string]any{"app": p.App}}, nil
			}
			from := "onto its own server"
			if name, ok := platformNames[p.Source.Kind]; ok {
				from = "off " + name
			}
			share := fmt.Sprintf("Moved %s %s with PaaSOut: %s → %s a month. https://PaaSOut.com",
				p.App, from, pricing.USD(s.Current.MonthlyUSD), pricing.USD(s.NewMonthlyUSD))
			kept := s.KeptCost()
			if kept == "" && p.Inputs.CurrentCost > 0 && len(p.Inputs.Keep) > 0 {
				kept = (&pricing.Savings{KeptOnBill: p.Inputs.Keep}).KeptCost()
			}
			if kept != "" {
				// --current-cost is the whole bill: the kept parts go on billing there.
				share = fmt.Sprintf("Moved %s %s with PaaSOut: %s → %s a month, plus what %s there. https://PaaSOut.com",
					p.App, from, pricing.USD(s.Current.MonthlyUSD), pricing.USD(s.NewMonthlyUSD), kept)
			}
			if !p.Target.New && s.NewMonthlyUSD == 0 {
				// The server was already running: the move adds nothing, but the app doesn't cost $0.
				less := ""
				if kept != "" {
					less = ", less what " + kept + " there"
				}
				share = fmt.Sprintf("Moved %s %s onto a server I already run with PaaSOut, saving about %s a month%s. https://PaaSOut.com",
					p.App, from, pricing.USD(s.MonthlyUSD), less)
			}
			return &commands.Result{OK: true, Summary: share, Data: map[string]any{"app": p.App, "share": share, "savings": s}}, nil
		},
	})
}
