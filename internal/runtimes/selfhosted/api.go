package selfhosted

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/paasout/paasout/internal/runtimes"
)

// API calls a platform's HTTP API from the server itself, with curl over ssh: the platform's
// port never has to be reachable from outside, and the token and request bodies travel inside
// the script on ssh's stdin (base64-encoded into temporary files), never on a command line,
// in a process list or in a log. Responses come back the same way.
type API struct {
	Server   runtimes.Server
	Platform string   // "Coolify", for messages
	Base     string   // e.g. http://127.0.0.1:8000/api/v1
	Headers  []string // e.g. "Authorization: Bearer <token>"
	// CookieJar, when set, is a file on the server curl reads and writes cookies with.
	CookieJar string
}

// HTTPError is a non-2xx answer.
type HTTPError struct {
	Platform, Method, Path string
	Status                 int
	Message                string
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("%s API %s %s: HTTP %d", e.Platform, e.Method, e.Path, e.Status)
	if e.Status == 0 {
		msg = fmt.Sprintf("%s API %s %s: unreachable", e.Platform, e.Method, e.Path)
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// IsStatus reports whether err is an HTTPError with one of the statuses.
func IsStatus(err error, statuses ...int) bool {
	he, ok := err.(*HTTPError)
	if !ok {
		return false
	}
	for _, s := range statuses {
		if he.Status == s {
			return true
		}
	}
	return false
}

// Do sends a request (body is JSON-encoded unless nil) and decodes a 2xx answer into out.
func (a *API) Do(ctx context.Context, method, path string, body, out any) error {
	status, resp, err := a.Raw(ctx, method, path, body)
	// Rate limited (Dokploy limits API calls): wait and try again, a few times.
	for wait, tries := RetryWait, 0; err == nil && status == 429 && tries < 6; wait, tries = wait*2, tries+1 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		status, resp, err = a.Raw(ctx, method, path, body)
	}
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return &HTTPError{Platform: a.Platform, Method: method, Path: stripQuery(path), Status: status, Message: errorMessage(resp)}
	}
	if out != nil && len(bytes.TrimSpace(resp)) > 0 {
		if err := json.Unmarshal(resp, out); err != nil {
			return fmt.Errorf("%s API %s %s: unexpected answer: %v", a.Platform, method, stripQuery(path), err)
		}
	}
	return nil
}

// Raw sends a request and returns the status (0 when the API couldn't be reached) and body.
func (a *API) Raw(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, nil, err
		}
	}
	var cfg strings.Builder
	cfg.WriteString("silent\nshow-error\nmax-time = 120\n")
	for _, h := range append([]string{"Accept: application/json", "Content-Type: application/json"}, a.Headers...) {
		fmt.Fprintf(&cfg, "header = %s\n", curlQuote(h))
	}
	if a.CookieJar != "" {
		fmt.Fprintf(&cfg, "cookie = %s\ncookie-jar = %s\n", curlQuote(a.CookieJar), curlQuote(a.CookieJar))
	}
	var s strings.Builder
	s.WriteString("# paasout-api\nset -u\n")
	s.WriteString(`d=$(mktemp -d) || exit 1; trap 'rm -rf "$d"' EXIT` + "\n")
	if a.CookieJar != "" {
		fmt.Fprintf(&s, "(umask 077; mkdir -p \"$(dirname %s)\")\n", shq(a.CookieJar))
	}
	fmt.Fprintf(&s, "printf '%%s' '%s' | base64 -d > \"$d/c\"\n", base64.StdEncoding.EncodeToString([]byte(cfg.String())))
	data := ""
	if payload != nil {
		fmt.Fprintf(&s, "printf '%%s' '%s' | base64 -d > \"$d/b\"\n", base64.StdEncoding.EncodeToString(payload))
		data = ` --data-binary @"$d/b"`
	}
	fmt.Fprintf(&s, "code=$(curl -K \"$d/c\" -o \"$d/o\" -w '%%{http_code}' -X %s%s %s 2>\"$d/e\") || code=000\n", method, data, shq(a.Base+path))
	s.WriteString(`echo "PAASOUT_HTTP=$code"` + "\n")
	s.WriteString(`if [ -f "$d/o" ]; then echo "PAASOUT_BODY=$(base64 < "$d/o" | tr -d '\n')"; fi` + "\n")
	s.WriteString(`echo "PAASOUT_ERR=$(head -c 300 "$d/e" | tr -d '\n')"` + "\n")
	var buf bytes.Buffer
	err := a.Server.Run(ctx, s.String(), &buf)
	// A dropped SSH connection (one of the many short ones while waiting on a deploy) shouldn't end
	// the move: a read is tried again a few times. A write isn't: it may already have happened.
	for wait, tries := RetryWait, 0; err != nil && method == "GET" && transient(err) && tries < 3; wait, tries = wait*2, tries+1 {
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(wait):
		}
		buf.Reset()
		err = a.Server.Run(ctx, s.String(), &buf)
	}
	if err != nil {
		return 0, nil, fmt.Errorf("calling the %s API on the server: %w", a.Platform, err)
	}
	status, resp, curlErr := -1, []byte(nil), ""
	sc := bufio.NewScanner(&buf)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "PAASOUT_HTTP":
			status, _ = strconv.Atoi(strings.TrimSpace(v))
		case "PAASOUT_BODY":
			resp, _ = base64.StdEncoding.DecodeString(strings.TrimSpace(v))
		case "PAASOUT_ERR":
			curlErr = strings.TrimSpace(v)
		}
	}
	if status < 0 {
		return 0, nil, fmt.Errorf("calling the %s API on the server: no answer (is curl installed there?)", a.Platform)
	}
	if status == 0 {
		return 0, nil, &HTTPError{Platform: a.Platform, Method: method, Path: stripQuery(path), Message: "can't reach " + a.Base + " from the server: " + curlErr}
	}
	return status, resp, nil
}

// errorMessage picks a short message out of an error body (never the whole body: some APIs
// echo input back).
func errorMessage(body []byte) string {
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		msg, _ := m["message"].(string)
		if errs, ok := m["errors"].(map[string]any); ok {
			var fields []string
			for k, v := range errs {
				fields = append(fields, fmt.Sprintf("%s: %v", k, v))
			}
			if len(fields) > 0 {
				msg += " (" + strings.Join(fields, "; ") + ")"
			}
		}
		// GitHub lists validation errors as an array of objects; their messages carry the reason.
		if errs, ok := m["errors"].([]any); ok {
			var reasons []string
			for _, e := range errs {
				if o, ok := e.(map[string]any); ok {
					if r, _ := o["message"].(string); r != "" {
						reasons = append(reasons, r)
					}
				}
			}
			if len(reasons) > 0 {
				msg += ": " + strings.Join(reasons, "; ")
			}
		}
		if msg != "" {
			return truncate(msg, 400)
		}
	}
	s := strings.TrimSpace(string(body))
	if strings.HasPrefix(s, "<") {
		return ""
	}
	return truncate(s, 200)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func stripQuery(p string) string {
	p, _, _ = strings.Cut(p, "?")
	return p
}

// curlQuote quotes a curl config value.
func curlQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

// shq quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Shq is shq for the runtimes.
func Shq(s string) string { return shq(s) }

// transient says err is a failed SSH connection rather than a failed command.
func transient(err error) bool {
	var t interface{ Transient() bool }
	return errors.As(err, &t) && t.Transient()
}

// RetryWait is the first pause after a rate-limited call; it doubles each time (tests shorten it).
var RetryWait = 2 * time.Second

// PollInterval is how often Poll checks (tests shorten it).
var PollInterval = 5 * time.Second

// Poll calls check until it reports done, fails, or the timeout passes.
func Poll(ctx context.Context, timeout time.Duration, what string, check func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", timeout, what)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(PollInterval):
		}
	}
}
