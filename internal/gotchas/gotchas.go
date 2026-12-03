// Package gotchas finds what a PaaS was doing silently, which a plain server won't do until
// someone sets it up: platform env vars, release commands, internal hostnames, auto-deploys,
// managed databases on private networks, and so on. Each rule is small, has a stable id and
// is tested with a fixture that triggers it and one that doesn't.
package gotchas

import (
	"sort"

	"github.com/hillelcoren/paasout/internal/model"
)

// Severity of a finding.
type Severity string

const (
	// Info: PaaSOut handles it; shown so nothing is a surprise.
	Info Severity = "info"
	// Warning: works after migration only if someone acts on the fix.
	Warning Severity = "warning"
	// Blocker: the migration can't be applied until it's resolved.
	Blocker Severity = "blocker"
)

func (s Severity) rank() int {
	switch s {
	case Blocker:
		return 0
	case Warning:
		return 1
	}
	return 2
}

// Finding is one gotcha found in an app.
type Finding struct {
	Rule       string   `json:"rule"`
	Severity   Severity `json:"severity"`
	Title      string   `json:"title"`
	Detail     string   `json:"detail"`
	Fix        string   `json:"fix,omitempty"`
	Handled    bool     `json:"handled"` // PaaSOut takes care of it automatically
	Components []string `json:"components,omitempty"`
}

// Input is what rules look at.
type Input struct {
	App *model.App
	// Name is the app's name on the server (--name, or the runtime's form of App.Name); "" means
	// App.Name.
	Name string
	// Runtime is the target runtime ("compose", "coolify", ...), "" when not chosen yet.
	Runtime string
	// RepoDir is a local checkout of the app's code, when available, for code checks.
	RepoDir string
	// Skip names the features the plan leaves out (--skip), e.g. "volumes" or "deploy-on-push".
	Skip []string
}

// Rule is one check.
type Rule struct {
	ID      string                   `json:"id"`
	Title   string                   `json:"title"`
	Sources []string                 `json:"sources,omitempty"` // source kinds it applies to; empty = all
	Check   func(in Input) []Finding `json:"-"`
}

var rules []Rule

func register(r Rule) { rules = append(rules, r) }

// Catalog returns every rule (for docs, `paasout gotchas` and MCP resources).
func Catalog() []Rule {
	out := append([]Rule(nil), rules...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Check runs every rule that applies and returns findings, blockers first.
func Check(in Input) []Finding {
	var out []Finding
	for _, r := range rules {
		if len(r.Sources) > 0 && !contains(r.Sources, in.App.Source.Kind) {
			continue
		}
		for _, f := range r.Check(in) {
			f.Rule = r.ID
			if f.Title == "" {
				f.Title = r.Title
			}
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Severity.rank() != out[j].Severity.rank() {
			return out[i].Severity.rank() < out[j].Severity.rank()
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

// Count tallies findings by severity.
func Count(fs []Finding) map[Severity]int {
	m := map[Severity]int{}
	for _, f := range fs {
		m[f.Severity]++
	}
	return m
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
