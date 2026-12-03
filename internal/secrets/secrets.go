// Package secrets reads secret values from an env file and keeps them out of everything
// PaaSOut prints: reports list names only, and a Redactor scrubs values from any output that
// comes back from a server.
package secrets

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

// ReadEnvFile parses a dotenv file: KEY=VALUE lines, # comments, optional "export ", single or
// double quotes, and quoted values spanning several lines (PEM certificates).
func ReadEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseEnv(string(data))
}

// ParseEnv parses dotenv content.
func ParseEnv(s string) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", i+1)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) > 0 && (val[0] == '"' || val[0] == '\'') {
			q := val[0]
			body := val[1:]
			for {
				if j := closingQuote(body, q); j >= 0 {
					rest := strings.TrimSpace(body[j+1:])
					if rest != "" && !strings.HasPrefix(rest, "#") {
						return nil, fmt.Errorf("line %d: unexpected text after the closing quote of %s", i+1, key)
					}
					body = body[:j]
					break
				}
				if i+1 >= len(lines) {
					return nil, fmt.Errorf("line %d: unterminated quote for %s", i+1, key)
				}
				i++
				body += "\n" + lines[i]
			}
			val = body
			if q == '"' {
				val = strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\\`, `\`).Replace(val)
			}
		} else if j := strings.Index(val, " #"); j >= 0 {
			val = strings.TrimSpace(val[:j])
		}
		out[key] = val
	}
	return out, nil
}

// closingQuote finds the first unescaped closing quote q in s (backslash escapes only count in
// double quotes), or -1.
func closingQuote(s string, q byte) int {
	for i := 0; i < len(s); i++ {
		if q == '"' && s[i] == '\\' {
			i++
			continue
		}
		if s[i] == q {
			return i
		}
	}
	return -1
}

// Keys returns the sorted keys of an env map (what's safe to show).
func Keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// FormatEnvFile writes KEY='value' lines that both bash and Docker Compose read the same way.
// A value containing a single quote can't be represented that way and is refused.
func FormatEnvFile(m map[string]string) (string, error) {
	var b strings.Builder
	for _, k := range Keys(m) {
		v := m[k]
		if strings.Contains(v, "'") {
			return "", fmt.Errorf("the value of %s contains a single quote, which secrets.env can't hold; change the value or set it on the server by hand", k)
		}
		fmt.Fprintf(&b, "%s='%s'\n", k, v)
	}
	return b.String(), nil
}

// Redactor replaces known secret values in text.
type Redactor struct {
	mu     sync.Mutex
	values []string
}

// Add registers values to redact (short ones are ignored: they'd mangle ordinary output).
func (r *Redactor) Add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range values {
		if len(v) >= 6 {
			r.values = append(r.values, v)
			for _, line := range strings.Split(v, "\n") {
				if len(strings.TrimSpace(line)) >= 12 {
					r.values = append(r.values, strings.TrimSpace(line))
				}
			}
		}
	}
	sort.Slice(r.values, func(i, j int) bool { return len(r.values[i]) > len(r.values[j]) })
}

// Redact scrubs s.
func (r *Redactor) Redact(s string) string {
	if r == nil {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, "[redacted]")
	}
	return s
}
