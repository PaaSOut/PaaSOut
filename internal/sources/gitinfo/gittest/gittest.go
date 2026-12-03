// Package gittest makes throwaway git repositories for source tests.
package gittest

import (
	"os"
	"os/exec"
	"testing"
)

// Init makes dir a git repository on branch with an origin remote. It skips the test when git
// isn't installed.
func Init(t testing.TB, dir, remote, branch string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	Run(t, dir, "init", "-q", "-b", branch)
	Run(t, dir, "remote", "add", "origin", remote)
}

// Run runs a git command in dir with a fixed identity.
func Run(t testing.TB, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@acme.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@acme.test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}
