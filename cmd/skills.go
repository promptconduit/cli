package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/git"
	"github.com/spf13/cobra"
)

var (
	skillsApproved string
	skillsFilter   string
	skillsType     string
	skillsLimit    int
	skillsForce    bool
	skillsDryRun   bool
	skillsSyncDir  string
	skillsRepo     string
	skillsLocal    bool
	skillsTool     string
	skillsOrg      string
)

// skillsCmd is the parent command
var skillsCmd = &cobra.Command{
	Use:   "skills",
	Short: "Manage AI-generated skills and slash commands",
	Long: `PromptConduit analyzes your AI assistant usage patterns and generates
reusable slash commands (skills) tailored to how you work.

Skills are Claude Code command files stored in ~/.claude/commands/.
Once synced, invoke them with /skill-name inside Claude Code.

Examples:
  promptconduit skills generate         # Detect skills from your usage patterns
  promptconduit skills list             # List detected skills
  promptconduit skills list --approved  # Show only approved skills
  promptconduit skills list --filter outdated  # Approved skills that may be outdated
  promptconduit skills retire <name>    # Archive one you no longer want
  promptconduit skills sync             # Install approved skills to ~/.claude/commands/
  promptconduit skills patterns         # Show recurring prompt patterns`,
}

// skillsListCmd lists skills from the platform
var skillsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List detected skills",
	Long: `List skills detected from your AI coding session patterns.

Use --approved to filter for approved skills ready to install.
Use --filter outdated for approved skills the daily re-check flagged as
may be outdated (update or retire?).
Use --type to filter by skill type (workflow, command, template, checklist).`,
	RunE: runSkillsList,
}

// skillsGenerateCmd triggers skill generation on the platform
var skillsGenerateCmd = &cobra.Command{
	Use:   "generate",
	Short: "Detect skills from your usage patterns",
	Long: `Analyze your AI coding session history to detect repeatable workflows
and generate suggested slash commands (skills).

Platform mode (default):
  Analyzes synced transcripts on the platform. Results are pending approval.
  Review with 'skills list', then install with 'skills sync'.

Local mode (--local):
  Reads your AI tool transcripts directly from disk and writes skills
  immediately to ~/.claude/skills/. No platform account required.
  Uses your existing Claude Code subscription, ANTHROPIC_API_KEY, or OPENAI_API_KEY.
  Pi's sessions are read once PromptConduit is set up in Pi, and skills
  are then linked into .agents/skills too, where Pi finds them.

Examples:
  promptconduit skills generate             # Platform mode
  promptconduit skills generate --local     # Local mode (any AI subscription)
  promptconduit skills generate --local --tool claude-code  # Claude Code only
  promptconduit skills generate --force     # Re-analyze regardless of cache`,
	RunE: runSkillsGenerate,
}

// skillsSyncCmd downloads approved skills to ~/.claude/commands/
var skillsSyncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Install approved skills to ~/.claude/commands/",
	Long: `Download all approved skills as Claude Code command files.

Each skill becomes a .md file in ~/.claude/commands/ (or --dir).
After syncing, invoke skills with /skill-name inside Claude Code.

Only approved skills are synced. Approve one with 'promptconduit skills
approve <name>', or ask your agent (the skills_approve MCP tool). New
skills are not installed until you do.

Team bundle (--org):
  Pulls the team's skills for this repo (every teammate's approved skills,
  merged) into the checkout: .claude/skills/INDEX.md plus one
  .claude/skills/<name>/SKILL.md per skill. Team skills that have left the
  bundle are removed unless you edited them. Files edited locally are kept
  unless --force.

Examples:
  promptconduit skills sync
  promptconduit skills sync --org acme             # this checkout's repo
  promptconduit skills sync --org acme --repo api  # must match the checkout`,
	RunE: runSkillsSync,
}

// skillsPatternsCmd shows detected prompt patterns
var skillsPatternsCmd = &cobra.Command{
	Use:   "patterns",
	Short: "Show recurring prompt patterns from your usage",
	Long: `Analyze your prompt history to show recurring themes and requests.

This shows what you repeatedly ask your AI assistant, grouped by theme.
These patterns drive skill generation — if you see a pattern here,
running 'skills generate' will produce a skill for it.

Requires the Anthropic API key to be configured on the platform.`,
	RunE: runSkillsPatterns,
}

func init() {
	skillsListCmd.Flags().StringP("format", "f", "text", "Output format (text, json)")
	skillsListCmd.Flags().StringVar(&skillsApproved, "approved", "", "Filter by approval: true, false, or pending")
	skillsListCmd.Flags().StringVar(&skillsFilter, "filter", "all", "Tab filter: new (unapproved), ready (approved), outdated (approved, may be outdated), removed (rejected), all")
	skillsListCmd.Flags().StringVar(&skillsType, "type", "", "Filter by type: workflow, command, template, checklist")
	skillsListCmd.Flags().IntVarP(&skillsLimit, "limit", "l", 50, "Maximum number of skills to show")
	skillsListCmd.Flags().StringVar(&skillsRepo, "repo", "", "Filter to a specific project (e.g. my-org/my-repo)")

	skillsGenerateCmd.Flags().BoolVar(&skillsForce, "force", false, "Re-analyze even if cache is still valid")
	skillsGenerateCmd.Flags().StringP("format", "f", "text", "Output format (text, json)")
	skillsGenerateCmd.Flags().StringVar(&skillsRepo, "repo", "", "Scope to a specific project (auto-detected if in a git repo)")
	skillsGenerateCmd.Flags().BoolVar(&skillsLocal, "local", false, "Run locally using your existing AI subscription (no platform account needed)")
	skillsGenerateCmd.Flags().StringVar(&skillsTool, "tool", "all", "Which AI tool transcripts to read: claude-code, codex, copilot, pi, all")
	skillsGenerateCmd.Flags().BoolVar(&skillsDryRun, "dry-run", false, "Preview skills that would be generated without writing files")

	skillsSyncCmd.Flags().StringVar(&skillsSyncDir, "dir", "", "Override global command directory (default: ~/.claude/commands/)")
	skillsSyncCmd.Flags().StringP("format", "f", "text", "Output format (text, json)")
	skillsSyncCmd.Flags().StringVar(&skillsOrg, "org", "", "Pull this team's skill bundle for the repo instead (team id, slug or name)")
	skillsSyncCmd.Flags().StringVar(&skillsRepo, "repo", "", "With --org: the repo whose team skills to pull (default: this checkout's repo)")
	skillsSyncCmd.Flags().BoolVar(&skillsInstallForce, "force", false, "With --org: overwrite team skill files edited locally")

	skillsPatternsCmd.Flags().StringP("format", "f", "text", "Output format (text, json)")
	skillsPatternsCmd.Flags().StringVar(&skillsRepo, "repo", "", "Scope to a specific project (auto-detected if in a git repo)")

	skillsInstallCmd.Flags().BoolVar(&skillsInstallAll, "all", false, "Install every approved skill, except other repos' skills (--scope global includes them)")
	skillsInstallCmd.Flags().StringVar(&skillsInstallScope, "scope", "", "Install scope: project (in current git repo) or global (~/.claude/skills)")
	skillsInstallCmd.Flags().BoolVar(&skillsInstallForce, "force", false, "Overwrite local edits without prompting")
	skillsInstallCmd.Flags().StringVar(&skillsOrg, "org", "", "Install this team's skill bundle for the repo (team id, slug or name)")
	skillsInstallCmd.Flags().StringVar(&skillsRepo, "repo", "", "With --org: the repo whose team skills to install (default: this checkout's repo)")

	skillsUninstallCmd.Flags().BoolVar(&skillsUninstallAll, "all", false, "Uninstall every promptconduit-installed skill")
	skillsUninstallCmd.Flags().BoolVar(&skillsUninstallForce, "force", false, "Remove even if the file has been hand-edited")

	skillsDeleteCmd.Flags().BoolVar(&skillsDeleteYes, "yes", false, "Skip the confirmation prompt (required for non-interactive use)")

	skillsCmd.AddCommand(skillsListCmd)
	skillsCmd.AddCommand(skillsGenerateCmd)
	skillsCmd.AddCommand(skillsSyncCmd)
	skillsCmd.AddCommand(skillsPatternsCmd)
	skillsCmd.AddCommand(skillsInstallCmd)
	skillsCmd.AddCommand(skillsUninstallCmd)
	skillsCmd.AddCommand(skillsApproveCmd)
	skillsCmd.AddCommand(skillsRejectCmd)
	skillsCmd.AddCommand(skillsDeleteCmd)
}

// ============================================================================
// HANDLERS
// ============================================================================

func runSkillsList(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	// --filter mirrors the web UI tabs and takes precedence over --approved.
	// The web tabs are pure client-side derivations of is_approved:
	//   new=null, ready=true, removed=false, all=any.
	// Server has an approved=true|false param; null requires a client-side pass.
	approvedFilter := ""
	wantNullOnly := false
	wantOutdated := false
	switch strings.ToLower(skillsFilter) {
	case "ready":
		approvedFilter = "true"
	case "outdated":
		approvedFilter = "true"
		wantOutdated = true
	case "removed":
		approvedFilter = "false"
	case "new":
		wantNullOnly = true
	case "all", "":
		// honor legacy --approved when --filter is "all" (its default)
		switch skillsApproved {
		case "true":
			approvedFilter = "true"
		case "false":
			approvedFilter = "false"
		case "pending":
			wantNullOnly = true
		}
	default:
		return fmt.Errorf("invalid --filter %q (want new|ready|outdated|removed|all)", skillsFilter)
	}

	apiClient := client.NewClient(cfg, Version)
	// Pending and health have no server-side filter: fetch the server maximum
	// and filter here, before applying --limit.
	fetch := skillsLimit
	if (wantNullOnly || wantOutdated) && fetch < 100 {
		fetch = 100
	}
	resp := apiClient.GetSkills(approvedFilter, skillsType, fetch, skillsRepo)

	if !resp.Success {
		return fmt.Errorf("failed to list skills: %s", resp.Error)
	}

	if wantNullOnly {
		filterUnapproved(resp.Data)
	}
	if wantOutdated {
		filterOutdated(resp.Data)
	}
	if wantNullOnly || wantOutdated {
		if list, _ := resp.Data["skills"].([]interface{}); len(list) > skillsLimit {
			resp.Data["skills"] = list[:skillsLimit]
		}
	}

	format, _ := cmd.Flags().GetString("format")
	if format == "json" {
		return outputJSON(resp.Data)
	}

	return outputSkillsList(resp.Data)
}

// filterUnapproved mutates the response data in place to retain only skills
// whose is_approved is null/missing. Used by --filter new since the server
// can't express "approval IS NULL" via its current query params.
func filterUnapproved(data map[string]interface{}) {
	list, ok := data["skills"].([]interface{})
	if !ok {
		return
	}
	kept := make([]interface{}, 0, len(list))
	for _, s := range list {
		m, ok := s.(map[string]interface{})
		if !ok {
			continue
		}
		v, present := m["is_approved"]
		if !present || v == nil {
			kept = append(kept, s)
		}
	}
	data["skills"] = kept
	data["total"] = float64(len(kept))
}

// skillsProgress is where progress lines go: stdout, or stderr with --format
// json so stdout holds only the JSON.
func skillsProgress(cmd *cobra.Command, format string) io.Writer {
	if format == "json" {
		return cmd.ErrOrStderr()
	}
	return os.Stdout
}

func runSkillsGenerate(cmd *cobra.Command, args []string) error {
	if skillsLocal {
		return runSkillsGenerateLocal(cmd, args)
	}

	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	// Auto-detect repo from working directory only when --repo was not explicitly set.
	// Explicitly passing --repo "" means "global" (no project scope).
	repoFlag := cmd.Flags().Lookup("repo")
	repo := skillsRepo
	if !repoFlag.Changed {
		cwd, err := os.Getwd()
		if err == nil {
			repo = git.GetRepoName(cwd)
		}
	}

	format, _ := cmd.Flags().GetString("format")
	progress := skillsProgress(cmd, format)
	if repo != "" {
		_, _ = fmt.Fprintf(progress, "Analyzing AI coding session patterns for %q...\n", repo)
	} else {
		_, _ = fmt.Fprintln(progress, "Analyzing your AI coding session patterns (global)...")
	}
	_, _ = fmt.Fprintln(progress, "This may take up to 30 seconds.")
	_, _ = fmt.Fprintln(progress)

	apiClient := client.NewClient(cfg, Version)
	resp := apiClient.GenerateSkills(skillsForce, repo)

	if !resp.Success {
		return fmt.Errorf("failed to generate skills: %s", resp.Error)
	}

	if format == "json" {
		return outputJSON(resp.Data)
	}

	return outputSkillsGenerated(resp.Data)
}

// otherRepoSkills returns a check for whether a skill's repo_name is a repo
// other than the one at cwd. Global skills never are, and outside a git repo
// nothing is.
func otherRepoSkills(cwd string) func(repoName string) bool {
	if detectGitRoot(cwd) == "" {
		return func(string) bool { return false }
	}
	names := projectScopes(cwd) // the names a skill may use for this repo
	return func(repoName string) bool {
		return repoName != "" && !containsFold(names, repoName)
	}
}

func runSkillsSync(cmd *cobra.Command, args []string) error {
	if skillsOrg != "" {
		if skillsSyncDir != "" {
			return fmt.Errorf("--dir doesn't apply to --org: team skills go in the repo's .claude/skills")
		}
		format, _ := cmd.Flags().GetString("format")
		return runTeamSkillsPull(skillsOrg, skillsRepo, installOptions{
			force: skillsInstallForce,
			askOverwrite: func(name string) bool {
				return confirm(fmt.Sprintf("%s has local modifications — overwrite?", name))
			},
			out: cmd.OutOrStderr(),
		}, format == "json")
	}
	if skillsRepo != "" || skillsInstallForce {
		return fmt.Errorf("--repo and --force need --org")
	}
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	// Determine the global commands directory (~/.claude/commands/ or --dir override)
	globalDir := skillsSyncDir
	if globalDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("failed to determine home directory: %w", err)
		}
		globalDir = filepath.Join(home, ".claude", "commands")
	}

	// Detect git root for project-scoped skill routing (.claude/commands/ in repo)
	cwd, _ := os.Getwd()
	gitRoot := detectGitRoot(cwd)
	fromOtherRepo := otherRepoSkills(cwd)

	apiClient := client.NewClient(cfg, Version)

	// Fetch all approved skills (global + project)
	resp := apiClient.GetSkills("true", "", 100, "")
	if !resp.Success {
		return fmt.Errorf("failed to fetch approved skills: %s", resp.Error)
	}

	skillsList, ok := resp.Data["skills"].([]interface{})
	if !ok || len(skillsList) == 0 {
		fmt.Println("No approved skills to sync.")
		fmt.Println()
		fmt.Println("To get started:")
		fmt.Println("  1. Run 'promptconduit skills generate' to detect skills from your usage")
		fmt.Println("  2. Approve the ones you want: promptconduit skills approve <name>")
		fmt.Println("  3. Run 'promptconduit skills sync' again")
		return nil
	}

	synced := 0
	skipped := 0
	failed := 0

	fmt.Printf("Syncing %d approved skills...\n\n", len(skillsList))

	for _, s := range skillsList {
		skill, ok := s.(map[string]interface{})
		if !ok {
			continue
		}

		id, _ := skill["id"].(string)
		name, _ := skill["name"].(string)
		repoName, _ := skill["repo_name"].(string)

		if id == "" || name == "" {
			continue
		}

		// Another repo's skill has no place in this one: sync it from there.
		if fromOtherRepo(repoName) {
			fmt.Printf("  [SKIP] /%s: belongs to %s, run this in that repo\n", name, repoName)
			skipped++
			continue
		}

		// Route: project skills → .claude/commands/ at git root; global → ~/.claude/commands/
		targetDir := globalDir
		if repoName != "" && gitRoot != "" {
			targetDir = filepath.Join(gitRoot, ".claude", "commands")
		}

		if err := os.MkdirAll(targetDir, 0755); err != nil {
			fmt.Printf("  [FAIL] %s: failed to create directory %s: %v\n", name, targetDir, err)
			failed++
			continue
		}

		// Fetch the formatted command file
		content, err := apiClient.GetSkillCommandFile(id)
		if err != nil {
			fmt.Printf("  [FAIL] %s: %v\n", name, err)
			failed++
			continue
		}

		filename := filepath.Join(targetDir, name+".md")
		if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
			fmt.Printf("  [FAIL] %s: failed to write file: %v\n", name, err)
			failed++
			continue
		}

		scope := "global"
		if repoName != "" {
			scope = repoName
		}
		fmt.Printf("  [OK]   /%s (%s) → %s\n", name, scope, filename)
		synced++
	}

	fmt.Printf("\n%d synced, %d skipped, %d failed\n", synced, skipped, failed)

	if synced > 0 {
		fmt.Printf("\nSkills installed! Use them in Claude Code with /<skill-name>\n")
		if gitRoot != "" {
			fmt.Printf("Project skills: %s\n", filepath.Join(gitRoot, ".claude", "commands"))
		}
		fmt.Printf("Global skills:  %s\n", globalDir)
	}

	if failed > 0 {
		return fmt.Errorf("%d skill(s) failed to sync", failed)
	}

	return nil
}

// detectGitRoot walks up from dir to find the git repository root.
// Returns empty string if not in a git repo.
func detectGitRoot(dir string) string {
	if dir == "" {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func runSkillsPatterns(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	// Auto-detect repo from working directory only when --repo was not explicitly set.
	// Explicitly passing --repo "" means "global" (no project scope).
	repoFlag := cmd.Flags().Lookup("repo")
	repo := skillsRepo
	if !repoFlag.Changed {
		cwd, err := os.Getwd()
		if err == nil {
			repo = git.GetRepoName(cwd)
		}
	}

	format, _ := cmd.Flags().GetString("format")
	progress := skillsProgress(cmd, format)
	if repo != "" {
		_, _ = fmt.Fprintf(progress, "Analyzing prompt history for %q...\n", repo)
	} else {
		_, _ = fmt.Fprintln(progress, "Analyzing your prompt history for recurring patterns...")
	}
	_, _ = fmt.Fprintln(progress)

	apiClient := client.NewClient(cfg, Version)
	resp := apiClient.GetSkillPatterns(repo)

	if !resp.Success {
		return fmt.Errorf("failed to get patterns: %s", resp.Error)
	}

	if format == "json" {
		return outputJSON(resp.Data)
	}

	return outputPromptPatterns(resp.Data)
}

// ============================================================================
// OUTPUT FORMATTERS
// ============================================================================

func outputSkillsList(data map[string]interface{}) error {
	skills, _ := data["skills"].([]interface{})
	total, _ := data["total"].(float64)

	fmt.Println("Skills")
	fmt.Println(strings.Repeat("=", 60))
	fmt.Println()

	if len(skills) == 0 {
		fmt.Println("No skills found.")
		fmt.Println()
		fmt.Println("Run 'promptconduit skills generate' to detect skills from your usage patterns.")
		return nil
	}

	for _, s := range skills {
		skill, ok := s.(map[string]interface{})
		if !ok {
			continue
		}

		id, _ := skill["id"].(string)
		name, _ := skill["name"].(string)
		displayName, _ := skill["display_name"].(string)
		description, _ := skill["description"].(string)
		skillType, _ := skill["skill_type"].(string)
		confidence, _ := skill["confidence"].(float64)
		isApproved := skill["is_approved"]

		// Approval status indicator
		status := "[pending]"
		if isApproved == true || isApproved == float64(1) {
			status = "[approved]"
		} else if isApproved == false || isApproved == float64(0) {
			status = "[rejected]"
		}

		// Show short ID (first 8 chars) so users can disambiguate when
		// multiple skills share a name. Full UUID is in --format json.
		shortID := id
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		fmt.Printf("%-8s  /%s  %s  %s  %.0f%%\n", shortID, name, skillType, status, confidence*100)
		if displayName != "" && displayName != name {
			fmt.Printf("          %s\n", displayName)
		}
		if description != "" {
			fmt.Printf("          %s\n", description)
		}
		printSkillHealth(skill, "          ")
		printEvidence(skill, "          ")
		fmt.Println()
	}

	if total > float64(len(skills)) {
		fmt.Printf("Showing %d of %.0f skills\n", len(skills), total)
	}

	outdated := 0
	for _, s := range skills {
		if m, ok := s.(map[string]interface{}); ok && skillOutdated(m) {
			outdated++
		}
	}
	if outdated > 0 {
		fmt.Printf("%d may be outdated: update the skill, or 'promptconduit skills retire <name>' / 'promptconduit skills keep <name>'.\n", outdated)
	}
	fmt.Println("Approve with 'promptconduit skills approve <name>', then 'promptconduit skills install <name>' (or ask your agent).")
	return nil
}

func outputSkillsGenerated(data map[string]interface{}) error {
	skills, _ := data["skills"].([]interface{})
	convCount, _ := data["conversationCount"].(float64)
	fromCache, _ := data["fromCache"].(bool)

	fmt.Println("Skill Detection Results")
	fmt.Println(strings.Repeat("=", 60))
	fmt.Println()

	if fromCache {
		fmt.Println("(Returned from cache — use --force to re-analyze)")
		fmt.Println()
	} else if convCount > 0 {
		fmt.Printf("Analyzed %.0f conversations\n\n", convCount)
	}

	if len(skills) == 0 {
		fmt.Println("No skills detected.")
		fmt.Println()
		fmt.Println("Tips:")
		fmt.Println("  • Sync more transcripts: promptconduit sync")
		fmt.Println("  • More sessions improve detection accuracy")
		return nil
	}

	fmt.Printf("Detected %d skills:\n\n", len(skills))

	for _, s := range skills {
		skill, ok := s.(map[string]interface{})
		if !ok {
			continue
		}

		name, _ := skill["name"].(string)
		displayName, _ := skill["display_name"].(string)
		description, _ := skill["description"].(string)
		skillType, _ := skill["skill_type"].(string)
		confidence, _ := skill["confidence"].(float64)
		triggerPattern, _ := skill["trigger_pattern"].(string)

		fmt.Printf("  /%s  (%s, %.0f%% confidence)\n", name, skillType, confidence*100)
		if displayName != "" {
			fmt.Printf("  %s\n", displayName)
		}
		if description != "" {
			fmt.Printf("  %s\n", description)
		}
		if triggerPattern != "" {
			fmt.Printf("  Triggers: %s\n", truncateString(triggerPattern, 80))
		}
		printEvidence(skill, "  ")
		fmt.Println()
	}

	fmt.Println("Next steps:")
	fmt.Println("  1. Review and approve skills at promptconduit.dev/skills")
	fmt.Println("  2. Run 'promptconduit skills sync' to install approved skills")
	return nil
}

func outputPromptPatterns(data map[string]interface{}) error {
	clusters, _ := data["clusters"].([]interface{})
	totalPrompts, _ := data["totalPromptsAnalyzed"].(float64)
	analysisNotes, _ := data["analysisNotes"].(string)
	available, _ := data["available"].(bool)

	fmt.Println("Prompt Patterns")
	fmt.Println(strings.Repeat("=", 60))
	fmt.Println()

	if !available {
		fmt.Println("Prompt pattern analysis is not available.")
		fmt.Println("The Anthropic API key must be configured on the platform.")
		return nil
	}

	if totalPrompts > 0 {
		fmt.Printf("Analyzed %.0f prompts\n\n", totalPrompts)
	}

	if len(clusters) == 0 {
		fmt.Println("No recurring patterns detected yet.")
		fmt.Println()
		fmt.Println("Patterns emerge after using your AI assistant more.")
		fmt.Println("Sync transcripts and try again: promptconduit sync")
		return nil
	}

	fmt.Printf("Found %d recurring patterns:\n\n", len(clusters))

	for i, cl := range clusters {
		cluster, ok := cl.(map[string]interface{})
		if !ok {
			continue
		}

		theme, _ := cluster["theme"].(string)
		frequency, _ := cluster["frequency"].(float64)
		description, _ := cluster["description"].(string)
		suggestedType, _ := cluster["suggestedSkillType"].(string)
		examples, _ := cluster["examplePrompts"].([]interface{})

		fmt.Printf("%d. %s (%.0fx, suggested: %s)\n", i+1, theme, frequency, suggestedType)
		if description != "" {
			fmt.Printf("   %s\n", description)
		}
		if !printEvidence(cluster, "   ") && len(examples) > 0 {
			for _, ex := range examples {
				if exStr, ok := ex.(string); ok {
					fmt.Printf("   • \"%s\"\n", truncateString(exStr, 70))
				}
			}
		}
		fmt.Println()
	}

	if analysisNotes != "" {
		fmt.Printf("Note: %s\n\n", analysisNotes)
	}

	fmt.Println("Run 'promptconduit skills generate' to turn these patterns into skills.")
	return nil
}

func truncateString(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}

// printEvidence prints the verbatim excerpts behind a pattern or skill and
// when it was last verified. It reads both the pattern shape (evidence,
// lastVerifiedAt) and the skill shape (evidence, last_verified_at). It
// reports whether there was any evidence to print.
func printEvidence(item map[string]interface{}, indent string) bool {
	verified, _ := item["lastVerifiedAt"].(string)
	if verified == "" {
		verified, _ = item["last_verified_at"].(string)
	}
	list, _ := item["evidence"].([]interface{})
	if len(list) == 0 {
		if verified != "" {
			fmt.Printf("%sEvidence: none kept (verified %s)\n", indent, shortDate(verified))
		}
		return false
	}
	if verified != "" {
		fmt.Printf("%sEvidence (verified %s):\n", indent, shortDate(verified))
	} else {
		fmt.Printf("%sEvidence:\n", indent)
	}
	for _, raw := range list {
		e, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		at, _ := e["at"].(string)
		when := ""
		if at != "" {
			when = " (" + shortDate(at) + ")"
		}
		if prompt, _ := e["prompt"].(string); prompt != "" {
			fmt.Printf("%s  • \"%s\"%s\n", indent, truncateString(prompt, 90), when)
			continue
		}
		failed, _ := e["failedCommand"].(string)
		fix, _ := e["fixCommand"].(string)
		if failed == "" && fix == "" {
			continue
		}
		fmt.Printf("%s  • failed: %s%s\n", indent, truncateString(failed, 90), when)
		if msg, _ := e["error"].(string); msg != "" {
			fmt.Printf("%s    error:  %s\n", indent, truncateString(msg, 90))
		}
		fmt.Printf("%s    worked: %s\n", indent, truncateString(fix, 90))
	}
	return true
}

// shortDate trims an ISO timestamp to its date; other strings pass through.
func shortDate(ts string) string {
	if len(ts) >= 10 && ts[4] == '-' && ts[7] == '-' {
		return ts[:10]
	}
	return ts
}
