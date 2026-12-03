// Package fake is a stand-in server for testing the selfhosted runtimes: API scripts (curl
// over ssh) really run, locally, against a test HTTP server; PaaSOut's helper scripts get
// canned answers; uploads land in memory; everything else goes to Handle.
package fake

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
)

// Server records what a runtime does on a server.
type Server struct {
	mu      sync.Mutex
	Files   map[string][]byte
	Modes   map[string]uint32
	Scripts []string // every non-API script, in order
	// Handle answers other scripts (install, token, docker exec...); nil = succeed silently.
	Handle func(script string, out io.Writer) error
	// Rewrite changes API scripts before they run (e.g. to point them at the test server).
	Rewrite func(script string) string
}

// New makes an empty fake server.
func New() *Server { return &Server{Files: map[string][]byte{}, Modes: map[string]uint32{}} }

func (s *Server) Host() string { return "root@203.0.113.10" }

func (s *Server) Upload(_ context.Context, path string, content []byte, mode uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Files[path] = append([]byte(nil), content...)
	s.Modes[path] = mode
	return nil
}

var (
	fileRe = regexp.MustCompile(`if \[ -s '([^']+)' \]`)
	headRe = regexp.MustCompile(`PAASOUT_HEAD_(\d+)=`)
)

func (s *Server) Run(ctx context.Context, script string, out io.Writer) error {
	if strings.HasPrefix(script, "# paasout-api") {
		if s.Rewrite != nil {
			script = s.Rewrite(script)
		}
		cmd := exec.CommandContext(ctx, "bash", "-c", script)
		var buf bytes.Buffer
		cmd.Stdout, cmd.Stderr = &buf, &buf
		err := cmd.Run()
		_, _ = out.Write(buf.Bytes())
		return err
	}
	s.mu.Lock()
	s.Scripts = append(s.Scripts, script)
	s.mu.Unlock()
	switch {
	case strings.Contains(script, "PAASOUT_FILE="):
		m := fileRe.FindStringSubmatch(script)
		s.mu.Lock()
		content, ok := s.Files[m[1]]
		s.mu.Unlock()
		if ok && len(content) > 0 {
			fmt.Fprintf(out, "PAASOUT_FILE=%s\n", base64.StdEncoding.EncodeToString(content))
		}
		return nil
	case strings.Contains(script, "PAASOUT_IP="):
		fmt.Fprintln(out, "PAASOUT_IP=203.0.113.10")
		return nil
	case strings.Contains(script, "PAASOUT_HEAD_"):
		for _, m := range headRe.FindAllStringSubmatch(script, -1) {
			fmt.Fprintf(out, "PAASOUT_HEAD_%s=0123456789ab\n", m[1])
		}
		return nil
	case strings.Contains(script, "PAASOUT_PRIV="):
		fmt.Fprintf(out, "PAASOUT_PRIV=%s\nPAASOUT_PUB=ssh-ed25519 AAAAfakepublickey paasout\n",
			base64.StdEncoding.EncodeToString([]byte("-----BEGIN OPENSSH PRIVATE KEY-----\nfakeprivatekeymaterial\n-----END OPENSSH PRIVATE KEY-----\n")))
		return nil
	}
	if s.Handle != nil {
		return s.Handle(script, out)
	}
	return nil
}

// RanScript reports whether a non-API script containing substr ran.
func (s *Server) RanScript(substr string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sc := range s.Scripts {
		if strings.Contains(sc, substr) {
			return true
		}
	}
	return false
}
