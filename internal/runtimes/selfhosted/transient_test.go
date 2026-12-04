package selfhosted

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/paasout/paasout/internal/runtimes"
	"github.com/paasout/paasout/internal/runtimes/selfhosted/fake"
)

// droppedConn is what the ssh runner returns when the connection itself fails (ssh exits 255).
type droppedConn struct{}

func (droppedConn) Error() string   { return "ssh root@203.0.113.7: exit status 255" }
func (droppedConn) Transient() bool { return true }

// flaky drops the first n connections, then behaves.
type flaky struct {
	runtimes.Server
	drops int
	calls int
}

func (f *flaky) Run(ctx context.Context, script string, out io.Writer) error {
	f.calls++
	if f.drops > 0 {
		f.drops--
		return droppedConn{}
	}
	return f.Server.Run(ctx, script, out)
}

// A read-only call survives a dropped SSH connection (golden test, Coolify on DigitalOcean: one
// "ssh ... exit status 255" while polling the deployment ended the whole move).
func TestReadSurvivesDroppedConnection(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"status":"running"}`)) }))
	defer ts.Close()
	old := RetryWait
	RetryWait = time.Millisecond
	defer func() { RetryWait = old }()
	srv := &flaky{Server: fake.New(), drops: 2}
	a := &API{Server: srv, Platform: "X", Base: ts.URL}
	var out struct{ Status string }
	if err := a.Do(context.Background(), "GET", "/deployments/1", nil, &out); err != nil || out.Status != "running" {
		t.Fatalf("err=%v out=%+v", err, out)
	}
}

// A write is never repeated: the request may have reached the server before the connection dropped.
func TestWriteNotRepeatedAfterDroppedConnection(t *testing.T) {
	posts := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts++ }))
	defer ts.Close()
	srv := &flaky{Server: fake.New(), drops: 1}
	a := &API{Server: srv, Platform: "X", Base: ts.URL}
	err := a.Do(context.Background(), "POST", "/applications", map[string]any{"name": "web"}, nil)
	var tr interface{ Transient() bool }
	if err == nil || !errors.As(err, &tr) || srv.calls != 1 || posts != 0 {
		t.Fatalf("err=%v calls=%d posts=%d", err, srv.calls, posts)
	}
}
