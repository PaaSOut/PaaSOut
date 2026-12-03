package migrate

import (
	"sort"
	"strings"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Features PaaSOut adds on the server that a person may opt out of with --skip NAME. Each
// feature registers its name and a one-line description here (in an init or a var block).
var Features = map[string]string{}

func init() {
	Features[runtimes.FeatureDeployOnPush] = "redeploy when the app's branch changes (checked every minute)"
}

// SkipNames tidies --skip values (comma lists split, blanks and duplicates dropped, sorted) and
// refuses unknown names.
func SkipNames(names []string) ([]string, error) {
	out := KeepNames(names)
	for _, n := range out {
		if _, ok := Features[n]; !ok {
			return nil, commands.Errorf("BAD_FLAG", commands.ExitUsage, "--skip takes: "+strings.Join(FeatureNames(), ", "), "--skip %s: PaaSOut has no feature called %q", n, n)
		}
	}
	return out, nil
}

// FeatureNames lists the features --skip accepts, sorted.
func FeatureNames() []string {
	var out []string
	for n := range Features {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Skipped reports whether the plan opts out of a feature.
func (in Inputs) Skipped(feature string) bool {
	for _, n := range in.Skip {
		if n == feature {
			return true
		}
	}
	return false
}
