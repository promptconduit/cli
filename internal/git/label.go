package git

import (
	"os"
	"path/filepath"
	"strings"
)

// worktreeMarker is where Claude Code keeps the worktrees it creates.
var worktreeMarker = string(filepath.Separator) + filepath.Join(".claude", "worktrees") + string(filepath.Separator)

// RepoLabel names the repo a session ran in from its working directory, which
// may be gone by now: "owner/repo" from the origin remote, else the repo's
// folder name, else the directory's own name. A worktree counts as its repo.
// It reads local files and runs git locally only.
func RepoLabel(dir string) string {
	if dir == "" {
		return "unknown"
	}
	root := repoRootFor(dir)
	if root == "" {
		// A deleted Claude Code worktree: look at the checkout it came from.
		if i := strings.Index(dir, worktreeMarker); i >= 0 {
			_, sub, _ := strings.Cut(dir[i+len(worktreeMarker):], string(filepath.Separator))
			base := dir[:i]
			if root = repoRootFor(filepath.Join(base, sub)); root == "" {
				return filepath.Base(base)
			}
		}
	}
	if root == "" {
		return filepath.Base(dir)
	}
	remote := strings.TrimSuffix(strings.TrimSuffix(runGitCmd(root, "remote", "get-url", "origin"), "/"), ".git")
	if remote == "" {
		return filepath.Base(mainCheckout(root))
	}
	// github.com/owner/repo and git@github.com:owner/repo both end the same way.
	parts := strings.FieldsFunc(remote, func(r rune) bool { return r == '/' || r == ':' || r == '\\' })
	if len(parts) < 2 {
		return parts[len(parts)-1]
	}
	return strings.Join(parts[len(parts)-2:], "/")
}

// repoRootFor walks up from dir to the closest folder holding .git. A missing
// dir inside a repo still resolves, except past a deleted worktree's folder or
// into a home directory that is itself a repo (dotfiles).
func repoRootFor(dir string) string {
	home, _ := os.UserHomeDir()
	missing := false
	for d := dir; ; {
		if _, err := os.Stat(d); err != nil {
			missing = true
		}
		if missing && strings.HasSuffix(d+string(filepath.Separator), worktreeMarker) {
			return ""
		}
		if d == home && d != dir {
			return ""
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// mainCheckout returns the main checkout of a linked worktree, or root itself.
func mainCheckout(root string) string {
	data, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return root // .git is a directory: the main checkout
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return root
	}
	marker := string(filepath.Separator) + filepath.Join(".git", "worktrees") + string(filepath.Separator)
	if i := strings.Index(filepath.FromSlash(gitDir), marker); i > 0 {
		return filepath.FromSlash(gitDir)[:i]
	}
	return root
}
