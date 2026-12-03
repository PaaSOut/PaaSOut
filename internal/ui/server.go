// Package ui is `paasout ui`: a local browser UI for moving an app, served on 127.0.0.1 only.
// It's a third front end on the command registry, next to the CLI and the MCP server: every
// button runs a registered command's Run through a small JSON API, and progress events stream
// to the page over server-sent events. It adds no engine logic.
//
// The person at the browser is the person at the terminal (the session token comes from the
// URL printed there), so the UI may record approvals, exactly as `paasout approve` does. That
// makes `ui` CLI only, like approve and migrate: an agent can't start it.
package ui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	iofs "io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/secrets"
)

//go:embed static
var static embed.FS

// Options configure the server.
type Options struct {
	Port int  // 0: a random free port
	Demo bool // made-up data for every screen; nothing runs for real
}

// Server is a running UI.
type Server struct {
	opts   Options
	token  string
	origin string // http://127.0.0.1:<port>
	host   string // 127.0.0.1:<port>
	cookie string
	hub    *hub
	// redactor holds every secret the page handed over (tokens, env-file values), so no event,
	// result or error can carry one back.
	redactor *secrets.Redactor
	ln       net.Listener
	srv      *http.Server
	demo     *demo

	mu        sync.Mutex
	plans     map[string]bool // plan files this session wrote, the only ones the page may download
	closeOnce sync.Once
}

// New listens on 127.0.0.1 and prepares the server; Serve runs it.
func New(opts Options) (*Server, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)))
	if err != nil {
		return nil, commands.Errorf("PORT_IN_USE", commands.ExitUsage, "choose another --port, or leave it out for a random free one", "can't listen on 127.0.0.1:%d: %v", opts.Port, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	s := &Server{opts: opts, token: randomToken(), ln: ln, hub: newHub(), redactor: &secrets.Redactor{}, plans: map[string]bool{},
		host: "127.0.0.1:" + strconv.Itoa(port), cookie: "paasout_ui_" + strconv.Itoa(port)}
	s.origin = "http://" + s.host
	if opts.Demo {
		if s.demo, err = newDemo(); err != nil {
			ln.Close()
			return nil, err
		}
	}
	s.srv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return s, nil
}

// URL is the address to open, with the session token.
func (s *Server) URL() string { return s.origin + "/?t=" + s.token }

// Serve runs until ctx ends (Ctrl-C, or the terminal process exiting).
func (s *Server) Serve(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s.hub.close()
		_ = s.srv.Shutdown(sctx)
	}()
	err := s.srv.Serve(s.ln)
	s.Close()
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// Close stops listening and removes the demo's temporary files (Serve calls it on the way out).
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.hub.close()
		_ = s.ln.Close()
		if s.demo != nil {
			s.demo.cleanup()
		}
	})
}

func randomToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Handler is the whole HTTP surface, behind the security checks.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("POST /api/token", s.setToken)
	mux.HandleFunc("POST /api/env-file", s.writeEnvFile)
	mux.HandleFunc("GET /api/plan-file", s.downloadPlan)
	mux.HandleFunc("GET /api/demo/state", s.demoState)
	mux.HandleFunc("GET /demo-frame/{screen}", s.demoFrame)
	mux.HandleFunc("POST /api/run/{command}", s.run)
	sub, _ := iofs.Sub(static, "static")
	files := http.FileServerFS(sub)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(r.URL.Path)
		if strings.HasPrefix(p, "/assets/") {
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(p, "/assets")
			files.ServeHTTP(w, r2)
			return
		}
		// Every other path is a screen of the one page (/plan, /demo/deploy, ...).
		page, _ := static.ReadFile("static/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	return s.guard(mux)
}

// guard enforces, on every request: the Host header (DNS rebinding), the session token (set as
// a cookie from the URL's ?t= once, then stripped from the address bar), and for anything but
// GET a same-origin Origin or Referer and a JSON body (CSRF). No CORS headers are ever sent.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		// Never framed, except by the demo's own phone-width frame (/demo-frame/), same origin.
		frames, xfo := "'none'", "DENY"
		if s.demo != nil {
			frames, xfo = "'self'", "SAMEORIGIN"
		}
		h.Set("X-Frame-Options", xfo)
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors "+frames+"; base-uri 'none'; form-action 'none'")
		if r.Host != s.host {
			http.Error(w, "wrong host: open the address paasout ui printed", http.StatusMisdirectedRequest)
			return
		}
		if t := r.URL.Query().Get("t"); t != "" && r.Method == http.MethodGet {
			if !s.validToken(t) {
				http.Error(w, "this link is from another paasout ui session: use the address it printed last", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: s.cookie, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			q := r.URL.Query()
			q.Del("t")
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.RequestURI(), http.StatusSeeOther)
			return
		}
		c, err := r.Cookie(s.cookie)
		if err != nil || !s.validToken(c.Value) {
			http.Error(w, "not signed in: open the address paasout ui printed in your terminal", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.sameOrigin(r) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validToken(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func (s *Server) sameOrigin(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		return o == s.origin
	}
	ref := r.Header.Get("Referer")
	return ref == s.origin || strings.HasPrefix(ref, s.origin+"/")
}

// blocked are commands the page can't run through the generic route: ui itself, and migrate
// (the page runs its steps one by one; it has the approval step of its own).
var blocked = map[string]bool{"ui": true, "migrate": true}

// run executes one registry command with the page's JSON input and answers with its Result or
// its Error, exactly as the MCP server does. Progress goes to /api/events meanwhile.
func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	c, ok := commands.Get(r.PathValue("command"))
	if !ok || blocked[c.Name] {
		writeError(w, http.StatusNotFound, &commands.Error{Code: "UNKNOWN_COMMAND", Message: "no command " + strconv.Quote(r.PathValue("command"))})
		return
	}
	in := c.NewInput()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, &commands.Error{Code: "BAD_INPUT", Message: err.Error()})
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(in); err != nil {
			writeError(w, http.StatusBadRequest, &commands.Error{Code: "BAD_INPUT", Message: "invalid input: " + err.Error()})
			return
		}
	}
	// The click on the approve step is the person's approval (the page asks them to confirm
	// first). Elsewhere --yes means nothing here: approvals happen only on that step.
	setYes(in, c.Effect == commands.EffectApprove)
	if err := c.Validate(in, commands.ViaUI); err != nil {
		writeError(w, http.StatusBadRequest, commands.AsError(err))
		return
	}
	runID := randomToken()[:12]
	red := &secrets.Redactor{}
	env := &commands.Env{Via: commands.ViaUI, Approve: commands.ApprovePlanFile, Redactor: red,
		Emit: func(ev commands.Event) {
			ev.Message = s.redactor.Redact(red.Redact(ev.Message))
			s.hub.publish(message{Type: "event", Run: runID, Command: c.Name, Event: &ev})
		}}
	s.hub.publish(message{Type: "start", Run: runID, Command: c.Name})
	var res *commands.Result
	if s.demo != nil {
		res, err = s.demo.run(r.Context(), env, c, in)
	} else {
		res, err = c.Run(r.Context(), env, in)
	}
	if err != nil {
		ce := env.RedactError(err)
		ce.Message, ce.Hint, ce.RetryCommand = s.redactor.Redact(ce.Message), s.redactor.Redact(ce.Hint), s.redactor.Redact(ce.RetryCommand)
		s.hub.publish(message{Type: "done", Run: runID, Command: c.Name, Error: ce})
		writeError(w, http.StatusOK, ce)
		return
	}
	res.SchemaVersion, res.Command = commands.SchemaVersion, c.Name
	if c.Name == "plan" {
		if data, ok := res.Data.(map[string]any); ok {
			if f, ok := data["plan_file"].(string); ok {
				s.mu.Lock()
				s.plans[f] = true
				s.mu.Unlock()
			}
		}
	}
	s.hub.publish(message{Type: "done", Run: runID, Command: c.Name, OK: res.OK})
	out, err := json.Marshal(res)
	if err != nil {
		writeError(w, http.StatusInternalServerError, commands.AsError(err))
		return
	}
	// Results carry names, never values; scrub anyway, in case a command echoes an input.
	writeJSONBytes(w, http.StatusOK, []byte(s.redactor.Redact(red.Redact(string(out)))))
}

// setYes sets an input's `yes` field, if it has one.
func setYes(in any, yes bool) {
	v := reflect.ValueOf(in).Elem()
	if v.Kind() != reflect.Struct {
		return
	}
	for _, f := range reflect.VisibleFields(v.Type()) {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == "yes" && f.Type.Kind() == reflect.Bool {
			v.FieldByIndex(f.Index).SetBool(yes)
		}
	}
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	wd, _ := os.Getwd()
	writeJSON(w, http.StatusOK, map[string]any{"demo": s.opts.Demo, "cwd": wd})
}

func (s *Server) downloadPlan(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	s.mu.Lock()
	ok := s.plans[p]
	s.mu.Unlock()
	var data []byte
	var err error
	switch {
	case s.demo != nil:
		data, err = s.demo.planJSON()
	case ok:
		data, err = os.ReadFile(p)
	default:
		http.Error(w, "only plan files this session wrote can be downloaded", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(strings.ReplaceAll(p, "\\", "/"))))
	_, _ = w.Write(data)
}

func (s *Server) demoState(w http.ResponseWriter, r *http.Request) {
	if s.demo == nil {
		http.NotFound(w, r)
		return
	}
	st, err := s.demo.state(r.Context(), r.URL.Query().Get("screen"))
	if err != nil {
		writeError(w, http.StatusOK, commands.AsError(err))
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// demoFrame shows a demo screen in a 390 px wide frame, as on a phone (for screenshots: a
// desktop browser window can't be made that narrow).
func (s *Server) demoFrame(w http.ResponseWriter, r *http.Request) {
	if s.demo == nil {
		http.NotFound(w, r)
		return
	}
	theme := r.URL.Query().Get("theme")
	if theme != "dark" {
		theme = "light"
	}
	bg := map[string]string{"light": "#faf9f5", "dark": "#121310"}[theme]
	src := "/demo/" + url.PathEscape(r.PathValue("screen")) + "?theme=" + theme
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-src 'self'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>paasout ui, 390 px</title><style>html,body{margin:0;background:%s}iframe{display:block;border:0;width:390px;height:844px}</style></head><body><iframe src="%s" title="paasout ui"></iframe></body></html>`, bg, html.EscapeString(src))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSONBytes(w, status, data)
}

func writeJSONBytes(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// writeError answers with the same envelope as `--json` and MCP errors.
func writeError(w http.ResponseWriter, status int, e *commands.Error) {
	writeJSON(w, status, map[string]any{"schema_version": commands.SchemaVersion, "ok": false, "error": e})
}
