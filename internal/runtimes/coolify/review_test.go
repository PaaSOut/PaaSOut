package coolify

import "testing"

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
