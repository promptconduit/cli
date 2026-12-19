package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/promptconduit/cli/internal/git"
	"github.com/promptconduit/cli/internal/memory"
	"github.com/spf13/cobra"
)

// projectScopes returns the memory scopes that name the project at dir, most
// specific first: the remote slug ("acme/api"), the repo name ("api") and the
// main checkout's folder name (so a linked worktree maps to its repo). Outside
// a git repo it is the folder name. Values are lower-cased and deduplicated.
func projectScopes(dir string) []string {
	scopes, _ := projectScopesAndRoot(dir)
	return scopes
}

// projectScopesAndRoot is projectScopes plus the repo's top folder (dir
// itself outside git), from one look at git.
func projectScopesAndRoot(dir string) ([]string, string) {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || s == "." || s == string(filepath.Separator) || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	if dir == "" {
		return nil, ""
	}
	gc := git.ExtractContext(dir)
	if gc == nil {
		add(filepath.Base(dir))
		return out, dir
	}
	add(remoteSlug(gc.RemoteURL))
	add(gc.RepoName)
	if gc.CommonDir != "" {
		add(filepath.Base(filepath.Dir(gc.CommonDir)))
	}
	add(filepath.Base(gc.RepoPath))
	root := gc.RepoPath
	if root == "" {
		root = dir
	}
	return out, root
}

// remoteSlug turns a git remote URL into "owner/name" ("" when it can't).
func remoteSlug(remote string) string {
	r := strings.TrimSuffix(strings.TrimSpace(remote), ".git")
	if r == "" {
		return ""
	}
	if i := strings.Index(r, "://"); i >= 0 {
		r = r[i+3:]
		if j := strings.Index(r, "/"); j >= 0 {
			r = r[j+1:]
		} else {
			return ""
		}
	} else if i := strings.Index(r, ":"); i >= 0 { // git@host:owner/name
		r = r[i+1:]
	}
	parts := strings.Split(strings.Trim(r, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

// sessionMemoryContext is the block a SessionStart hook adds to the agent's
// context for a session in dir, or "" when injection is off or there is
// nothing to add.
func sessionMemoryContext(dir string) string {
	st := memoryStore()
	if !st.InjectEnabled() {
		return ""
	}
	scopes, root := projectScopesAndRoot(dir)
	entries, err := st.TopRelevant(scopes, repoAbout(root, scopes), memory.DefaultInjectLimit)
	if err != nil {
		return ""
	}
	block, _ := memory.ContextBlock(entries, memory.DefaultInjectChars)
	return block
}

var memCtxFlags struct {
	dir   string
	about string
	limit int
	chars int
	json  bool
}

var memoryContextCmd = &cobra.Command{
	Use:   "context",
	Short: "Print the memory block a new agent session in this project starts with",
	Long: `Print the memory that the Claude Code or Cursor session-start hook adds to a new
session's context: this project's entries first, then portfolio-wide ones.
Inside each group, entries that share words with the project (its name and
the start of its README) come first, then decisions, lessons and facts,
newest first. This ranking is keyword-only (no embedding model), so the hook
stays fast.

The project is matched by scope against the git remote ("owner/name"), the
repo name and the main checkout's folder name, so 'memory write --scope api'
reaches every session in that repo and its worktrees.

Turn the injection off with 'promptconduit memory inject off'.`,
	Example: `  promptconduit memory context
  promptconduit memory context --dir ~/code/acme-api --json`,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := memCtxFlags.dir
		if dir == "" {
			dir, _ = os.Getwd()
		}
		scopes, root := projectScopesAndRoot(dir)
		about := memCtxFlags.about
		if about == "" {
			about = repoAbout(root, scopes)
		}
		entries, err := memoryStore().TopRelevant(scopes, about, memCtxFlags.limit)
		if err != nil {
			return err
		}
		block, n := memory.ContextBlock(entries, memCtxFlags.chars)
		if memCtxFlags.json {
			shown := entries[:n]
			if shown == nil {
				shown = []memory.Entry{}
			}
			if scopes == nil {
				scopes = []string{}
			}
			return printMemoryJSON(cmd.OutOrStdout(), map[string]interface{}{
				"scopes": scopes, "inject_enabled": memoryStore().InjectEnabled(),
				"entries": shown, "context": block,
			})
		}
		if block == "" {
			cmd.Printf("No memory for this project (scopes: %s) or portfolio-wide yet.\n", strings.Join(scopes, ", "))
			return nil
		}
		cmd.Print(block)
		return nil
	},
}

var memoryInjectCmd = &cobra.Command{
	Use:   "inject [on|off|status]",
	Short: "Turn adding memory to new Claude Code and Cursor sessions on or off (on by default)",
	Long: `When on (the default), the session-start hooks installed by
'promptconduit install claude-code' and 'promptconduit install cursor' add
this project's top memories to each new session's context, so the agent follows earlier decisions without having
to call memory_search first. See what it adds with 'promptconduit memory context'.

Nothing is sent anywhere by this: the block goes from the local store into
the local agent's context.`,
	Args:         cobra.MaximumNArgs(1),
	ValidArgs:    []string{"on", "off", "status"},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		st := memoryStore()
		action := "status"
		if len(args) == 1 {
			action = args[0]
		}
		switch action {
		case "on", "off":
			if err := st.SetInjectEnabled(action == "on"); err != nil {
				return err
			}
		case "status":
		default:
			return fmt.Errorf("unknown action %q: use on, off or status", action)
		}
		on := st.InjectEnabled()
		if memCtxFlags.json {
			return printMemoryJSON(cmd.OutOrStdout(), map[string]bool{"inject_enabled": on})
		}
		if on {
			cmd.Println("Memory injection is on: new Claude Code and Cursor sessions start with this project's top memories.")
		} else {
			cmd.Println("Memory injection is off. Turn it on with: promptconduit memory inject on")
		}
		return nil
	},
}

func init() {
	memoryContextCmd.Flags().StringVar(&memCtxFlags.dir, "dir", "", "Project directory (default: current directory)")
	memoryContextCmd.Flags().StringVar(&memCtxFlags.about, "about", "", "Rank by relevance to this text instead of the project's name and README")
	memoryContextCmd.Flags().IntVar(&memCtxFlags.limit, "limit", memory.DefaultInjectLimit, "Max entries")
	memoryContextCmd.Flags().IntVar(&memCtxFlags.chars, "max-chars", memory.DefaultInjectChars, "Max size of the block in characters (0 = no cap)")
	memoryContextCmd.Flags().BoolVar(&memCtxFlags.json, "json", false, "Output JSON")
	memoryInjectCmd.Flags().BoolVar(&memCtxFlags.json, "json", false, "Output JSON")
	memoryCmd.AddCommand(memoryContextCmd, memoryInjectCmd)
}
