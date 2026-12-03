package cmds

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/docs"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/sources"
	"github.com/hillelcoren/paasout/internal/version"
)

type schemaIn struct {
	Command string `json:"command" cli:"arg" jsonschema:"a command name (e.g. plan, servers list) or MCP tool name (servers_list)"`
}

type docsIn struct {
	Topic string `json:"topic,omitempty" cli:"arg" jsonschema:"a topic name; omit to list topics"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "sources", Effect: commands.EffectRead,
		Summary: "List the platforms and files PaaSOut can read apps from, with their reference forms and tokens",
		Input:   &noIn{},
		Run: func(ctx context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			all := sources.All()
			var b strings.Builder
			for _, s := range all {
				fmt.Fprintf(&b, "%s: %s: %s", s.Name, s.Title, strings.Join(s.Refs, " | "))
				if len(s.TokenEnv) > 0 {
					fmt.Fprintf(&b, " (token: %s)", s.TokenEnv[0])
				}
				b.WriteString("\n")
			}
			return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: all}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "targets", Effect: commands.EffectRead,
		Summary: "List where apps can go: runtimes (what they run on) and server providers (new or existing servers)",
		Input:   &noIn{},
		Run: func(ctx context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			rts := runtimes.All()
			provs := providers.All()
			var b strings.Builder
			b.WriteString("Runtimes (--runtime):\n")
			for _, r := range rts {
				fmt.Fprintf(&b, "  %s: %s\n", r.Name, r.Title)
			}
			b.WriteString("Servers:\n  existing server: --host user@address (any Linux server you can ssh into)\n")
			for _, p := range provs {
				fmt.Fprintf(&b, "  new %s server: --new --provider %s (token: %s)\n", p.Title, p.Name, p.TokenEnv[0])
			}
			return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: map[string]any{"runtimes": rts, "providers": provs}}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "gotchas", Effect: commands.EffectRead,
		Summary: "List every gotcha rule PaaSOut checks (what platforms do silently)",
		Input:   &noIn{},
		Run: func(ctx context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			cat := gotchas.Catalog()
			var b strings.Builder
			for _, r := range cat {
				fmt.Fprintf(&b, "%s: %s\n", r.ID, r.Title)
			}
			return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: cat}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "commands", Effect: commands.EffectRead,
		Summary: "List every command with its effect and flags (machine-readable help)",
		Input:   &noIn{},
		Run: func(ctx context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			type cmdInfo struct {
				*commands.Command
				Tool   string           `json:"tool,omitempty"`
				Fields []commands.Field `json:"fields"`
			}
			var out []cmdInfo
			var b strings.Builder
			for _, c := range commands.All() {
				ci := cmdInfo{Command: c, Fields: c.Fields()}
				if !c.CLIOnly {
					ci.Tool = c.Tool()
				}
				out = append(out, ci)
				fmt.Fprintf(&b, "%-16s [%s] %s\n", c.Name, c.Effect, c.Summary)
			}
			return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: out}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "schema", Effect: commands.EffectRead,
		Summary: "Show a command's input JSON Schema",
		Input:   &schemaIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*schemaIn)
			c, ok := commands.Get(in.Command)
			if !ok {
				return nil, commands.Errorf("UNKNOWN_COMMAND", commands.ExitUsage, "`paasout commands` lists them", "no command %q", in.Command)
			}
			s, err := c.Schema()
			if err != nil {
				return nil, err
			}
			data, _ := json.MarshalIndent(s, "", "  ")
			return &commands.Result{OK: true, Summary: string(data), Data: s}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "docs", Effect: commands.EffectRead,
		Summary: "Read PaaSOut's built-in docs (offline): install, getting started, sources, servers, runtimes, databases, cutover, approvals, agents and more; with no topic, lists them",
		Input:   &docsIn{},
		Run: func(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
			in := raw.(*docsIn)
			if in.Topic == "" {
				var b strings.Builder
				for _, t := range docs.Topics() {
					fmt.Fprintf(&b, "%s: %s\n", t, docs.Title(t))
				}
				return &commands.Result{OK: true, Summary: strings.TrimRight(b.String(), "\n"), Data: docs.Topics()}, nil
			}
			s, ok := docs.Get(in.Topic)
			if !ok {
				return nil, commands.Errorf("UNKNOWN_TOPIC", commands.ExitUsage, "topics: "+strings.Join(docs.Topics(), ", "), "no docs topic %q", in.Topic)
			}
			return &commands.Result{OK: true, Summary: s}, nil
		},
	})

	commands.Register(&commands.Command{
		Name: "version", Effect: commands.EffectRead,
		Summary: "Show the PaaSOut version",
		Input:   &noIn{},
		Run: func(ctx context.Context, e *commands.Env, _ any) (*commands.Result, error) {
			return &commands.Result{OK: true, Summary: "paasout " + version.Version, Data: map[string]string{"version": version.Version}}, nil
		},
	})
}
