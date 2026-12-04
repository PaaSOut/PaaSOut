package cmds

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/migrate"
	"github.com/hillelcoren/paasout/internal/runtimes/compose"
	"github.com/hillelcoren/paasout/internal/state"
)

type migrateIn struct {
	Source string `json:"source" cli:"arg" jsonschema:"the app to move: a spec file, a repo directory or an API reference such as do:<app> or heroku:<app>; see paasout sources"`
	targetFlags
	Out string `json:"out,omitempty" jsonschema:"where to write the plan file (default paasout-plan-<app>.json)"`
	Yes bool   `json:"yes,omitempty" jsonschema:"approve the plan without the prompt (for a person scripting it). Without it migrate asks in a terminal, and anywhere else stops after the plan"`
}

func init() {
	commands.Register(&commands.Command{
		Name: "migrate", Effect: commands.EffectApprove, CLIOnly: true,
		Summary: "Move an app in one guided run: analyze, plan, your approval, apply and verify (cutover stays a separate step)",
		Description: "Runs analyze, plan, approve, apply and verify in turn, with the same flags as plan, and stops at the first thing that needs you: a blocker, a missing secret, or your approval of the plan (a y/N prompt, or --yes). " +
			"It records the same approval as `paasout approve`, so like approve it's CLI only and never an MCP tool: an agent runs analyze, plan and apply, and a person approves. " +
			"Without a terminal (--json, --events, --non-interactive) and without --yes it stops after the plan (NEEDS_APPROVAL). Safe to run again after a failed apply; once the app is deployed on that target it says so instead of applying again (another --server or --host plans for that server). It never runs cutover.",
		Examples: []commands.Example{
			{Description: "Move an app to a new server, asking before anything is created", CLI: "paasout migrate do:acme-shop --new --server apps-1 --env-file shop.env"},
			{Description: "Put another app next to it on the same server", CLI: "paasout migrate ../blog/.do/app.yaml --server apps-1 --env-file blog.env"},
			{Description: "A person scripting it, approving up front", CLI: "paasout migrate .do/app.yaml --host root@203.0.113.10 --env-file shop.env --yes"},
		},
		Input: &migrateIn{},
		Run:   runMigrate,
	})
}

// runMigrate walks a person through the existing commands, each run exactly as registered:
// it adds no engine logic, only the order, the stops and the approval prompt.
func runMigrate(ctx context.Context, e *commands.Env, raw any) (*commands.Result, error) {
	in := raw.(*migrateIn)
	if e.Via != commands.ViaCLI {
		return nil, commands.Errorf("NEEDS_TERMINAL", commands.ExitNeedsApproval, "use analyze, plan and apply; a person approves with `paasout approve`", "migrate includes a person's approval: it runs only in a terminal")
	}

	e.Progress("migrate", "1/4 Analyze")
	analyzed, err := step(ctx, e, "analyze", &analyzeIn{Source: in.Source, Runtime: in.Runtime, EnvFile: in.EnvFile, Repo: in.Repo, CurrentCost: in.CurrentCost, Keep: in.Keep})
	if err != nil {
		return nil, err
	}
	report := analyzed.Data.(*migrate.Report)
	out := in.Out
	if out == "" {
		name := in.Name
		if name == "" {
			name = report.App
		}
		out = "paasout-plan-" + compose.Slug(name) + ".json"
	}
	if p := deployedPlan(out, in.Source, in.targetFlags); p != nil {
		return alreadyDeployed(p, out), nil
	}
	show(e, "analyze", analyzed.Summary)
	if err := readyToMove(report.Gotchas, report.MissingSecrets, in.EnvFile); err != nil {
		return nil, err
	}

	e.Progress("migrate", "2/4 Plan")
	planned, err := step(ctx, e, "plan", &planIn{Source: in.Source, targetFlags: in.targetFlags, Out: out})
	if err != nil {
		return nil, err
	}
	p, err := migrate.ReadPlan(out)
	if err != nil {
		return nil, err
	}
	show(e, "plan", planned.Summary)
	if err := readyToMove(p.Gotchas, p.MissingSecrets, in.EnvFile); err != nil {
		return nil, err
	}

	e.Progress("migrate", "3/4 Approve")
	if err := approveForMigrate(e, p, out, in.Yes); err != nil {
		return nil, err
	}

	e.Progress("migrate", "4/4 Apply and verify")
	// apply checks the approval just recorded; a failed apply keeps it, so running migrate
	// again retries without asking.
	applied, err := step(ctx, e, "apply", &applyIn{Plan: out})
	if err != nil {
		return nil, err
	}
	show(e, "apply", applied.Summary)
	o := applied.Data.(*migrate.Outcome)
	text := fmt.Sprintf("%s is deployed on %s (%s). The old app is untouched.", o.App, o.Server, o.Address)
	if o.PreviewURL != "" {
		text += "\nPreview: " + o.PreviewURL
	}
	data := map[string]any{"report": report, "plan_file": out, "plan": p, "apply": o}
	verified, verr := step(ctx, e, "verify", &verifyIn{App: o.App, Server: o.Server})
	switch {
	case verr != nil:
		text += "\nVerify couldn't check it yet: " + e.RedactError(verr).Message
	default:
		show(e, "verify", verified.Summary)
		data["verify"] = verified.Data
		if !verified.OK {
			text += "\nNot every check passed yet (a new certificate can take a minute or two): run verify again."
		}
	}
	text += "\nNext: try the app on the preview URL. When it looks right, stop the old app's writes, then approve and run the cutover (the commands are below). migrate never cuts over for you."
	return &commands.Result{OK: true, Summary: text, Data: data, Next: afterApply(o.App, o.Server, out)}, nil
}

// step runs another command exactly as it's registered.
func step(ctx context.Context, e *commands.Env, name string, in any) (*commands.Result, error) {
	c, ok := commands.Get(name)
	if !ok {
		return nil, fmt.Errorf("no command %q", name)
	}
	return c.Run(ctx, e, in)
}

// show prints a step's text as output lines (redacted like all output).
func show(e *commands.Env, stepName, text string) {
	for _, line := range strings.Split(text, "\n") {
		e.Output(stepName, line)
	}
}

// readyToMove stops the migration at a blocker or a missing secret value, saying which and how
// to fix it.
func readyToMove(found []gotchas.Finding, missing []string, envFile string) error {
	var blockers []string
	for _, g := range found {
		if g.Severity != gotchas.Blocker {
			continue
		}
		what := g.Detail
		if g.Title != "" {
			what = g.Title + ": " + g.Detail
		}
		if g.Fix != "" {
			what += " Fix: " + g.Fix
		}
		blockers = append(blockers, what)
	}
	if len(blockers) > 0 {
		return &commands.Error{Code: "BLOCKED", Exit: commands.ExitBlocked,
			Message: fmt.Sprintf("%s to fix before anything moves: %s", countOf(len(blockers), "blocker"), strings.Join(blockers, "; ")),
			Hint:    "fix each one as it says, then run paasout migrate again; nothing has changed anywhere"}
	}
	if len(missing) > 0 {
		hint := fmt.Sprintf("add %s to %s, one KEY=VALUE per line (values are never shown), then run paasout migrate again", strings.Join(missing, ", "), envFile)
		if envFile == "" {
			hint = "put them in an env file, one KEY=VALUE per line (`paasout export <source>` writes secrets.env.example with every key), then run paasout migrate again with --env-file <file>"
		}
		return &commands.Error{Code: "MISSING_SECRETS", Exit: commands.ExitBlocked,
			Message: fmt.Sprintf("%s missing: %s", countOf(len(missing), "secret value"), strings.Join(missing, ", ")), Hint: hint}
	}
	return nil
}

// approveForMigrate records a person's approval of exactly this plan, the one `paasout approve`
// records. It asks only in a terminal; anywhere else it stops unless the person passed --yes.
func approveForMigrate(e *commands.Env, p *migrate.Plan, planFile string, yes bool) error {
	approveCmd, applyCmd := "paasout approve "+quote(planFile), "paasout apply "+quote(planFile)
	switch {
	case state.Approved(p.PlanID):
		e.Progress("approve", "plan %s is already approved", p.PlanID)
		return nil
	case e.Approve == commands.ApproveAuto:
		e.Progress("approve", "--approve=auto: no approval step")
		return nil
	case yes:
	case e.Interactive && e.Confirm != nil && e.Approve == commands.ApproveTerminal:
		if !e.Confirm(fmt.Sprintf("Approve plan %s and apply it now?", p.PlanID)) {
			return &commands.Error{Code: "DECLINED", Exit: commands.ExitNeedsApproval, Message: "not approved: nothing was applied",
				Hint: "the plan stays in " + planFile + ": approve it later with `" + approveCmd + "`, then `" + applyCmd + "`, or run paasout migrate again"}
		}
	default:
		return &commands.Error{Code: "NEEDS_APPROVAL", Exit: commands.ExitNeedsApproval,
			Message:      fmt.Sprintf("plan %s is in %s and needs a person's approval before anything changes", p.PlanID, planFile),
			Hint:         "a person runs `" + approveCmd + "` in a terminal (it shows the plan first), then `" + applyCmd + "`; or run paasout migrate in a terminal, or with --yes",
			RetryCommand: applyCmd}
	}
	if err := state.Approve(p.PlanID, os.Getenv("USER")); err != nil {
		return err
	}
	e.Progress("approve", "approved %s", p.PlanID)
	return nil
}

// deployedPlan returns the plan in path when it was made for this source, for the target the
// flags ask for, and its app is deployed on that server (apply succeeded), so migrate doesn't
// apply it again. Another --server or --host is another target: migrate plans for it.
func deployedPlan(path, source string, target targetFlags) *migrate.Plan {
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	p, err := migrate.ReadPlan(path)
	if err != nil || p.Inputs.Source != absRef(source) || p.Target.Server == "" {
		return nil
	}
	if target.Server != "" && target.Server != p.Target.Server {
		return nil
	}
	if target.Host != "" && target.Host != p.Target.Host && target.Host != p.Inputs.Host {
		return nil
	}
	s, _ := state.FindServer(p.Target.Server)
	if s == nil || !slices.Contains(s.Apps, p.App) {
		return nil
	}
	return p
}

func alreadyDeployed(p *migrate.Plan, planFile string) *commands.Result {
	text := fmt.Sprintf("%s is already deployed on %s (plan %s in %s), so migrate changed nothing.", p.App, p.Target.Server, p.PlanID, planFile) +
		"\nCheck it on the preview URL with verify. When it looks right, stop the old app's writes, then approve and run the cutover."
	next := append(afterApply(p.App, p.Target.Server, planFile),
		commands.Next{Why: "Or deploy it again (needs a new approval; refuses if anything changed)", CLI: "paasout apply " + quote(planFile), Tool: "apply", Args: map[string]any{"plan": planFile}})
	return &commands.Result{OK: true, Summary: text, Data: map[string]any{"plan_file": planFile, "plan": p, "deployed": true}, Next: next}
}

// afterApply is what follows a deploy: verify, then the cutover a person approves.
func afterApply(app, server, planFile string) []commands.Next {
	return []commands.Next{
		{Why: "Check the app answers on the server, and whether DNS points there yet", CLI: "paasout verify " + app + " --server " + server, Tool: "verify", Args: map[string]any{"app": app, "server": server}},
		{Why: "When the preview looks right and the old app has stopped writing, approve the cutover", CLI: "paasout approve " + quote(planFile) + " --cutover", HumanOnly: true},
		{Why: "Then cut over: final data copy, and the DNS records to change", CLI: "paasout cutover " + quote(planFile), Tool: "cutover", Args: map[string]any{"plan": planFile}},
	}
}
