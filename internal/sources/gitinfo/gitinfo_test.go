package gitinfo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hillelcoren/paasout/internal/sources/gitinfo/gittest"
)

func TestParse(t *testing.T) {
	cases := map[string][3]string{
		"git@github.com:acme/shop.git":                {"github", "acme/shop", "https://github.com/acme/shop.git"},
		"https://github.com/acme/shop":                {"github", "acme/shop", "https://github.com/acme/shop.git"},
		"https://x-token:s3cr3t@github.com/acme/shop": {"github", "acme/shop", "https://github.com/acme/shop.git"},
		"ssh://git@gitlab.com/acme/group/api.git":     {"gitlab", "acme/group/api", "https://gitlab.com/acme/group/api.git"},
		"git@bitbucket.org:acme/site.git":             {"bitbucket", "acme/site", "https://bitbucket.org/acme/site.git"},
		"https://git.acme.test/acme/site.git":         {"git", "https://git.acme.test/acme/site.git", "https://git.acme.test/acme/site.git"},
	}
	for in, want := range cases {
		got := Parse(in)
		if got == nil || got.Provider != want[0] || got.Repo != want[1] || got.URL != want[2] {
			t.Errorf("%s: %+v", in, got)
		}
	}
	for _, local := range []string{"/srv/git/acme.git", "../acme", "file:///srv/acme.git"} {
		if Parse(local) != nil {
			t.Errorf("%s: a local path isn't a remote", local)
		}
	}
}

func TestFind(t *testing.T) {
	dir := t.TempDir()
	gittest.Init(t, dir, "https://ci:s3cr3t@github.com/acme/web.git", "trunk")
	sub := filepath.Join(dir, "apps", "web")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := Find(sub)
	if err != nil {
		t.Fatal(err)
	}
	if r.Source == nil || r.Source.Repo != "acme/web" || r.Source.Branch != "trunk" || r.Source.URL != "https://github.com/acme/web.git" {
		t.Errorf("source: %+v", r.Source)
	}
	if got := r.Rel(sub); got != "apps/web" {
		t.Errorf("rel: %q", got)
	}
	if got := r.Rel(dir); got != "" {
		t.Errorf("rel root: %q", got)
	}
	if _, err := Find(t.TempDir()); err == nil {
		t.Error("expected an error outside a repository")
	}
}

func TestWorktree(t *testing.T) {
	main := t.TempDir()
	gittest.Init(t, main, "git@github.com:acme/api.git", "main")
	gittest.Run(t, main, "commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, main, "worktree", "add", "-q", "-b", "feature", wt)
	r, err := Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	if r.Source == nil || r.Source.Repo != "acme/api" || r.Source.Branch != "feature" {
		t.Errorf("worktree source: %+v", r.Source)
	}
}
