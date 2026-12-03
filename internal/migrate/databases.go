package migrate

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/dbenv"
	"github.com/hillelcoren/paasout/internal/gotchas"
	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// prepareDatabases finds databases the app reaches through its own variables, checks --keep
// (marking kept databases), and for --databases move rewires the app to databases recreated on
// the server, except kept ones. It returns the copies apply will make, findings for the plan and
// the kept names.
func prepareDatabases(app *model.App, in Inputs, values map[string]string) ([]DataCopy, []gotchas.Finding, map[string]bool, error) {
	mode := in.Databases
	if mode == "" {
		mode = "attach"
	}
	if mode != "attach" && mode != "move" {
		return nil, nil, nil, commands.Errorf("BAD_FLAG", commands.ExitUsage, "use --databases attach (keep them where they are) or move (copy them onto the server)", "--databases must be attach or move, not %q", mode)
	}
	if d := dbenv.Infer(app, values); d != nil && d.Engine == model.EngineOther && in.DBEngine != "" {
		d.Engine = model.Engine(strings.ToLower(in.DBEngine))
		if d.Engine == "pgsql" || d.Engine == "postgresql" {
			d.Engine = model.EnginePostgres
		}
	}
	keep, err := markKept(app, in.Keep)
	if err != nil {
		return nil, nil, nil, err
	}
	if mode == "attach" {
		return nil, nil, keep, nil
	}
	var findings []gotchas.Finding
	for _, d := range app.Databases {
		if d.Managed && !d.Kept && d.Engine == model.EngineOther && d.Inferred {
			findings = append(findings, gotchas.Finding{Rule: "db-engine-unknown", Severity: gotchas.Blocker, Title: "Can't tell which database engine the app uses",
				Detail: "The app connects through " + strings.Join(keyList(d.EnvKeys), ", ") + ", but nothing says whether it's MySQL or Postgres.",
				Fix:    "Pass --db-engine mysql or --db-engine postgres."})
		}
	}
	dbenv.Move(app)
	var copies []DataCopy
	for _, d := range app.Databases {
		if !d.Moved {
			continue
		}
		if !dbenv.Copyable(d.Engine) {
			findings = append(findings, gotchas.Finding{Rule: "data-not-copied", Severity: gotchas.Info, Handled: true,
				Title:  string(d.Engine) + " starts empty on the server",
				Detail: fmt.Sprintf("%s (%s) is recreated on the server without its data: it usually holds cache or queue entries.", d.Name, d.Engine),
				Fix:    "Let queued jobs drain on the old platform before cutover."})
			continue
		}
		from := "the old database"
		if c, err := dbenv.SourceConn(d.Engine, d.EnvKeys, values); err == nil {
			from = c.Redacted()
		}
		copies = append(copies, DataCopy{Database: d.Name, Engine: d.Engine, From: from, EnvKeys: keyList(d.EnvKeys)})
	}
	return copies, findings, keep, nil
}

// sourceKeyStatus sorts the env keys a data copy needs into those nobody supplies (missing) and
// those only the source can read (fetched at apply).
func sourceKeyStatus(app *model.App, copies []DataCopy, values map[string]string) (missing, fromSource []string) {
	readable := map[string]bool{}
	for _, e := range app.AllEnv() {
		if e.FromSource {
			readable[e.Key] = true
		}
	}
	// Moving rewrote those keys to bindings, so look at the source's own marking.
	for _, k := range app.SourceReadable {
		readable[k] = true
	}
	for _, c := range copies {
		for _, k := range c.EnvKeys {
			if _, ok := values[k]; ok || strings.HasSuffix(k, "_PORT") {
				continue // a port defaults to the engine's
			}
			if readable[k] {
				fromSource = append(fromSource, k)
			} else {
				missing = append(missing, k)
			}
		}
	}
	return missing, fromSource
}

func keyList(m map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range m {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func dataMoveRuntimes() []string {
	var out []string
	for _, r := range runtimes.All() {
		if r.DataMove {
			out = append(out, r.Name)
		}
	}
	return out
}
