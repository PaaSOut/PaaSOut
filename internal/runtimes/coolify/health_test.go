package coolify

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted"
	"github.com/paasout/paasout/internal/runtimes/selfhosted/fake"
)

// Coolify runs its health check inside the container with curl or wget. Nixpacks starts Go and
// Rust apps in a bare ubuntu:noble without either, so a Go buildpack app gets no Coolify check
// (it could never pass); other buildpack apps and images keep it.
func TestHealthCheckBodies(t *testing.T) {
	s := record(t, generate(t, "acme-health.yaml")).Spec
	for name, want := range map[string]bool{"acme-health-api": false, "acme-health-web": true, "acme-health-admin": true} {
		body := appBody(s.Application(name), "", "", gitAccess{Mode: "public"})
		if body["health_check_enabled"] != want || body["health_check_path"] == nil {
			t.Errorf("%s: health_check_enabled %v (want %v), path %v", name, body["health_check_enabled"], want, body["health_check_path"])
		}
	}
	if a := s.Application("acme-health-api"); a.BuildpackHint != "go" || appBody(a, "", "", gitAccess{Mode: "public"})["build_pack"] != "nixpacks" {
		t.Errorf("api: %+v", a)
	}
	// The plan's note about it is the health-checks gotcha now, not a Coolify problem.
	for _, p := range s.Problems {
		if strings.Contains(strings.ToLower(p.Title), "health") {
			t.Errorf("problem %+v", p)
		}
	}
}

func TestCheckCantRun(t *testing.T) {
	for logs, want := range map[string]bool{
		"Healthcheck logs: /bin/sh: 1: curl: not found\n/bin/sh: 1: wget: not found\n | Return code: 1":                                              true,  // dash (Debian, Ubuntu)
		"sh: curl: not found\nsh: wget: not found":                                                                                                   true,  // BusyBox
		"/bin/sh: line 1: curl: command not found\n/bin/sh: line 1: wget: command not found":                                                         true,  // bash
		`OCI runtime exec failed: exec failed: unable to start container process: exec: "/bin/sh": stat /bin/sh: no such file or directory: unknown`: true,  // distroless
		"/bin/sh: 1: curl: not found\nwget: server returned error: HTTP/1.1 500 Internal Server Error":                                               false, // wget ran: the app answered 500
		"Healthcheck logs: curl: (7) Failed to connect to localhost port 8080":                                                                       false,
		"npm ERR! missing script: start": false,
	} {
		if got := checkCantRun(logs); got != want {
			t.Errorf("%q: got %v", logs, got)
		}
	}
}

// When Coolify's check can't run in an image (no curl, no wget), PaaSOut turns it off for that
// application and deploys it again; any other failure still stops the apply.
func TestHealthCheckCantRunAgainstFakeCoolify(t *testing.T) {
	selfhosted.PollInterval = 10 * time.Millisecond
	for _, c := range []struct {
		name, logs  string
		noCheckTool bool
		wantErr     bool
	}{
		{"no curl or wget", "Healthcheck logs: /bin/sh: 1: curl: not found\n/bin/sh: 1: wget: not found\n | Return code: 1\nNew container is unhealthy.", true, false},
		{"broken app", "Healthcheck logs: curl: (7) Failed to connect to localhost port 3000\nNew container is unhealthy.", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fc := &fakeCoolify{t: t, envs: map[string]map[string]string{}, tasks: map[string][]map[string]any{}, deploys: map[string]int{},
				failLogs: map[string]string{"acme-health-web": c.logs}, noCheckTool: c.noCheckTool}
			ts := httptest.NewServer(fc)
			defer ts.Close()
			srv := fake.New()
			srv.Files[TokenPath] = []byte("1|coolifytokenvalue\n")
			srv.Handle = func(script string, out io.Writer) error {
				if strings.Contains(script, "PAASOUT_INSTALLED") {
					fmt.Fprintln(out, "PAASOUT_INSTALLED=1")
				}
				if strings.Contains(script, TokenPath) {
					fmt.Fprintln(out, "PAASOUT_TOKEN=1|coolifytokenvalue")
				}
				return nil
			}
			var log bytes.Buffer
			err := Runtime{}.Deploy(context.Background(), &runtimes.Deployment{Server: srv, Bundle: generate(t, "acme-health.yaml"),
				Settings: map[string]string{"COOLIFY_URL": ts.URL}, Address: "203.0.113.10",
				Progress: func(step, msg string) { fmt.Fprintf(&log, "[%s] %s\n", step, msg) }, Output: &log})
			uuid := map[string]string{}
			for _, a := range fc.apps {
				uuid[a["name"].(string)] = a["uuid"].(string)
			}
			var off, deploys []string
			for _, cl := range fc.snapshot() {
				if cl.Method == "PATCH" && len(cl.Body) == 1 && cl.Body["health_check_enabled"] == false {
					off = append(off, cl.Path)
				}
				if cl.Method == "POST" && cl.Path == "/deploy" {
					deploys = append(deploys, cl.Path)
				}
			}
			if c.wantErr {
				if err == nil || !strings.Contains(err.Error(), "Coolify couldn't deploy acme-health-web") || len(off) != 0 || len(deploys) != 1 {
					t.Errorf("want a failed deploy and no retry: err %v, health off %v, %d deploys\n%s", err, off, len(deploys), log.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("deploy: %v\n%s", err, log.String())
			}
			if strings.Join(off, ",") != "/applications/"+uuid["acme-health-web"] || fc.health[uuid["acme-health-web"]] || !fc.health[uuid["acme-health-admin"]] {
				t.Errorf("health check off for %v, health %v", off, fc.health)
			}
			if len(deploys) != 2 {
				t.Errorf("%d deploys", len(deploys))
			}
			out := log.String()
			if !strings.Contains(out, "acme-health-web: Coolify's health check runs curl or wget inside the container, and its image has neither") ||
				!strings.Contains(out, "deploying acme-health-web again without Coolify's health check") || strings.Contains(out, "secret internals") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}
