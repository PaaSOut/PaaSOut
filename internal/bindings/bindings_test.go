package bindings

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
)

// ${<component>.PUBLIC_URL} is where the component answers, as on App Platform: the app's URL
// plus its route path, or its own route domain.
func TestComponentPublicURL(t *testing.T) {
	app := &model.App{Components: []model.Component{
		{Name: "web", Kind: model.KindService, Routes: []model.Route{{Path: "/"}}},
		{Name: "api", Kind: model.KindService, Routes: []model.Route{{Path: "/api/"}}},
		{Name: "docs", Kind: model.KindStaticSite, Routes: []model.Route{{Path: "/", Domain: "docs.example.com"}}},
		{Name: "admin", Kind: model.KindService, Routes: []model.Route{{Path: "/admin", Domain: "ops.example.com"}}},
		{Name: "solo", Kind: model.KindService},
	}}
	ctx := Context{App: app, AppURL: "https://shop.example.com", Hostname: func(c string) string { return "acme-" + c }}
	for name, want := range map[string]string{
		"web.PUBLIC_URL":   "https://shop.example.com",
		"api.PUBLIC_URL":   "https://shop.example.com/api",
		"docs.PUBLIC_URL":  "https://docs.example.com",
		"admin.PUBLIC_URL": "https://ops.example.com/admin",
		"solo.PUBLIC_URL":  "https://shop.example.com",
	} {
		if got, ok := Resolve(ctx, name); !ok || got != want {
			t.Errorf("%s = %q (%v), want %q", name, got, ok, want)
		}
	}
}
