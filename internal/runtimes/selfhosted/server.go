package selfhosted

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// Capture runs a script and returns its output without passing it on (it may hold secrets).
func Capture(ctx context.Context, srv runtimes.Server, script string) (string, error) {
	var buf bytes.Buffer
	err := srv.Run(ctx, script, &buf)
	return buf.String(), err
}

// Field returns the value of the first "KEY=value" line in out.
func Field(out, key string) string {
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ReadSecretFile reads a small file PaaSOut keeps on the server (0600), "" if it isn't there.
func ReadSecretFile(ctx context.Context, srv runtimes.Server, path string) (string, error) {
	out, err := Capture(ctx, srv, fmt.Sprintf("if [ -s %s ]; then echo \"PAASOUT_FILE=$(base64 < %s | tr -d '\\n')\"; fi\n", shq(path), shq(path)))
	if err != nil {
		return "", err
	}
	v, _ := base64.StdEncoding.DecodeString(Field(out, "PAASOUT_FILE"))
	return strings.TrimSpace(string(v)), nil
}

// WriteSecretFile writes a small file on the server with mode 0600 (its directory 0700).
func WriteSecretFile(ctx context.Context, srv runtimes.Server, path, content string) error {
	return srv.Upload(ctx, path, []byte(content+"\n"), 0o600)
}

// PublicIP asks the server for its public IP.
func PublicIP(ctx context.Context, srv runtimes.Server) string {
	out, _ := Capture(ctx, srv, `echo "PAASOUT_IP=$(curl -fsS4 --max-time 5 https://ifconfig.me 2>/dev/null || hostname -I 2>/dev/null | awk '{print $1}')"`+"\n")
	return Field(out, "PAASOUT_IP")
}

// GitHeads finds the commit at the head of each repo's branch (from the server, with the git
// token in an HTTP header passed through the environment, never argv). Unreachable ones are
// left out.
func GitHeads(ctx context.Context, srv runtimes.Server, apps []*Application, token string) map[string]string {
	out := map[string]string{}
	var s strings.Builder
	s.WriteString("command -v git >/dev/null || exit 0\n")
	if token != "" {
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		fmt.Fprintf(&s, "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=%s GIT_CONFIG_VALUE_0='Authorization: Basic %s'\n", runtimes.GitHubHeaderKey, auth)
	}
	seen := map[string]bool{}
	var keys []string
	for _, a := range apps {
		if a.Git == nil || seen[a.Git.URL+"#"+a.Git.Branch] {
			continue
		}
		k := a.Git.URL + "#" + a.Git.Branch
		seen[k] = true
		keys = append(keys, k)
		fmt.Fprintf(&s, "echo \"PAASOUT_HEAD_%d=$(GIT_TERMINAL_PROMPT=0 timeout 30 git ls-remote %s %s 2>/dev/null | head -1 | cut -c1-12)\"\n",
			len(keys)-1, shq(a.Git.URL), shq("refs/heads/"+a.Git.Branch))
	}
	if len(keys) == 0 {
		return out
	}
	res, err := Capture(ctx, srv, s.String())
	if err != nil {
		return out
	}
	for i, k := range keys {
		if v := Field(res, fmt.Sprintf("PAASOUT_HEAD_%d", i)); v != "" {
			out[k] = v
		}
	}
	return out
}

// DeployKey makes (once) an ed25519 key pair on the server for cloning private repos, and
// returns both halves. The private half goes to the platform only.
func DeployKey(ctx context.Context, srv runtimes.Server, path, comment string) (private, public string, err error) {
	script := fmt.Sprintf(`set -e
k=%s
mkdir -p "$(dirname "$k")" && chmod 700 "$(dirname "$k")"
[ -f "$k" ] || ssh-keygen -q -t ed25519 -N '' -C %s -f "$k"
echo "PAASOUT_PRIV=$(base64 < "$k" | tr -d '\n')"
echo "PAASOUT_PUB=$(cat "$k.pub")"
`, shq(path), shq(comment))
	out, err := Capture(ctx, srv, script)
	if err != nil {
		return "", "", fmt.Errorf("making a deploy key on the server (needs ssh-keygen): %v", err)
	}
	priv, _ := base64.StdEncoding.DecodeString(Field(out, "PAASOUT_PRIV"))
	public = Field(out, "PAASOUT_PUB")
	if len(priv) == 0 || public == "" {
		return "", "", fmt.Errorf("making a deploy key on the server failed")
	}
	return string(priv), public, nil
}

// GitHubAPI is GitHub's API base (tests point it elsewhere).
var GitHubAPI = "https://api.github.com"

// AddGitHubDeployKey adds a read-only deploy key to a GitHub repo with the git token (it needs
// admin rights on the repo). A key that's already there is fine.
func AddGitHubDeployKey(ctx context.Context, srv runtimes.Server, token, repo, title, public string) error {
	gh := &API{Server: srv, Platform: "GitHub", Base: GitHubAPI, Headers: []string{"Authorization: Bearer " + token, "X-GitHub-Api-Version: 2022-11-28"}}
	var keys []struct {
		Key string `json:"key"`
	}
	if err := gh.Do(ctx, "GET", "/repos/"+repo+"/keys?per_page=100", nil, &keys); err != nil {
		return deployKeyError(repo, err)
	}
	mine := strings.Join(strings.Fields(public)[:2], " ")
	for _, k := range keys {
		if strings.HasPrefix(strings.TrimSpace(k.Key), mine) {
			return nil
		}
	}
	err := gh.Do(ctx, "POST", "/repos/"+repo+"/keys", map[string]any{"title": title, "key": public, "read_only": true}, nil)
	if err != nil && !IsStatus(err, 422) {
		return deployKeyError(repo, err)
	}
	return nil
}

func deployKeyError(repo string, err error) error {
	return fmt.Errorf("adding a read-only deploy key to %s with PAASOUT_GIT_TOKEN failed (%v). The token needs admin rights on the repo (fine-grained: Administration read/write), or add the key by hand", repo, err)
}
