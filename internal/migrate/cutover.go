package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/paasout/paasout/internal/commands"
	"github.com/paasout/paasout/internal/datamove"
	"github.com/paasout/paasout/internal/pricing"
	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/secrets"
	"github.com/paasout/paasout/internal/state"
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
	// Previous is the record to restore to roll back (e.g. "CNAME acme-shop.ondigitalocean.app"),
	// read from DNS before it points here; "" when unknown.
	Previous string `json:"previous,omitempty"`
}

// CutoverOutcome is what a cutover did and what's left for the person.
type CutoverOutcome struct {
	App       string             `json:"app"`
	Server    string             `json:"server"`
	Data      []*datamove.Result `json:"data,omitempty"`
	Restarted bool               `json:"restarted"`
	DNS       []DNSRecord        `json:"dns,omitempty"`
	Rollback  string             `json:"rollback"`
	// Savings is the plan's estimate (nil when today's cost is unknown).
	Savings *pricing.Savings `json:"savings,omitempty"`
}

// lookupDNS returns what a domain resolves to now: its CNAME target ("" for none) and addresses.
var lookupDNS = func(ctx context.Context, domain string) (cname string, ips []string, err error) {
	if ips, err = net.DefaultResolver.LookupHost(ctx, domain); err != nil {
		return "", nil, err
	}
	if c, err := net.DefaultResolver.LookupCNAME(ctx, domain); err == nil && !strings.EqualFold(strings.TrimSuffix(c, "."), domain) {
		cname = strings.TrimSuffix(c, ".")
	}
	return cname, ips, nil
}

// CutoverKey marks that an app's data was cut over on a server: from then on the server holds
// the live data, so apply never copies over it and cutover refuses to run again by default.
func CutoverKey(server, app string) string { return "cutover:" + server + ":" + app }

// CutoverBinding is what a cutover approval is for: a digest of everything that decides what the
// cutover does (the plan id, the plan's target and inputs, the inventory server's host and
// address, the data copies' sources, the env file's keys and settings), recomputed at cutover,
// and a summary for the person approving. It holds no secret values.
type CutoverBinding struct {
	Digest  string `json:"digest"`
	Summary string `json:"summary"`
}

type cutoverPrep struct {
	srv     *state.Server
	in      Inputs
	built   *Built
	binding CutoverBinding
}

// prepareCutover rebuilds the plan on the server as it is now and binds what the cutover would
// do. It changes nothing.
func prepareCutover(ctx context.Context, p *Plan, progress func(string)) (*cutoverPrep, error) {
	srvState, err := state.FindServer(p.Target.Server)
	if err != nil || srvState == nil {
		return nil, commands.Errorf("NOT_APPLIED", commands.ExitUsage, "run `paasout apply` on the plan first", "server %s isn't one of your servers yet: the plan hasn't been applied", p.Target.Server)
	}
	// Rebuild the app and bundle from the plan's inputs, on the server as it is now.
	in := p.Inputs
	in.New, in.Server, in.Host = false, srvState.Name, ""
	built, err := BuildPlan(ctx, in, progress)
	if err != nil {
		return nil, err
	}
	// The final copy must come from the database in the plan.
	if err := sameCopies(p.DataCopies, built.Plan.DataCopies); err != nil {
		return nil, err
	}
	values := map[string]string{}
	if in.EnvFile != "" {
		if values, err = secrets.ReadEnvFile(in.EnvFile); err != nil {
			return nil, commands.Errorf("ENV_FILE", commands.ExitUsage, "check the path and KEY=VALUE format", "cannot read the env file: %v", err)
		}
	}
	copies := append([]DataCopy(nil), built.Plan.DataCopies...)
	sort.Slice(copies, func(i, j int) bool { return copies[i].Database < copies[j].Database })
	data, _ := json.Marshal(struct {
		PlanID, PlanServer    string
		Inputs                Inputs
		Server, Host, Address string
		Copies                []DataCopy
		EnvKeys               []string
		Settings              string
	}{p.PlanID, p.Target.Server, p.Inputs, srvState.Name, srvState.Host, srvState.Address, copies, secrets.Keys(values), settingsDigest(values)})
	sum := sha256.Sum256(data)
	var from []string
	for _, c := range copies {
		from = append(from, c.Database+" from "+c.From)
	}
	what := "no data to copy"
	if len(from) > 0 {
		what = "final copy of " + strings.Join(from, ", ")
	}
	return &cutoverPrep{srv: srvState, in: in, built: built, binding: CutoverBinding{Digest: hex.EncodeToString(sum[:]),
		Summary: fmt.Sprintf("Cutover of %s on %s (%s): %s.", built.Plan.App, srvState.Name, srvState.Host, what)}}, nil
}

// BindCutover returns what approving the plan's cutover now would approve.
func BindCutover(ctx context.Context, p *Plan, progress func(string)) (CutoverBinding, error) {
	prep, err := prepareCutover(ctx, p, progress)
	if err != nil {
		return CutoverBinding{}, err
	}
	return prep.binding, nil
}

// Cutover makes the final data copy of an applied plan (the old app must have stopped writing):
// it stops the app on the server, copies, checks every table matches exactly, starts the app,
// and lists the DNS records to change. repeat allows a second cutover (it overwrites live data).
// approve is called with the cutover's binding before anything changes; an error stops it.
func Cutover(ctx context.Context, e *commands.Env, p *Plan, repeat bool, approve func(CutoverBinding) error) (*CutoverOutcome, error) {
	prep, err := prepareCutover(ctx, p, func(s string) { e.Progress("cutover", "%s", s) })
	if err != nil {
		return nil, err
	}
	srvState, in, built := prep.srv, prep.in, prep.built
	if len(built.Plan.DataCopies) > 0 && state.Marked(CutoverKey(srvState.Name, built.Plan.App)) && !repeat {
		return nil, commands.Errorf("ALREADY_CUT_OVER", commands.ExitBlocked,
			"the server's database is the live one now; a second cutover would replace it with the old platform's data. Only if that's really what you want: approve again with `paasout approve <plan> --cutover` and run cutover with --repeat",
			"%s was already cut over on %s", built.Plan.App, srvState.Name)
	}
	if err := approve(prep.binding); err != nil {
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
		start := func() error {
			e.Progress("cutover", "starting %s on the copied data", out.App)
			return dataRT.Restart(ctx, dep)
		}
		if stopper, ok := built.Runtime.(runtimes.AppStopper); ok {
			e.Progress("cutover", "stopping %s and its scheduled jobs on the server for the final copy", out.App)
			if err := stopper.Stop(ctx, dep); err != nil {
				_ = start() // it may have stopped in part, or its scheduled jobs may be paused
				return nil, err
			}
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
		if cname, ips, err := lookupDNS(ctx, lookup); err == nil {
			r.Current = ips
			for _, ip := range ips {
				r.PointsHere = r.PointsHere || ip == srvState.Address
			}
			switch {
			case r.PointsHere:
			case cname != "":
				r.Previous = "CNAME " + cname
			case len(ips) > 0:
				r.Previous = "A " + strings.Join(ips, ", ")
			}
		}
		out.DNS = append(out.DNS, r)
	}
	out.Savings = p.Savings
	out.Rollback = rollback(out)
	return out, nil
}

// rollback says how to go back to the old platform after a cutover.
func rollback(o *CutoverOutcome) string {
	var prev []string
	for _, r := range o.DNS {
		if r.Previous == "" {
			prev = nil // one unknown: don't list a partial set
			break
		}
		prev = append(prev, r.Domain+" "+r.Previous)
	}
	s := "To roll back: "
	if len(o.Data) > 0 {
		// In this order: the copy replaces the old database, so the old app mustn't write before it.
		s += "data written to the server's databases after cutover isn't in the old database, so if it matters, leave the old app in maintenance and copy it back first (`paasout docs cutover` shows how). Then "
	}
	s += "take the old app out of maintenance"
	switch {
	case len(o.DNS) == 0:
	case len(prev) > 0:
		s += " and point DNS back to the old platform (" + strings.Join(prev, "; ") + ")"
	default:
		s += " and point DNS back to the values your DNS had before"
	}
	return s + "."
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
			now := r.Previous
			if now == "" {
				now = orDash(r.Current)
			}
			fmt.Fprintf(&b, "Now set DNS: %s %s → %s (currently %s).\n", r.Domain, r.Type, r.Value, now)
		}
	}
	b.WriteString(o.Rollback)
	if line := o.Savings.Line(o.App); line != "" {
		b.WriteString("\n" + line + ".")
	}
	return b.String()
}

func orDash(list []string) string {
	if len(list) == 0 {
		return "nothing"
	}
	return strings.Join(list, ", ")
}
