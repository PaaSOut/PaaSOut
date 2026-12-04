// Package mcpserver serves every registry command as an MCP tool, with the docs and the gotcha
// catalog as resources and a migrate-app prompt. Tools mirror the CLI exactly; the one thing an
// agent can't do is approve a plan (that stays with a person, unless --approve=auto).
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/docs"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// New builds the server.
func New(approve commands.ApproveMode) (*mcp.Server, error) {
	instructions, _ := docs.Get("agents")
	s := mcp.NewServer(&mcp.Implementation{Name: "paasout", Version: version.Version}, &mcp.ServerOptions{Instructions: instructions})
	for _, c := range commands.All() {
		if c.CLIOnly {
			continue
		}
		schema, err := c.Schema()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.Name, err)
		}
		s.AddTool(&mcp.Tool{
			Name:        c.Tool(),
			Title:       c.Summary,
			Description: toolDescription(c),
			InputSchema: schema,
			Annotations: annotations(c),
		}, handler(c, approve))
	}
	for _, t := range docs.Topics() {
		topic := t
		s.AddResource(&mcp.Resource{URI: "paasout://docs/" + topic, Name: topic, Title: docs.Title(topic), MIMEType: "text/markdown"},
			func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				text, _ := docs.Get(topic)
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: text}}}, nil
			})
	}
	s.AddResource(&mcp.Resource{URI: "paasout://gotchas", Name: "gotchas", Title: "Every gotcha rule PaaSOut checks", MIMEType: "application/json"},
		func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			data, _ := json.MarshalIndent(gotchas.Catalog(), "", "  ")
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(data)}}}, nil
		})
	s.AddPrompt(&mcp.Prompt{
		Name: "migrate-app", Title: "Move an app off its PaaS onto a server",
		Description: "Walks through analyze, plan, a person's approval, apply and verify.",
		Arguments: []*mcp.PromptArgument{
			{Name: "source", Description: "the app's spec file or repo directory", Required: true},
			{Name: "target", Description: "where it goes, e.g. 'a new server called apps-1', 'next to the apps on apps-1' or 'root@203.0.113.10'"},
		},
	}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		src, target := req.Params.Arguments["source"], req.Params.Arguments["target"]
		if target == "" {
			target = "a new DigitalOcean droplet"
		}
		text := fmt.Sprintf(`Move the app at %s to %s with PaaSOut.
1. Call analyze on it. Summarise the components, the secrets it needs (names only) and every blocker or warning gotcha with its fix.
2. Ask me for the env file path holding the secret values (never ask me to paste values).
3. Call plan with the source, the target and the env file. Show me the actions, the monthly cost of anything new and the capacity line.
4. Ask me to run "paasout approve <plan file>" in my terminal. Don't try to approve it yourself.
5. Call apply with the plan file, then verify, and tell me the preview URL and what to do about DNS.`, src, target)
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}}}, nil
	})
	return s, nil
}

// Serve runs the server over stdio until the client disconnects.
func Serve(ctx context.Context, approve commands.ApproveMode) error {
	s, err := New(approve)
	if err != nil {
		return err
	}
	return s.Run(ctx, &mcp.StdioTransport{})
}

func toolDescription(c *commands.Command) string {
	var b strings.Builder
	b.WriteString(c.Summary + ".")
	if c.Description != "" {
		b.WriteString(" " + c.Description)
	}
	fmt.Fprintf(&b, " Effect: %s.", c.Effect)
	if c.Effect.NeedsApproval() {
		b.WriteString(" Runs only after a person approves the plan with `paasout approve <plan file>` in a terminal; otherwise returns NEEDS_APPROVAL.")
	}
	if len(c.Examples) > 0 {
		b.WriteString(" CLI equivalent: " + c.Examples[0].CLI)
	}
	return b.String()
}

func annotations(c *commands.Command) *mcp.ToolAnnotations {
	t, f := true, false
	a := &mcp.ToolAnnotations{Title: c.Summary}
	switch c.Effect {
	case commands.EffectRead:
		a.ReadOnlyHint, a.IdempotentHint = true, true
		a.OpenWorldHint = &f
	case commands.EffectPlan, commands.EffectLocal:
		a.IdempotentHint = true
		a.DestructiveHint = &f
		a.OpenWorldHint = &f
	case commands.EffectCreate, commands.EffectCostsMoney:
		a.DestructiveHint = &f
		a.OpenWorldHint = &t
		a.IdempotentHint = true // apply is safe to repeat
	case commands.EffectDestructive:
		a.DestructiveHint = &t
		a.OpenWorldHint = &t
	}
	return a
}

func handler(c *commands.Command, approve commands.ApproveMode) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		in := c.NewInput()
		if args := req.Params.Arguments; len(args) > 0 && string(args) != "null" {
			dec := json.NewDecoder(bytes.NewReader(args))
			dec.DisallowUnknownFields()
			if err := dec.Decode(in); err != nil {
				return errorResult(&commands.Error{Code: "BAD_INPUT", Message: "invalid arguments: " + err.Error(), Hint: "call schema with command=" + c.Tool()}), nil
			}
		}
		if err := c.Validate(in, commands.ViaMCP); err != nil {
			return errorResult(commands.AsError(err)), nil
		}
		token := req.Params.GetProgressToken()
		var n atomic.Int64
		env := &commands.Env{
			Via: commands.ViaMCP, Approve: approve, Redactor: &secrets.Redactor{},
			Emit: func(ev commands.Event) {
				if token == nil || req.Session == nil {
					return
				}
				_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Message: ev.Message, Progress: float64(n.Add(1))})
			},
		}
		res, err := c.Run(ctx, env, in)
		if err != nil {
			return errorResult(env.RedactError(err)), nil
		}
		res.SchemaVersion, res.Command = commands.SchemaVersion, c.Name
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: resultText(res)}},
			StructuredContent: res,
		}, nil
	}
}

func resultText(res *commands.Result) string {
	var b strings.Builder
	b.WriteString(res.Summary)
	if len(res.Next) > 0 {
		b.WriteString("\n\nNext:")
		for _, n := range res.Next {
			switch {
			case n.HumanOnly:
				fmt.Fprintf(&b, "\n- %s: ask the person to run `%s`", n.Why, n.CLI)
			case n.Tool != "":
				args, _ := json.Marshal(n.Args)
				fmt.Fprintf(&b, "\n- %s: %s %s", n.Why, n.Tool, args)
			default:
				fmt.Fprintf(&b, "\n- %s: %s", n.Why, n.CLI)
			}
		}
	}
	return b.String()
}

func errorResult(e *commands.Error) *mcp.CallToolResult {
	text := "error " + e.Code + ": " + e.Message
	if e.Hint != "" {
		text += "\nhint: " + e.Hint
	}
	if e.RetryCommand != "" {
		text += "\nthen: " + e.RetryCommand
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}},
		StructuredContent: map[string]any{"schema_version": commands.SchemaVersion, "ok": false, "error": e}}
}
