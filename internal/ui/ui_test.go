package ui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/hillelcoren/paasout/internal/cmds"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/providers/hetzner"
	"github.com/hillelcoren/paasout/internal/state"
	"github.com/hillelcoren/paasout/internal/ui"
)

const fixture = "../../testdata/digitalocean/node-buildpack.yaml"

func newServer(t *testing.T, demo bool) *ui.Server {
	t.Helper()
	// The demo sets these for its stand-in API; t.Setenv puts them back afterwards.
	t.Setenv("PAASOUT_HOME", t.TempDir())
	t.Setenv("DIGITALOCEAN_TOKEN", "")
	t.Setenv("HCLOUD_TOKEN", "")
	t.Setenv("HEROKU_API_KEY", "")
	s, err := ui.New(ui.Options{Demo: demo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// do sends one request the way the page does: right Host, the session cookie, same Origin.
func do(t *testing.T, s *ui.Server, method, path, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = s.Host()
	req.AddCookie(&http.Cookie{Name: s.Cookie(), Value: s.Token()})
	if method == http.MethodPost {
		req.Header.Set("Origin", "http://"+s.Host())
		req.Header.Set("Content-Type", "application/json")
	}
	if edit != nil {
		edit(req)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestHostHeaderMustBeTheServer(t *testing.T) {
	s := newServer(t, false)
	for _, host := range []string{"evil.example", "localhost:" + strings.Split(s.Host(), ":")[1], "127.0.0.1"} {
		rec := do(t, s, "GET", "/api/info", "", func(r *http.Request) { r.Host = host })
		if rec.Code != http.StatusMisdirectedRequest {
			t.Errorf("Host %s: %d", host, rec.Code)
		}
	}
	if rec := do(t, s, "GET", "/api/info", "", nil); rec.Code != 200 {
		t.Errorf("right host: %d", rec.Code)
	}
}

func TestSessionToken(t *testing.T) {
	s := newServer(t, false)
	noCookie := func(r *http.Request) { r.Header.Del("Cookie") }
	if rec := do(t, s, "GET", "/api/info", "", noCookie); rec.Code != http.StatusForbidden {
		t.Errorf("no cookie: %d", rec.Code)
	}
	if rec := do(t, s, "GET", "/", "", func(r *http.Request) { r.Header.Set("Cookie", s.Cookie()+"=wrong") }); rec.Code != http.StatusForbidden {
		t.Errorf("wrong cookie: %d", rec.Code)
	}
	if rec := do(t, s, "GET", "/?t=wrong", "", noCookie); rec.Code != http.StatusForbidden {
		t.Errorf("wrong token: %d", rec.Code)
	}
	// The printed URL's token becomes a cookie, and leaves the address bar.
	rec := do(t, s, "GET", "/plan?t="+s.Token(), "", noCookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/plan" {
		t.Fatalf("token exchange: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := rec.Result().Cookies()
	if len(c) != 1 || c[0].Value != s.Token() || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie %+v", c)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS header sent")
	}
}

func TestPostsMustBeSameOriginJSON(t *testing.T) {
	s := newServer(t, false)
	cases := map[string]func(*http.Request){
		"other origin":         func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
		"no origin or referer": func(r *http.Request) { r.Header.Del("Origin") },
		"other referer":        func(r *http.Request) { r.Header.Del("Origin"); r.Header.Set("Referer", "http://evil.example/") },
		"form post":            func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") },
	}
	for name, edit := range cases {
		if rec := do(t, s, "POST", "/api/run/version", "{}", edit); rec.Code < 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := do(t, s, "POST", "/api/run/version", "{}", func(r *http.Request) { r.Header.Del("Origin"); r.Header.Set("Referer", "http://"+s.Host()+"/plan") }); rec.Code != 200 {
		t.Errorf("same-origin referer: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, "POST", "/api/run/version", "{}", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("good request: %d %s", rec.Code, rec.Body)
	}
}

func TestOnlyRegisteredCommandsAndNotMigrateOrUI(t *testing.T) {
	s := newServer(t, false)
	for _, c := range []string{"ui", "migrate", "nope"} {
		if rec := do(t, s, "POST", "/api/run/"+c, "{}", nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", c, rec.Code)
		}
	}
	rec := do(t, s, "POST", "/api/run/analyze", `{"source":"x","bogus":1}`, nil)
	if !strings.Contains(rec.Body.String(), "BAD_INPUT") {
		t.Errorf("unknown field: %s", rec.Body)
	}
	rec = do(t, s, "POST", "/api/run/analyze", `{}`, nil)
	if !strings.Contains(rec.Body.String(), "MISSING_INPUT") || !strings.Contains(rec.Body.String(), "source") {
		t.Errorf("missing input: %s", rec.Body)
	}
}

// The click on Approve records exactly what `paasout approve` records, bound to the plan id,
// even if the page didn't say yes; and the page's yes means nothing to apply.
func TestApproveRecordsThePlansApproval(t *testing.T) {
	s := newServer(t, true)
	p := s.DemoPlan(context.Background())
	if state.Approved(p.PlanID) {
		t.Fatal("approved before the click")
	}
	rec := do(t, s, "POST", "/api/run/approve", `{"plan":"paasout-plan-acme-shop.json","yes":false}`, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), p.PlanID) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !state.Approved(p.PlanID) {
		t.Error("no approval recorded")
	}
}

func TestDemoPlanIsReal(t *testing.T) {
	s := newServer(t, true)
	p := s.DemoPlan(context.Background())
	if p.Target.Provider != "hetzner" || p.Target.Size != "cpx22" || p.Target.MonthlyUSD != 20.09 {
		t.Fatalf("target %+v", p.Target)
	}
	if p.Savings == nil || p.Savings.Current.MonthlyUSD != ui.DemoBill || math.Round(p.Savings.AnnualUSD) != 181 {
		t.Fatalf("savings %+v", p.Savings)
	}
	if len(p.DataCopies) != 1 || p.DataCopies[0].Database != "db" || strings.Contains(p.DataCopies[0].From, "demo-pw") {
		t.Errorf("copies %+v", p.DataCopies)
	}
	if strings.Contains(string(s.DemoPlanJSON()), s.DemoDir()) {
		t.Error("the plan the page sees holds the demo's temporary paths")
	}
	for _, screen := range ui.DemoScreens {
		if _, err := s.DemoState(context.Background(), screen); err != nil {
			t.Errorf("%s: %v", screen, err)
		}
	}
	// Existing servers can't be inspected in the demo: it says so instead of reaching one.
	rec := do(t, s, "POST", "/api/run/plan", `{"source":"x","host":"root@203.0.113.9"}`, nil)
	if !strings.Contains(rec.Body.String(), "DEMO_ONLY") {
		t.Errorf("%s", rec.Body)
	}
}

func TestEventsStream(t *testing.T) {
	s := newServer(t, true)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/events?replay=0", nil)
	req.Host = s.Host()
	req.AddCookie(&http.Cookie{Name: s.Cookie(), Value: s.Token()})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 200)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	<-lines // ": connected"
	go do(t, s, "POST", "/api/run/plan", `{"source":"x","new":true,"provider":"hetzner","databases":"move","env_file":"x"}`, nil)
	var got []string
	deadline := time.After(20 * time.Second)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("stream ended: %v", got)
			}
			if strings.HasPrefix(l, "data: ") {
				got = append(got, l)
				if strings.Contains(l, `"type":"done"`) {
					all := strings.Join(got, "\n")
					if !strings.Contains(all, `"type":"start"`) || !strings.Contains(all, `"type":"event"`) || !strings.Contains(all, "server sizes") {
						t.Errorf("events: %s", all)
					}
					return
				}
			}
		case <-deadline:
			t.Fatalf("no done event: %v", got)
		}
	}
}

// Secret values come in through the env-file form and the token field only, and never go back
// out: not in the response, an event, a result or an error.
func TestSecretsNeverLeave(t *testing.T) {
	s := newServer(t, false)
	dir := t.TempDir()
	envPath := filepath.Join(dir, "notes.env")
	const value, token = "s3cr3t-mystery-value", "tok-heroku-secret-42"
	body, _ := json.Marshal(map[string]any{"path": envPath, "values": map[string]string{"MYSTERY": value}})
	rec := do(t, s, "POST", "/api/env-file", string(body), nil)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), value) || !strings.Contains(rec.Body.String(), "MYSTERY") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if st, err := os.Stat(envPath); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("env file: %v %v", st, err)
	}
	if data, _ := os.ReadFile(envPath); !strings.Contains(string(data), value) {
		t.Error("value not written")
	}
	// It never overwrites a file.
	if rec := do(t, s, "POST", "/api/env-file", string(body), nil); !strings.Contains(rec.Body.String(), "ENV_FILE") || strings.Contains(rec.Body.String(), value) {
		t.Errorf("overwrite: %s", rec.Body)
	}
	// Tokens: only a source's or provider's own variable, set for this process.
	if rec := do(t, s, "POST", "/api/token", `{"env":"PATH","value":"x"}`, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("any variable: %d", rec.Code)
	}
	rec = do(t, s, "POST", "/api/token", `{"env":"HEROKU_API_KEY","value":"`+token+`"}`, nil)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), token) || os.Getenv("HEROKU_API_KEY") != token {
		t.Fatalf("token: %d %s", rec.Code, rec.Body)
	}

	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/events?replay=0", nil)
	req.Host = s.Host()
	req.AddCookie(&http.Cookie{Name: s.Cookie(), Value: s.Token()})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	stream := make(chan string)
	go func() { data, _ := io.ReadAll(resp.Body); stream <- string(data) }()

	var out strings.Builder
	in, _ := json.Marshal(map[string]any{"source": fixture, "env_file": envPath})
	out.WriteString(do(t, s, "POST", "/api/run/analyze", string(in), nil).Body.String())
	if !strings.Contains(out.String(), `"ok":true`) || strings.Contains(out.String(), `"missing_secrets"`) {
		t.Errorf("analyze with the new env file: %s", out.String())
	}
	// An error that would echo the token back is scrubbed.
	in, _ = json.Marshal(map[string]any{"source": "/nowhere/" + token + "/app.yaml"})
	errBody := do(t, s, "POST", "/api/run/analyze", string(in), nil).Body.String()
	if !strings.Contains(errBody, "[redacted]") {
		t.Errorf("error not redacted: %s", errBody)
	}
	out.WriteString(errBody)

	// A provider token, from the Target step's field: set for this process, and scrubbed from a
	// provider error that echoes it (as a refusing API might).
	const hcloud = "hcloud-tok-secret-77"
	rec = do(t, s, "POST", "/api/token", `{"env":"HCLOUD_TOKEN","value":"`+hcloud+`"}`, nil)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), hcloud) || !strings.Contains(rec.Body.String(), `"set":true`) || os.Getenv("HCLOUD_TOKEN") != hcloud {
		t.Fatalf("provider token: %d %s", rec.Code, rec.Body)
	}
	out.WriteString(rec.Body.String())
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "unauthorized", "message": "bad token " + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")}})
	}))
	defer refuse.Close()
	providers.Register(hetzner.Provider{BaseURL: refuse.URL})
	defer providers.Register(hetzner.Provider{})
	sizesBody := do(t, s, "POST", "/api/run/targets_sizes", `{"provider":"hetzner","region":"fsn1","memory_mb":2048}`, nil).Body.String()
	if !strings.Contains(sizesBody, "refused the token") || !strings.Contains(sizesBody, "[redacted]") {
		t.Errorf("provider error: %s", sizesBody)
	}
	out.WriteString(sizesBody)

	s.Close()
	resp.Body.Close()
	out.WriteString(<-stream)
	for _, secret := range []string{value, token, hcloud} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("%q reached the page", secret)
		}
	}
}
