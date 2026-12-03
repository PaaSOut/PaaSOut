package cmds

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/ui"
)

type uiIn struct {
	Port   int  `json:"port,omitempty" jsonschema:"port to listen on, on 127.0.0.1 only (default: a random free port)"`
	NoOpen bool `json:"no_open,omitempty" jsonschema:"print the address without opening a browser"`
	Demo   bool `json:"demo,omitempty" jsonschema:"show every screen with made-up example data, labelled DEMO; nothing runs and nothing changes"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "ui", Effect: commands.EffectApprove, CLIOnly: true,
		Summary: "Move an app in your browser: a local page for analyze, plan, your approval, apply, preview and cutover",
		Description: "Serves a page on 127.0.0.1 only, opens your browser at it with a one-time session token, and runs until you stop it (Ctrl-C). " +
			"Every button runs the same commands as the CLI, so nothing in it is new engine logic. Because the person at the browser approves plans there " +
			"(recorded exactly as `paasout approve` records them), it's CLI only, like approve and migrate: an agent can't start it.",
		Examples: []commands.Example{
			{Description: "Open the UI in your browser", CLI: "paasout ui"},
			{Description: "Try every screen with example data (changes nothing)", CLI: "paasout ui --demo"},
		},
		Input: &uiIn{},
		Run:   runUI,
	})
}

func runUI(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
	in := raw.(*uiIn)
	if e.Via != commands.ViaCLI {
		return nil, commands.Errorf("NEEDS_TERMINAL", commands.ExitNeedsApproval, "a person runs `paasout ui` in their own terminal", "the UI includes a person's approval: it runs only from a terminal")
	}
	s, err := ui.New(ui.Options{Port: in.Port, Demo: in.Demo})
	if err != nil {
		return nil, err
	}
	// The address carries the session token, so it goes to the terminal only: never an event.
	fmt.Fprintf(os.Stderr, "PaaSOut UI: %s\n", s.URL())
	if in.Demo {
		fmt.Fprintln(os.Stderr, "Demo mode: example data only; nothing runs and nothing changes.")
	}
	fmt.Fprintln(os.Stderr, "Only this machine can reach it. Press Ctrl-C to stop.")
	if !in.NoOpen {
		if err := openBrowser(s.URL()); err != nil {
			fmt.Fprintf(os.Stderr, "Couldn't open a browser (%v): open the address above.\n", err)
		}
	}
	if err := s.Serve(ctx); err != nil {
		return nil, err
	}
	return &commands.Result{OK: true, Summary: "UI stopped."}, nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
