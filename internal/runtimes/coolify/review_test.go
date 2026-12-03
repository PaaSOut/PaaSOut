package coolify

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
	"github.com/hillelcoren/paasout/internal/runtimes/selfhosted"
)

func TestAccessMatches(t *testing.T) {
	if accessMatches(coolifyApp{GitRepository: "https://github.com/acme/app"}, gitAccess{Mode: "deploy-key"}) {
		t.Error("public clone → deploy key must recreate")
	}
	if !accessMatches(coolifyApp{GitRepository: "git@github.com:acme/app.git"}, gitAccess{Mode: "deploy-key"}) ||
		!accessMatches(coolifyApp{GitRepository: "https://github.com/acme/app"}, gitAccess{Mode: "public"}) ||
		!accessMatches(coolifyApp{}, gitAccess{Mode: "deploy-key"}) {
		t.Error("same access must update in place")
	}
}

// Finding: deploy hook commands bypassed safeCommand, so Coolify rejected (422) the
// post_deployment_command of any job with ; $ | or a single quote.
func TestHookCommandsPassCoolifyValidation(t *testing.T) {
	a := &selfhosted.Application{Name: "web"}
	for _, hooks := range [][]string{
		{"php artisan migrate --force; php artisan cache:clear"},
		{"echo $HOME | tee /tmp/x"},
		{"sh -c 'echo it'\"'\"'s'"},
		{"php artisan migrate --force", "echo $HOME; date"},
		{"npm run migrate", "echo 'done'"},
	} {
		s := &selfhosted.Spec{}
		for i, h := range hooks {
			trig := model.TriggerPreDeploy
			if i > 0 {
				trig = model.TriggerPostDeploy
			}
			s.Hooks = append(s.Hooks, selfhosted.Hook{RunsIn: "web", Trigger: trig, Command: h})
		}
		if got := hookCommand(s, a); !shellSafe.MatchString(got) {
			t.Errorf("%q: Coolify rejects %q", hooks, got)
		}
	}
	s := &selfhosted.Spec{Hooks: []selfhosted.Hook{{RunsIn: "web", Trigger: model.TriggerPreDeploy, Command: "php artisan migrate --force"}}}
	if got := hookCommand(s, a); got != "php artisan migrate --force" {
		t.Errorf("a plain command is passed as is: %q", got)
	}
}
