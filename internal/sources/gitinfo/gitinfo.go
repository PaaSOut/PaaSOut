// Package gitinfo reads a local checkout's origin remote and current branch, so file sources
// (fly.toml, railway.json, compose.yaml in a repo) can say where the code comes from. It reads
// .git directly (no git binary needed), follows worktrees, and drops any credentials embedded
// in a remote URL: a token in a URL must never reach the model.
package gitinfo

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// Repo is what a checkout says about itself.
type Repo struct {
	Root   string           // the working tree's root directory
	Source *model.GitSource // origin remote and current branch (nil when there's no remote)
}

// Find reads the git checkout that contains dir (or a file in it). It returns an error when
// dir is not inside a git repository.
func Find(dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(abs); err == nil && !st.IsDir() {
		abs = filepath.Dir(abs)
	}
	root, gitDir, err := locate(abs)
	if err != nil {
		return nil, err
	}
	commonDir := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		c := strings.TrimSpace(string(b))
		if !filepath.IsAbs(c) {
			c = filepath.Join(gitDir, c)
		}
		commonDir = c
	}
	r := &Repo{Root: root}
	remote := remoteURL(filepath.Join(commonDir, "config"), "origin")
	if remote == "" {
		return r, nil
	}
	src := Parse(remote)
	if src == nil {
		return r, nil
	}
	src.Branch = branch(gitDir)
	if src.Branch == "" {
		src.Branch = "main"
	}
	r.Source = src
	return r, nil
}

// Rel returns path relative to the repo root, with forward slashes ("" for the root itself).
func (r *Repo) Rel(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(r.Root, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}

func locate(dir string) (root, gitDir string, err error) {
	for d := dir; ; {
		p := filepath.Join(d, ".git")
		st, err := os.Stat(p)
		if err == nil {
			if st.IsDir() {
				return d, p, nil
			}
			// A worktree or submodule: ".git" is a file "gitdir: <path>".
			b, err := os.ReadFile(p)
			if err != nil {
				return "", "", err
			}
			line := strings.TrimSpace(string(b))
			if !strings.HasPrefix(line, "gitdir:") {
				return "", "", fmt.Errorf("unreadable %s", p)
			}
			g := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
			if !filepath.IsAbs(g) {
				g = filepath.Join(d, g)
			}
			return d, g, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", "", fmt.Errorf("%s is not in a git repository", dir)
		}
		d = parent
	}
}

// remoteURL reads [remote "<name>"] url from a git config file.
func remoteURL(config, name string) string {
	f, err := os.Open(config)
	if err != nil {
		return ""
	}
	defer f.Close()
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			in = line == `[remote "`+name+`"]`
			continue
		}
		if !in {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "url" {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}

func branch(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(b))
	if ref, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		return ref
	}
	return "" // detached HEAD
}

// Parse turns a remote URL (https, ssh, scp-like or a local path) into a GitSource with a
// credential-free https clone URL for the well-known hosts. It returns nil for local paths.
func Parse(remote string) *model.GitSource {
	remote = strings.TrimSpace(remote)
	var host, path string
	switch {
	case strings.Contains(remote, "://"):
		u, err := url.Parse(remote)
		if err != nil || u.Host == "" || u.Scheme == "file" {
			return nil
		}
		host, path = u.Hostname(), u.Path
		if u.Port() != "" && u.Scheme != "ssh" {
			host += ":" + u.Port()
		}
	case strings.Contains(remote, ":") && !filepath.IsAbs(remote):
		// scp-like: git@github.com:owner/repo.git
		h, p, _ := strings.Cut(remote, ":")
		if i := strings.LastIndex(h, "@"); i >= 0 {
			h = h[i+1:]
		}
		host, path = h, p
	default:
		return nil
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return nil
	}
	src := &model.GitSource{Provider: "git", Repo: path, URL: "https://" + host + "/" + path + ".git"}
	switch strings.ToLower(host) {
	case "github.com":
		src.Provider = "github"
	case "gitlab.com":
		src.Provider = "gitlab"
	case "bitbucket.org":
		src.Provider = "bitbucket"
	default:
		src.Repo = src.URL // plain git: the model keeps the URL as the repo
	}
	return src
}
