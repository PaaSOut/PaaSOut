package migrate

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/datamove"
	"github.com/hillelcoren/paasout/internal/runtimes"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/state"
)

// CutoverStep is the approval key suffix for a plan's cutover.
const CutoverStep = "cutover"

// DNSRecord is a record to point at the server.
type DNSRecord struct {
	Domain     string   `json:"domain"`
	Type       string   `json:"type"` // A
	Value      string   `json:"value"`
	Current    []string `json:"current,omitempty"`
	PointsHere bool     `json:"points_here"`
}

// CutoverOutcome is what a cutover did and what's left for the person.
type CutoverOutcome struct {
	App       string             `json:"app"`
	Server    string             `json:"server"`
	Data      []*datamove.Result `json:"data,omitempty"`
	Restarted bool               `json:"restarted"`
	DNS       []DNSRecord        `json:"dns,omitempty"`
	Rollback  string             `json:"rollback"`
}

// CutoverKey marks that an app's data was cut over on a server: from then on the server holds
// the live data, so apply never copies over it and cutover refuses to run again by default.
func CutoverKey(server, app string) string { return "cutover:" + server + ":" + app }

// Cutover makes the final data copy of an applied plan (the old app must have stopped writing):
// it stops the app on the server, copies, checks every table matches exactly, starts the app,
// and lists the DNS records to change. repeat allows a second cutover (it overwrites live data).
func Cutover(ctx context.Context, e *commands.Env, p *Plan, repeat bool) (*CutoverOutcome, error) {
	srvState, err := state.FindServer(p.Target.Server)
	if err != nil || srvState == nil {
		return nil, commands.Errorf("NOT_APPLIED", commands.ExitUsage, "run `paasout apply` on the plan first", "server %s isn't in your inventory: the plan hasn't been applied", p.Target.Server)
	}
	// Rebuild the app and bundle from the plan's inputs, on the server as it is now.
	in := p.Inputs
	in.New, in.Server, in.Host = false, srvState.Name, ""
	built, err := BuildPlan(ctx, in, func(s string) { e.Progress("cutover", "%s", s) })
	if err != nil {
		return nil, err
	}
	if len(built.Plan.DataCopies) > 0 && state.Marked(CutoverKey(srvState.Name, built.Plan.App)) && !repeat {
		return nil, commands.Errorf("ALREADY_CUT_OVER", commands.ExitBlocked,
			"the server's database is the live one now; a second cutover would replace it with the old platform's data. Only if that's really what you want: approve again with `paasout approve <plan> --cutover` and run cutover with --repeat",
			"%s was already cut over on %s", built.Plan.App, srvState.Name)
	}
	// The final copy must come from the database the person approved.
	if err := sameCopies(p.DataCopies, built.Plan.DataCopies); err != nil {
		return nil, err
	}
	dataRT, _ := built.Runtime.(runtimes.DataRuntime)
	values := map[string]string{}
	if len(built.Plan.FromSource) > 0 {
		if values, err = readSourceSecrets(ctx, built); err != nil {
			return nil, err
		}
	}
	if in.EnvFile != "" {
		fileValues, err := secrets.ReadEnvFile(in.EnvFile)
		if err != nil {
			return nil, err
		}
		for k, v := range fileValues {
			values[k] = v
		}
	}
	for _, v := range values {
		e.Redactor.Add(v)
	}
	settings := map[string]string{}
	for k, v := range values {
		if IsSetting(k) {
			settings[k] = v // e.g. COOLIFY_API_TOKEN, used to find and restart the app
		}
	}
	srv := connect(srvState.Host)
	tail := &tailWriter{max: 20, emit: func(l string) { e.Output("cutover", l) }}
	dep := &runtimes.Deployment{Server: srv, Bundle: built.Bundle, Address: srvState.Address, Output: tail, AddSecret: e.Redactor.Add,
		Settings: settings, Progress: func(step, msg string) { e.Progress(step, "%s", msg) }}
	out := &CutoverOutcome{App: built.Plan.App, Server: srvState.Name}

	if len(built.Plan.DataCopies) > 0 {
		if dataRT == nil {
			return nil, commands.Errorf("DATA_RUNTIME", commands.ExitUsage, "", "the %s runtime can't find the app's databases for a final copy", built.Plan.Runtime)
		}
		if err := dataRT.FindDatabases(ctx, dep); err != nil {
			return nil, err
		}
		// Stop the app on the server first: its own writes (workers, cron, a boot-time
		// migration) must not land between the restore and the row count.
		if stopper, ok := built.Runtime.(runtimes.AppStopper); ok {
			e.Progress("cutover", "stopping %s on the server for the final copy", out.App)
			if err := stopper.Stop(ctx, dep); err != nil {
				return nil, err
			}
		}
		start := func() error {
			e.Progress("cutover", "starting %s on the copied data", out.App)
			return dataRT.Restart(ctx, dep)
		}
		for _, c := range built.Plan.DataCopies {
			res, err := copyData(ctx, e, srv, built.App, c, values, dep.DBEndpoints)
			if err != nil {
				_ = start()
				return nil, err
			}
			out.Data = append(out.Data, res)
			if !res.OK() {
				_ = start()
				return nil, commands.Errorf("DATA_MISMATCH", commands.ExitBlocked,
					"the old app is probably still writing: stop it (maintenance mode or scale to zero), then run cutover again; DNS hasn't been touched",
					"after the final copy, %s still differs: %s", c.Database, strings.Join(res.Differences, ", "))
			}
		}
		// Every table matches: the server's database is the live one from now on, whether or not
		// the restart below works, so no later apply may copy over it.
		if err := state.Mark(CutoverKey(srvState.Name, built.Plan.App)); err != nil {
			_ = start()
			return nil, err
		}
		if err := start(); err != nil {
			return nil, commands.Errorf("RESTART_FAILED", commands.ExitRemote,
				"the final copy is done and every table matched, so the server's database is the live one now; start the app again with `paasout apply` on the plan (it won't copy data over it), then change DNS",
				"starting %s after the final copy failed: %v", out.App, err)
		}
		out.Restarted = true
	}
	for _, d := range built.Bundle.Manifest.Domains {
		r := DNSRecord{Domain: d, Type: "A", Value: srvState.Address}
		lookup := d
		if strings.HasPrefix(d, "*.") {
			lookup = "paasout-check" + d[1:]
		}
		if ips, err := net.DefaultResolver.LookupHost(ctx, lookup); err == nil {
			r.Current = ips
			for _, ip := range ips {
				r.PointsHere = r.PointsHere || ip == srvState.Address
			}
		}
		out.DNS = append(out.DNS, r)
	}
	out.Rollback = "To roll back: point the DNS records back where they were and take the old app out of maintenance. " +
		"Anything written on the new server after now stays there only: copy it back before rolling back if it matters."
	return out, nil
}

// sameCopies checks the copies a cutover would make are the ones in the approved plan: same
// databases, engines and sources. Otherwise the env file (or the plan) changed after approval.
func sameCopies(approved, now []DataCopy) error {
	key := func(c DataCopy) string { return c.Database + "|" + string(c.Engine) + "|" + c.From }
	want := map[string]bool{}
	for _, c := range approved {
		want[key(c)] = true
	}
	if len(approved) != len(now) {
		return commands.Errorf("CUTOVER_CHANGED", commands.ExitStalePlan, "plan and approve again", "the databases to copy differ from the approved plan")
	}
	for _, c := range now {
		if !want[key(c)] {
			return commands.Errorf("CUTOVER_CHANGED", commands.ExitStalePlan,
				"the env file (or the plan) changed since the plan was approved; plan and approve again",
				"the final copy of %s would come from %s, not the source in the approved plan", c.Database, c.From)
		}
	}
	return nil
}

// Text renders a cutover outcome.
func (o *CutoverOutcome) Text() string {
	var b strings.Builder
	for _, r := range o.Data {
		b.WriteString(r.Text() + "\n")
	}
	if o.Restarted {
		fmt.Fprintf(&b, "Restarted %s on %s.\n", o.App, o.Server)
	}
	if len(o.DNS) == 0 {
		b.WriteString("No custom domains: the app is live at its preview URL.\n")
	}
	for _, r := range o.DNS {
		if r.PointsHere {
			fmt.Fprintf(&b, "DNS %s already points here (%s).\n", r.Domain, r.Value)
		} else {
			fmt.Fprintf(&b, "Now set DNS: %s %s → %s (currently %s).\n", r.Domain, r.Type, r.Value, orDash(r.Current))
		}
	}
	b.WriteString(o.Rollback)
	return b.String()
}

func orDash(list []string) string {
	if len(list) == 0 {
		return "nothing"
	}
	return strings.Join(list, ", ")
}
