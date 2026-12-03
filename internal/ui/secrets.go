package ui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/providers"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/sources"
)

// Secret values come in through two routes only, and never go back out: a source or provider
// token (set as this process's environment variable, as if exported before `paasout ui`), and
// the env-file form (written to a new 0600 file). Both are added to the server's redactor.

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// tokenEnvs are the variables the token field may set: the sources' and providers' own.
func tokenEnvs() []string {
	var out []string
	for _, s := range sources.All() {
		out = append(out, s.TokenEnv...)
	}
	for _, p := range providers.All() {
		out = append(out, p.TokenEnv...)
	}
	return out
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// setToken sets a source or provider token for this process only.
func (s *Server) setToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Env   string `json:"env"`
		Value string `json:"value"`
	}
	if err := decode(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, &commands.Error{Code: "BAD_INPUT", Message: "invalid input: " + err.Error()})
		return
	}
	if !slices.Contains(tokenEnvs(), in.Env) {
		writeError(w, http.StatusBadRequest, &commands.Error{Code: "BAD_INPUT", Message: in.Env + " isn't a source or provider token variable"})
		return
	}
	s.redactor.Add(in.Value)
	if s.demo == nil {
		var err error
		if in.Value == "" {
			err = os.Unsetenv(in.Env)
		} else {
			err = os.Setenv(in.Env, in.Value)
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, commands.AsError(err))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "env": in.Env, "set": in.Value != ""})
}

// writeEnvFile writes the form's values to a NEW env file (0600) and answers with its path and
// keys. It never overwrites a file and never sends a value back.
func (s *Server) writeEnvFile(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path   string            `json:"path"`
		Values map[string]string `json:"values"`
	}
	if err := decode(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, &commands.Error{Code: "BAD_INPUT", Message: "invalid input"})
		return
	}
	for _, v := range in.Values {
		s.redactor.Add(v)
	}
	fail := func(msg, hint string) {
		writeError(w, http.StatusOK, &commands.Error{Code: "ENV_FILE", Message: s.redactor.Redact(msg), Hint: hint})
	}
	if in.Path == "" {
		fail("choose where to save the env file", "a path such as ./shop.env; keep it out of git")
		return
	}
	for k := range in.Values {
		if !envKeyRe.MatchString(k) {
			fail(k+" isn't a valid variable name", "letters, digits and _, not starting with a digit")
			return
		}
	}
	values := map[string]string{}
	for k, v := range in.Values {
		if v != "" {
			values[k] = v
		}
	}
	content, err := secrets.FormatEnvFile(values)
	if err != nil {
		fail(err.Error(), "")
		return
	}
	abs, err := filepath.Abs(in.Path)
	if err != nil {
		fail(err.Error(), "")
		return
	}
	if s.demo == nil {
		f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			fail(abs+" already exists, and this form never overwrites a file", "choose a new file name, or pick the existing file instead")
			return
		}
		if err != nil {
			fail("can't create "+abs+": "+err.Error(), "check the folder exists and you can write to it")
			return
		}
		_, werr := f.WriteString(content)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(abs)
			fail("can't write "+abs+": "+werr.Error(), "")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": abs, "keys": secrets.Keys(values)})
}
