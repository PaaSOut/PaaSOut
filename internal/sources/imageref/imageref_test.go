package imageref

import "testing"

func TestParse(t *testing.T) {
	cases := map[string][4]string{
		"postgres:16-alpine":                           {"", "postgres", "16-alpine", ""},
		"ghcr.io/acme/web:1.2":                         {"ghcr.io", "acme/web", "1.2", ""},
		"localhost:5000/acme/web":                      {"localhost:5000", "acme/web", "", ""},
		"registry.fly.io/acme-web:deployment-01ABC":    {"registry.fly.io", "acme-web", "deployment-01ABC", ""},
		"acme/web@sha256:abc":                          {"", "acme/web", "", "sha256:abc"},
		"ghcr.io/railwayapp-templates/postgres-ssl:16": {"ghcr.io", "railwayapp-templates/postgres-ssl", "16", ""},
	}
	for in, w := range cases {
		got := Parse(in)
		if got.Registry != w[0] || got.Repository != w[1] || got.Tag != w[2] || got.Digest != w[3] {
			t.Errorf("%s: %+v", in, got)
		}
	}
	if Base("bitnami/postgresql") != "postgresql" || Base("redis") != "redis" {
		t.Error("Base")
	}
}
