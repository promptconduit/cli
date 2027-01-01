package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRepoLabel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	mkdir := func(parts ...string) string {
		t.Helper()
		p := filepath.Join(append([]string{home}, parts...)...)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	run(home, "init", "-q") // dotfiles in the home directory
	ssh, plain := mkdir("code", "ssh"), mkdir("code", "plain")
	run(ssh, "init", "-q")
	run(ssh, "remote", "add", "origin", "git@github.com:acme/api.git")
	run(plain, "init", "-q")
	run(plain, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	linked := filepath.Join(home, "wt", "feature")
	run(plain, "worktree", "add", "-q", linked)
	space := mkdir("code", "space")
	nested := mkdir("code", "space", "web")
	run(nested, "init", "-q")
	run(nested, "remote", "add", "origin", "https://github.com/acme/web")

	for dir, want := range map[string]string{
		"":                                  "unknown",
		ssh:                                 "acme/api",
		filepath.Join(ssh, "deleted", "x"):  "acme/api",
		plain:                               "plain",
		linked:                              "plain",
		filepath.Join(home, "code", "gone"): "gone",
		// Deleted Claude Code worktrees, of a repo and of a workspace of repos.
		filepath.Join(ssh, ".claude", "worktrees", "a", "src"):   "acme/api",
		filepath.Join(space, ".claude", "worktrees", "b", "web"): "acme/web",
		filepath.Join(space, ".claude", "worktrees", "b"):        "space",
	} {
		if got := RepoLabel(dir); got != want {
			t.Errorf("RepoLabel(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestRepoLabelsMatchesRepoLabel(t *testing.T) {
	repo := t.TempDir()
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Skip("git not available")
	}
	if err := exec.Command("git", "-C", repo, "remote", "add", "origin", "git@github.com:acme/shop.git").Run(); err != nil {
		t.Fatal(err)
	}
	dirs := []string{repo, filepath.Join(repo, "gone"), "/nowhere/else", ""}
	got := RepoLabels(dirs)
	for _, dir := range dirs {
		if want := RepoLabel(dir); got[dir] != want {
			t.Errorf("RepoLabels[%q] = %q, want %q", dir, got[dir], want)
		}
	}
	if got[repo] != "acme/shop" || got[""] != "unknown" {
		t.Errorf("got %v", got)
	}
}
