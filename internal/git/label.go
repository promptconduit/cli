package git

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// worktreeMarker is where Claude Code keeps the worktrees it creates.
var worktreeMarker = string(filepath.Separator) + filepath.Join(".claude", "worktrees") + string(filepath.Separator)

// RepoLabel names the repo a session ran in from its working directory, which
// may be gone by now: "owner/repo" from the origin remote, else the repo's
// folder name, else the directory's own name. A worktree counts as its repo.
// It reads local files and runs git locally only.
func RepoLabel(dir string) string {
	root, name := labelRoot(dir)
	if root == "" {
		return name
	}
	return rootLabel(root)
}

// RepoLabels is RepoLabel for many directories. It asks git once per repo,
// several at a time, so thousands of worktree folders don't take minutes.
func RepoLabels(dirs []string) map[string]string {
	out := make(map[string]string, len(dirs))
	byRoot := map[string][]string{}
	for _, dir := range dirs {
		if root, name := labelRoot(dir); root == "" {
			out[dir] = name
		} else {
			byRoot[root] = append(byRoot[root], dir)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, min(runtime.NumCPU(), 8))
	for root, dirs := range byRoot {
		wg.Add(1)
		slots <- struct{}{}
		go func(root string, dirs []string) {
			defer func() { <-slots; wg.Done() }()
			label := rootLabel(root)
			mu.Lock()
			defer mu.Unlock()
			for _, dir := range dirs {
				out[dir] = label
			}
		}(root, dirs)
	}
	wg.Wait()
	return out
}

// labelRoot finds the checkout that names dir, or the name itself when there
// is no checkout left to ask.
func labelRoot(dir string) (root, name string) {
	if dir == "" {
		return "", "unknown"
	}
	root = repoRootFor(dir)
	if root == "" {
		// A deleted Claude Code worktree: look at the checkout it came from.
		if i := strings.Index(dir, worktreeMarker); i >= 0 {
			_, sub, _ := strings.Cut(dir[i+len(worktreeMarker):], string(filepath.Separator))
			base := dir[:i]
			if root = repoRootFor(filepath.Join(base, sub)); root == "" {
				return "", filepath.Base(base)
			}
		}
	}
	if root == "" {
		return "", filepath.Base(dir)
	}
	return root, ""
}

// rootLabel names the repo checked out at root.
func rootLabel(root string) string {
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
