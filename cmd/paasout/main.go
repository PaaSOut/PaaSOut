// Command paasout moves apps off a PaaS onto your own server (new or existing), then steps
// away. Run `paasout` for the command list, or `paasout mcp` to serve it to an agent.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/hillelcoren/paasout/internal/cli"
	_ "github.com/hillelcoren/paasout/internal/cmds"
	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/mcpserver"
)

func main() {
	// Ctrl-C, kill (SIGTERM) and a closed terminal (SIGHUP) all end the context, so a command
	// stops the way it does on Ctrl-C and cleans up (ui --demo removes its temporary folder).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "mcp" {
		os.Exit(serveMCP(ctx, args[1:]))
	}
	os.Exit(cli.Run(ctx, args, cli.IO{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, TTY: cli.IsTTY(os.Stdin) && cli.IsTTY(os.Stderr)}))
}

func serveMCP(ctx context.Context, args []string) int {
	mode := commands.ApprovePlanFile
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--approve="):
			mode = commands.ApproveMode(strings.TrimPrefix(a, "--approve="))
			if mode != commands.ApprovePlanFile && mode != commands.ApproveAuto {
				fmt.Fprintln(os.Stderr, "error: paasout mcp --approve must be plan-file (default) or auto")
				return commands.ExitUsage
			}
		case a == "--help" || a == "-h":
			fmt.Println("paasout mcp [--approve=plan-file|auto]: serve every command as an MCP tool over stdio.\n\nAdd to Claude Code:  claude mcp add paasout -- paasout mcp\n\nWith plan-file (default), apply runs only plans a person approved with `paasout approve`.\nWith auto, the agent may apply any plan it made.")
			return 0
		default:
			fmt.Fprintf(os.Stderr, "error: unknown flag %s for paasout mcp\n", a)
			return commands.ExitUsage
		}
	}
	if err := mcpserver.Serve(ctx, mode); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return commands.ExitError
	}
	return 0
}
