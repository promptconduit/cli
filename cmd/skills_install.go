package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	skillspkg "github.com/promptconduit/cli/internal/skills"
	"github.com/spf13/cobra"
)

// Flags. Reused state variables would collide with cmd/skills.go, so these
// are install/uninstall/delete-specific.
var (
	skillsInstallAll     bool
	skillsInstallScope   string
	skillsInstallForce   bool
	skillsUninstallAll   bool
	skillsUninstallForce bool
	skillsDeleteYes      bool
)

// Exit codes the commands can return through cobra. We surface them via
// fmt.Errorf — main.go currently exits 1 on any RunE error; richer exit
// codes would require a wrapper around Execute(). Out of scope for Phase 1.

// ============================================================================
// install
// ============================================================================

var skillsInstallCmd = &cobra.Command{
	Use:   "install [name|uuid]",
	Short: "Install a skill into .claude/skills/<name>/SKILL.md",
	Long: `Download a skill from the platform and write it to the Claude Code
skills directory. Tracks the install in a local manifest so it can be
safely uninstalled later.

Inside a repo, --all skips skills that belong to another repo: run it there,
or pass --scope global to install every approved skill in ~/.claude/skills.

The argument is matched as a UUID first, falling back to skill name. If
multiple skills share the same name (common after re-running 'generate'),
the command errors with each candidate's UUID so you can disambiguate.

If PromptConduit is set up in Pi (its Pi package, or install pi), the skill is also linked into
.agents/skills/<name>, where Pi finds it as /skill:<name>.

With --org, installs the team's bundle for this checkout's repo instead:
every teammate's approved skills for the repo, merged, written as
.claude/skills/INDEX.md plus one .claude/skills/<name>/SKILL.md per skill.
Team skills that have left the bundle are removed unless you edited them.

Examples:
  promptconduit skills install --org acme
  promptconduit skills install --org acme --repo api
  promptconduit skills install shipping-features
  promptconduit skills install shipping-features --scope project
  promptconduit skills install cc9f1eff-487c-4ff6-b542-5814ba815d45
  promptconduit skills install --all
  promptconduit skills install shipping-features --force   # overwrite local edits`,
	RunE: runSkillsInstall,
}

// ============================================================================
// uninstall
// ============================================================================

var skillsUninstallCmd = &cobra.Command{
	Use:   "uninstall [name]",
	Short: "Remove a previously installed skill",
	Long: `Remove a skill that was installed via 'promptconduit skills install'.

Refuses if the file on disk has been modified since install (sha mismatch),
unless --force is given. Skills not tracked by the local manifest are
never touched. The link made for Pi goes with the skill.

Examples:
  promptconduit skills uninstall shipping-features
  promptconduit skills uninstall --all
  promptconduit skills uninstall shipping-features --force`,
	RunE: runSkillsUninstall,
}

// ============================================================================
// approve / reject  (server-side state via PATCH /v1/skills/:id)
// ============================================================================

var skillsApproveCmd = &cobra.Command{
	Use:   "approve [name|uuid]",
	Short: "Mark a skill as approved on the platform (the Ready tab)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runApproveOrReject(args[0], true)
	},
}

var skillsRejectCmd = &cobra.Command{
	Use:   "reject [name|uuid]",
	Short: "Mark a skill as rejected on the platform (the Removed tab)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runApproveOrReject(args[0], false)
	},
}

// ============================================================================
// delete  (soft-delete via DELETE /v1/skills/:id)
// ============================================================================

var skillsDeleteCmd = &cobra.Command{
	Use:   "delete [name|uuid]",
	Short: "Soft-delete a skill on the platform (hidden from listings)",
	Long: `Soft-delete a skill so it no longer appears in skill listings.

The row stays in the platform DB for audit; deletion is reversible by
the platform team if needed. Use this to clean up duplicates created by
re-running 'skills generate', or to permanently remove a skill you've
already rejected. Copies installed on this machine are removed too, except
a SKILL.md you edited.

Refuses unless you confirm at the prompt or pass --yes. On non-TTY
(scripts, CI) --yes is required.

Examples:
  promptconduit skills delete git-feature-workflow
  promptconduit skills delete 15686eb6-52d5-443e-9d0e-86e4b3e9cc53 --yes`,
	Args: cobra.ExactArgs(1),
	RunE: runSkillsDelete,
}

func runSkillsDelete(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return errors.New(`API key not configured. Run: promptconduit login`)
	}
	apiClient := client.NewClient(cfg, Version)

	skill, err := resolveSkill(apiClient, args[0])
	if err != nil {
		return err
	}
	id, _ := skill["id"].(string)
	name, _ := skill["name"].(string)
	if id == "" {
		return fmt.Errorf("skill %q has no id", args[0])
	}

	if !skillsDeleteYes {
		if !stdinIsTerminal() {
			return fmt.Errorf("refusing to delete %s without --yes (non-interactive stdin)", name)
		}
		if !confirmDefaultNo(fmt.Sprintf("Soft-delete skill %s (%s)?", name, id)) {
			cmd.Println("Aborted.")
			return nil
		}
	}

	resp := apiClient.DeleteSkill(id)
	if !resp.Success {
		return fmt.Errorf("delete %s: %s", name, resp.Error)
	}
	cmd.Printf("Deleted %s (%s)\n", name, id)
	reportRemovedSkill(cmd.OutOrStderr(), id)
	return nil
}

// ============================================================================
// implementations
// ============================================================================

func runSkillsInstall(cmd *cobra.Command, args []string) error {
	if skillsOrg != "" {
		if skillsInstallAll || len(args) > 0 {
			return errors.New("--org installs the team's whole bundle for the repo: drop the skill name and --all")
		}
		return runTeamSkillsPull(skillsOrg, skillsRepo, installOptions{
			scope: skillsInstallScope,
			force: skillsInstallForce,
			askOverwrite: func(name string) bool {
				return confirm(fmt.Sprintf("%s has local modifications — overwrite?", name))
			},
			out: cmd.OutOrStderr(),
		}, false)
	}
	if skillsRepo != "" {
		return errors.New("--repo needs --org")
	}
	if skillsInstallAll && len(args) > 0 {
		return errors.New("--all is mutually exclusive with a positional skill name")
	}
	if !skillsInstallAll && len(args) != 1 {
		return errors.New("expected a skill name or --all")
	}

	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return errors.New(`API key not configured. Run: promptconduit login`)
	}

	apiClient := client.NewClient(cfg, Version)

	manifest, err := skillspkg.Load(client.ConfigDir())
	if err != nil {
		return fmt.Errorf("load manifest: %w", err)
	}

	// Resolve which skills to install: either the named one, or every
	// approved skill on the server.
	var targets []map[string]interface{}
	if skillsInstallAll {
		resp := apiClient.GetSkills("true", "", 100, "")
		if !resp.Success {
			return fmt.Errorf("fetch approved skills: %s", resp.Error)
		}
		list, _ := resp.Data["skills"].([]interface{})
		for _, s := range list {
			if m, ok := s.(map[string]interface{}); ok {
				targets = append(targets, m)
			}
		}
		if len(targets) == 0 {
			cmd.Println("No approved skills to install.")
			return nil
		}
	} else {
		// args[0] may be a skill name or a UUID. resolveSkill auto-detects
		// and errors loudly on ambiguous names. The resolved skill's name
		// is re-validated by installOne before any filesystem operation.
		skill, err := resolveSkill(apiClient, args[0])
		if err != nil {
			return err
		}
		targets = []map[string]interface{}{skill}
	}

	// Another repo's skill has no place in this one. A skill asked for by name
	// is installed wherever the user is.
	skipOther := func(string) bool { return false }
	if skillsInstallAll && skillsInstallScope != string(skillspkg.ScopeGlobal) {
		cwd, _ := os.Getwd()
		skipOther = otherRepoSkills(cwd)
	}

	installed, skipped, failed := 0, 0, 0
	for _, skill := range targets {
		name, _ := skill["name"].(string)
		if repoName, _ := skill["repo_name"].(string); skipOther(repoName) {
			cmd.Printf("  [SKIP] %s — belongs to %s, run this in that repo\n", name, repoName)
			skipped++
			continue
		}
		switch err := installOne(cmd, apiClient, manifest, skill); {
		case err == nil:
			installed++
		case errors.Is(err, errAlreadyCurrent):
			cmd.Printf("  [SKIP] %s — already up to date\n", name)
			skipped++
		case errors.Is(err, errAbortLocalChanges):
			cmd.Printf("  [SKIP] %s — local modifications, use --force to overwrite\n", name)
			skipped++
		default:
			cmd.Printf("  [FAIL] %s: %v\n", name, err)
			failed++
		}
	}

	// Persist whatever we managed to record. Each installOne already
	// updates the in-memory manifest; we save once at the end so a
	// crash mid-batch doesn't leave a half-recorded state.
	if err := skillspkg.Save(client.ConfigDir(), manifest); err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}

	cmd.Printf("\n%d installed, %d skipped, %d failed\n", installed, skipped, failed)
	if failed > 0 {
		return fmt.Errorf("%d skill(s) failed to install", failed)
	}
	return nil
}

// Sentinel errors for non-fatal install outcomes that the loop above
// presents differently from real failures.
var (
	errAlreadyCurrent    = errors.New("already up to date")
	errAbortLocalChanges = errors.New("local modifications present")
)

// installOptions says where and how a skill is written. The CLI fills it
// from flags and may prompt; the MCP tools fill it from their arguments and
// never prompt, so a drifted file is reported instead of overwritten.
type installOptions struct {
	cwd   string // working directory for scope detection (default os.Getwd)
	scope string // "", "project" or "global"
	force bool   // overwrite local edits without asking
	// askOverwrite is consulted when !force and the file on disk was edited
	// since install. nil means refuse.
	askOverwrite func(name string) bool
	out          io.Writer // progress line per skill; nil for none
	// note receives what the user should know about a skill that did install
	// (Pi can't see it). nil prints it to out.
	note func(msg string)
}

func (o installOptions) say(msg string) {
	switch {
	case msg == "":
	case o.note != nil:
		o.note(msg)
	case o.out != nil:
		_, _ = fmt.Fprintf(o.out, "  [NOTE] %s\n", msg)
	}
}

func installOne(cmd *cobra.Command, apiClient *client.Client, manifest *skillspkg.Manifest, skill map[string]interface{}) error {
	_, err := installSkill(apiClient, manifest, skill, installOptions{
		scope: skillsInstallScope,
		force: skillsInstallForce,
		askOverwrite: func(name string) bool {
			return confirm(fmt.Sprintf("%s has local modifications — overwrite?", name))
		},
		out: cmd.OutOrStderr(),
	})
	return err
}

// installSkill writes one skill's SKILL.md and records it in the manifest.
// It returns the path written. errAlreadyCurrent and errAbortLocalChanges
// are the two non-fatal outcomes.
func installSkill(apiClient *client.Client, manifest *skillspkg.Manifest, skill map[string]interface{}, opts installOptions) (string, error) {
	id, _ := skill["id"].(string)
	name, _ := skill["name"].(string)
	repoName, _ := skill["repo_name"].(string)
	if id == "" || name == "" {
		return "", errors.New("skill record missing id or name")
	}
	if err := skillspkg.ValidateName(name); err != nil {
		return "", err
	}

	cwd := opts.cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	scope, base, err := skillspkg.ResolveScope(repoName, opts.scope, cwd)
	if err != nil {
		return "", err
	}

	// Fetch the canonical SKILL.md body from the platform.
	content, err := apiClient.GetSkillCommandFile(id)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	platformSHA := skillspkg.HashContent([]byte(content))

	target := skillspkg.SkillFile(base, name)

	// Idempotency check: if we already track this skill at the same sha,
	// the file on disk almost certainly hasn't drifted — fast no-op.
	recordedSHA := manifest.RecordedSHA(target)
	if owner, _ := manifest.Owner(target); owner == id && recordedSHA == platformSHA && fileExistsAtSha(target, platformSHA) {
		opts.say(ensurePiLink(manifest, id, name, target))
		return target, errAlreadyCurrent
	}
	// A file we didn't write (hand-made, or edited since install) is never
	// replaced silently: refuse unless forced or the caller can ask.
	if !opts.force && fileExists(target) {
		diskSHA, _ := skillspkg.HashFile(target)
		known := diskSHA == platformSHA || diskSHA == recordedSHA
		if diskSHA != "" && !known {
			if opts.askOverwrite == nil || !opts.askOverwrite(name) {
				return target, errAbortLocalChanges
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", fmt.Errorf("create skill dir: %w", err)
	}
	if err := writeAtomic(target, []byte(content)); err != nil {
		return "", fmt.Errorf("write SKILL.md: %w", err)
	}

	manifest.Add(skillspkg.Entry{
		ID:             id,
		Name:           name,
		Scope:          scope,
		InstalledAt:    time.Now().UTC(),
		PlatformSHA256: platformSHA,
		Files: []skillspkg.File{
			{Path: target, SHA256: platformSHA},
		},
	})

	if opts.out != nil {
		_, _ = fmt.Fprintf(opts.out, "  [OK]   %s → %s\n", name, target)
	}
	opts.say(ensurePiLink(manifest, id, name, target))
	return target, nil
}

func runSkillsUninstall(cmd *cobra.Command, args []string) error {
	if skillsUninstallAll && len(args) > 0 {
		return errors.New("--all is mutually exclusive with a positional skill name")
	}
	if !skillsUninstallAll && len(args) != 1 {
		return errors.New("expected a skill name or --all")
	}

	manifest, err := skillspkg.Load(client.ConfigDir())
	if err != nil {
		return fmt.Errorf("load manifest: %w", err)
	}

	var names []string
	if skillsUninstallAll {
		seen := map[string]bool{}
		for _, e := range manifest.Skills {
			if !seen[e.Name] {
				seen[e.Name] = true
				names = append(names, e.Name)
			}
		}
		if len(names) == 0 {
			cmd.Println("No PromptConduit-installed skills to uninstall.")
			return nil
		}
	} else {
		names = []string{args[0]}
	}

	removed, skipped, failed := 0, 0, 0
	for _, name := range names {
		switch err := uninstallOne(cmd, manifest, name); {
		case err == nil:
			removed++
		case errors.Is(err, errNotTracked):
			cmd.Printf("  [SKIP] %s — not tracked by promptconduit\n", name)
			skipped++
		case errors.Is(err, errAbortLocalChanges):
			cmd.Printf("  [SKIP] %s — local modifications, use --force\n", name)
			skipped++
		default:
			cmd.Printf("  [FAIL] %s: %v\n", name, err)
			failed++
		}
	}

	if err := skillspkg.Save(client.ConfigDir(), manifest); err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}

	cmd.Printf("\n%d removed, %d skipped, %d failed\n", removed, skipped, failed)
	if failed > 0 {
		return fmt.Errorf("%d skill(s) failed to uninstall", failed)
	}
	return nil
}

var errNotTracked = errors.New("not tracked by manifest")

func uninstallOne(cmd *cobra.Command, manifest *skillspkg.Manifest, name string) error {
	entries := manifest.Entries(func(e skillspkg.Entry) bool { return e.Name == name })
	if len(entries) == 0 {
		return errNotTracked
	}
	var edited bool
	for _, e := range entries {
		_, kept, err := removeSkillFiles(manifest, e, "", skillsUninstallForce)
		if err != nil {
			return err
		}
		edited = edited || len(kept) > 0
	}
	if edited {
		return errAbortLocalChanges
	}
	cmd.Printf("  [OK]   %s\n", name)
	return nil
}

func runApproveOrReject(identifier string, approve bool) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return errors.New(`API key not configured. Run: promptconduit login`)
	}
	apiClient := client.NewClient(cfg, Version)
	skill, err := resolveSkill(apiClient, identifier)
	if err != nil {
		return err
	}
	id, _ := skill["id"].(string)
	if id == "" {
		return fmt.Errorf("skill %q has no id", identifier)
	}
	resp := apiClient.ApproveSkill(id, approve)
	if !resp.Success {
		verb := "approve"
		if !approve {
			verb = "reject"
		}
		return fmt.Errorf("%s %s: %s", verb, identifier, resp.Error)
	}
	verb := "approved"
	if !approve {
		verb = "rejected"
	}
	// Show the resolved name in the success line, which is friendlier than
	// echoing a UUID back at the user when they passed one.
	resolvedName, _ := skill["name"].(string)
	if resolvedName == "" {
		resolvedName = identifier
	}
	fmt.Printf("%s %s\n", verb, resolvedName)
	return nil
}

// ============================================================================
// helpers
// ============================================================================

// uuidRule matches the canonical 8-4-4-4-12 hex UUID form. Looser checks
// (e.g. just "is it 36 chars with 4 dashes") would catch typos but also
// accept garbage; we deliberately require well-formed UUIDs so a typo on
// a skill name doesn't get silently routed through the ID path.
var uuidRule = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// resolveSkill turns a user-provided identifier (UUID or skill name)
// into a single skill record from the platform. Ambiguous names produce
// a structured error listing all candidate IDs so the caller can re-run
// with a UUID.
//
// Cheap to call (one HTTP round trip in either branch): GET /v1/skills/:id
// for UUIDs, GET /v1/skills?limit=100 + client-side filter for names.
func resolveSkill(c *client.Client, identifier string) (map[string]interface{}, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, errors.New("empty skill identifier")
	}

	if uuidRule.MatchString(strings.ToLower(identifier)) {
		resp := c.GetSkill(identifier)
		if !resp.Success {
			if resp.StatusCode == 404 {
				return nil, fmt.Errorf("skill id %s not found on the platform", identifier)
			}
			return nil, fmt.Errorf("fetch skill %s: %s", identifier, resp.Error)
		}
		// /v1/skills/:id may wrap the row under "skill" or return it
		// directly — accept either shape.
		if inner, ok := resp.Data["skill"].(map[string]interface{}); ok {
			return inner, nil
		}
		return resp.Data, nil
	}

	resp := c.GetSkills("", "", 100, "")
	if !resp.Success {
		return nil, fmt.Errorf("list skills: %s", resp.Error)
	}
	list, _ := resp.Data["skills"].([]interface{})
	var matches []map[string]interface{}
	for _, s := range list {
		m, ok := s.(map[string]interface{})
		if !ok {
			continue
		}
		if n, _ := m["name"].(string); n == identifier {
			matches = append(matches, m)
		}
	}

	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("skill %q not found on the platform", identifier)
	case 1:
		return matches[0], nil
	default:
		return nil, ambiguityError(identifier, matches)
	}
}

// ambiguityError formats a multi-match name lookup into actionable text:
// the user gets each candidate's UUID + a hint about repo scope and
// approval state so they can re-run with the right ID.
func ambiguityError(name string, matches []map[string]interface{}) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%d skills named %q exist — re-run with the UUID instead of the name:\n", len(matches), name)
	for _, m := range matches {
		id, _ := m["id"].(string)
		repo, _ := m["repo_name"].(string)
		conf, _ := m["confidence"].(float64)
		scope := "global"
		if repo != "" {
			scope = "repo=" + repo
		}
		approved := "new"
		switch v := m["is_approved"].(type) {
		case bool:
			if v {
				approved = "ready"
			} else {
				approved = "removed"
			}
		}
		fmt.Fprintf(&b, "  %s  %s  conf=%.0f%%  %s\n", id, scope, conf*100, approved)
	}
	return errors.New(strings.TrimRight(b.String(), "\n"))
}

// writeAtomic writes data to path via tempfile + rename in the same dir.
// Same pattern as internal/skills/manifest.go's Save, but for arbitrary
// content. Same dir is important for atomic rename across filesystems.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pc-skill-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Ensure 0644 explicitly — CreateTemp gives 0600.
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func fileExistsAtSha(path, want string) bool {
	got, err := skillspkg.HashFile(path)
	return err == nil && got == want
}

// removeEmptyDir removes dir only if it's empty. Used to keep
// ~/.claude/skills/<name>/ from lingering after we remove its SKILL.md.
func removeEmptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return nil
	}
	return os.Remove(dir)
}

// confirm prompts the user [Y/n]. Defaults to Y. On non-TTY (CI, piped
// input) it returns false so the install/uninstall is treated as
// "needs --force" rather than silently overwriting.
func confirm(prompt string) bool {
	return ask(prompt, true)
}

// confirmDefaultNo is confirm for destructive actions: Enter means no.
func confirmDefaultNo(prompt string) bool {
	return ask(prompt, false)
}

func ask(prompt string, defaultYes bool) bool {
	if !stdinIsTerminal() {
		return false
	}
	choices := "[y/N]"
	if defaultYes {
		choices = "[Y/n]"
	}
	// The question goes to stderr so stdout stays clean when piped.
	fmt.Fprintf(os.Stderr, "%s %s ", prompt, choices)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	answer := strings.TrimSpace(strings.ToLower(line))
	if answer == "" {
		return defaultYes && err == nil
	}
	return answer == "y" || answer == "yes"
}

// stdinIsTerminal reports whether we may prompt: stdin is a terminal and
// --no-input is not set (see canPrompt). Declared as a var so tests can
// override the result without trying to fake a real terminal handle.
var stdinIsTerminal = canPrompt
