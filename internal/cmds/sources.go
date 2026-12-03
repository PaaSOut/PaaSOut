package cmds

import (
	"context"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/sources"
)

type sourceAppsIn struct {
	Source string `json:"source" cli:"arg" jsonschema:"an API source name or prefix, e.g. do, heroku, render, railway, fly, vercel, netlify"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "sources apps", Effect: commands.EffectRead,
		Summary:  "List the apps in a PaaS account (read-only token), with the reference to analyze or plan each",
		Examples: []commands.Example{{Description: "List App Platform apps", CLI: "paasout sources apps do"}},
		Input:    &sourceAppsIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*sourceAppsIn)
			src, ok := sources.ByName(in.Source)
			if !ok {
				return nil, commands.Errorf("UNKNOWN_SOURCE", commands.ExitUsage, "`paasout sources` lists them", "no source %q", in.Source)
			}
			lister, ok := src.(sources.Lister)
			if !ok {
				return nil, commands.Errorf("NOT_LISTABLE", commands.ExitUsage, "pass the app's spec file or reference directly", "%s can't list apps", src.Info().Title)
			}
			apps, err := lister.List(ctx)
			if err != nil {
				return nil, sourceErr(err)
			}
			if len(apps) == 0 {
				return &commands.Result{OK: true, Summary: "No apps found in this " + src.Info().Title + " account.", Data: apps}, nil
			}
			var b strings.Builder
			for _, a := range apps {
				fmt.Fprintf(&b, "%s  %s", a.Ref, a.Name)
				if a.Detail != "" {
					b.WriteString("  " + a.Detail)
				}
				b.WriteString("\n")
			}
			first := apps[0].Ref
			return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: apps,
				Next: []commands.Next{{Why: "Analyze one", CLI: "paasout analyze " + first, Tool: "analyze", Args: map[string]any{"source": first}}}}, nil
		},
	})
}

func sourceErr(err error) error {
	type hinter interface{ Hint() string }
	e := commands.AsError(err)
	if h, ok := err.(hinter); ok {
		e.Hint = h.Hint()
	}
	e.Code = "SOURCE_ERROR"
	return e
}
