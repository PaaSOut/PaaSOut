package tomlx

import (
	"reflect"
	"testing"
)

func TestDecode(t *testing.T) {
	src := `# a comment
app = "acme-web" # trailing
primary_region = 'iad'
kill_timeout = 1_0
ratio = 0.5
on = true
when = 1979-05-27T07:32:00Z
day = 1979-05-27

[build]
  dockerfile = "Dockerfile"
  [build.args]
    NODE_ENV = "production"

[env]
  QUOTED = "a \"b\" \\ c\tx"
  "dotted.key" = "v"
  site.name = "acme"

[processes]
  web = "bin/rails server"

[[services]]
  internal_port = 8080
  ports = [
    { port = 80, handlers = ["http"] },
    { port = 443, handlers = ["tls", "http"] }, # trailing comma next
  ]

[[services]]
  internal_port = 9000

[[services.tcp_checks]]
  interval = "15s"

multi = """
line one
line two\
   joined"""
raw = '''C:\path'''
`
	m, err := Decode([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if m["app"] != "acme-web" || m["primary_region"] != "iad" || m["kill_timeout"] != int64(10) || m["ratio"] != 0.5 || m["on"] != true {
		t.Errorf("scalars: %v", m)
	}
	if m["when"] != "1979-05-27T07:32:00Z" || m["day"] != "1979-05-27" {
		t.Errorf("dates: %v %v", m["when"], m["day"])
	}
	env := m["env"].(map[string]any)
	if env["QUOTED"] != "a \"b\" \\ c\tx" || env["dotted.key"] != "v" || env["site"].(map[string]any)["name"] != "acme" {
		t.Errorf("env: %v", env)
	}
	if m["build"].(map[string]any)["args"].(map[string]any)["NODE_ENV"] != "production" {
		t.Errorf("build: %v", m["build"])
	}
	svcs := m["services"].([]any)
	if len(svcs) != 2 {
		t.Fatalf("services: %v", svcs)
	}
	ports := svcs[0].(map[string]any)["ports"].([]any)
	if len(ports) != 2 || !reflect.DeepEqual(ports[1].(map[string]any)["handlers"], []any{"tls", "http"}) {
		t.Errorf("ports: %v", ports)
	}
	last := svcs[1].(map[string]any)
	if last["tcp_checks"].([]any)[0].(map[string]any)["interval"] != "15s" {
		t.Errorf("nested array of tables: %v", last)
	}
	chk := last["tcp_checks"].([]any)[0].(map[string]any)
	if chk["multi"] != "line one\nline twojoined" || chk["raw"] != `C:\path` {
		t.Errorf("strings: %q %q", chk["multi"], chk["raw"])
	}
}

func TestUnmarshal(t *testing.T) {
	var v struct {
		App string `json:"app"`
		VM  []struct {
			Memory any `json:"memory"`
			CPUs   int `json:"cpus"`
		} `json:"vm"`
	}
	if err := Unmarshal([]byte("app = \"x\"\n[[vm]]\nmemory = \"1gb\"\ncpus = 2\n"), &v); err != nil {
		t.Fatal(err)
	}
	if v.App != "x" || len(v.VM) != 1 || v.VM[0].CPUs != 2 || v.VM[0].Memory != "1gb" {
		t.Errorf("%+v", v)
	}
}

func TestErrors(t *testing.T) {
	for _, bad := range []string{"a = ", "a = \"x", "[a\nb=1", "a = 1\na = 2", "a = [1, 2", "= 1", "a = 1 b"} {
		if _, err := Decode([]byte(bad)); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}
