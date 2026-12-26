package cmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/envelope"
	"github.com/promptconduit/cli/internal/extension"
	"github.com/spf13/cobra"
)

var installCmd = &cobra.Command{
	Use:   "install [tool...]",
	Short: "Set up PromptConduit for one or more AI tools",
	Long: `Set up PromptConduit hooks for your AI coding assistants.

Run with no arguments to pick interactively, or name one or more tools:
  promptconduit install                      # interactive multi-select
  promptconduit install cursor               # a single tool
  promptconduit install cursor claude-code   # several at once
  promptconduit install all                  # every supported tool

Supported tools:
  - claude-code: Claude Code CLI            (~/.claude/settings.json)
  - cursor:      Cursor IDE                 (~/.cursor/hooks.json)

Experimental tools (need --experimental; hooks install and capture events,
but cost tracking and the dashboard aren't verified for them yet):
  - gemini-cli:  Gemini CLI                 (~/.gemini/settings.json; also accepts "gemini")
  - codex:       OpenAI Codex CLI           (~/.codex/hooks.json)
  - copilot:     GitHub Copilot CLI         (~/.copilot/hooks/promptconduit.json)
  - grok:        Grok Build (xAI)           (~/.grok/hooks/promptconduit.json; also accepts "grok-build")
  - pi:          Pi                         (~/.pi/agent/extensions/promptconduit.ts)

Pi is different: it gets shared memory, the MCP server and cost read from Pi's
own session files. When you are signed in, its sessions are uploaded when Pi goes
idle.

  promptconduit install codex --experimental # one experimental tool
  promptconduit install all --experimental   # supported + experimental

Claude Code, Cursor, Gemini CLI and Pi also get the PromptConduit MCP server, so
your agent can answer cost and budget questions itself (skip with --no-mcp).

The hooks capture events locally and realtime cost tracking works immediately.
This is the Free tier: 100% local — every event is captured to
~/.promptconduit/events.jsonl and nothing is sent anywhere. Sign in
(promptconduit login) only if you also want to sync events to
the PromptConduit platform. To stay local-only even after signing in, pass
--local-only.`,
	Args: cobra.ArbitraryArgs,
	RunE: runInstall,
}

// installLocalOnly opts the install into Free / local-only mode: events are
// captured to the local event log but never sent to the cloud.
var installLocalOnly bool

// installNoExtension skips sideloading the bundled cost status-bar extension
// into the editor (Cursor) during install.
var installNoExtension bool

// installNoMCP skips registering the PromptConduit MCP server with the tool
// (and stops the post-upgrade reconcile from adding it later).
var installNoMCP bool

// allowExperimental opts into the experimental tools (shared by install and
// init). Without it, "all", the pickers and init's defaults cover only the
// supported tools, and naming an experimental tool is an error.
var allowExperimental bool

const experimentalFlagHelp = "Also offer experimental tools (Gemini CLI, Codex, Copilot, Grok Build, Pi)"

func init() {
	installCmd.Flags().BoolVar(&allowExperimental, "experimental", false, experimentalFlagHelp)
	installCmd.Flags().BoolVar(&installNoMCP, "no-mcp", false,
		"Don't register the PromptConduit MCP server (Claude Code, Cursor, Gemini CLI, Pi)")
	installCmd.Flags().BoolVar(&installLocalOnly, "local-only", false,
		"Free / local-only mode: capture events locally, never send to the cloud")
	installCmd.Flags().BoolVar(&installNoExtension, "no-extension", false,
		"Don't sideload the bundled cost status-bar editor extension (Cursor)")
}

// installCostExtension sideloads the bundled PromptConduit cost extension into
// the given editor. Best-effort and non-fatal: the hook install has already
// succeeded by the time this runs, so any problem only prints a hint and never
// fails the overall install. Skipped entirely with --no-extension.
func installCostExtension(e extension.Editor) {
	if installNoExtension {
		return
	}
	res, err := extension.Install(e)
	switch {
	case err != nil:
		fmt.Printf("• Couldn't auto-install the cost extension into %s: %v\n", e.Name, err)
		fmt.Printf("  Install it later with `promptconduit install cursor`, or run `promptconduit cost` for the current session.\n")
		fmt.Println()
	case res.Installed:
		fmt.Printf("✓ Installed the cost status-bar extension into %s (v%s)\n", e.Name, res.Version)
		fmt.Println("  Live request/session cost shows in the status bar — click it for the full breakdown.")
		fmt.Println()
	case res.SkippedReason != "":
		fmt.Printf("• %s not detected — skipped the cost status-bar extension.\n", e.Name)
		fmt.Printf("  In %s, run \"Shell Command: Install '%s' command in PATH\", then re-run `promptconduit install cursor`.\n", e.Name, e.Command)
		fmt.Println()
	}
}

type installableTool struct {
	name, label string
	// experimental tools install real hooks, but nothing verifies their
	// payloads end to end (no platform adapter for codex/copilot, no live
	// test for any of them), so they stay opt-in behind --experimental.
	experimental bool
}

// installableTools is the ordered set offered in the interactive picker.
// Supported tools come first so their picker numbers stay stable.
var installableTools = []installableTool{
	{"claude-code", "Claude Code", false},
	{"cursor", "Cursor", false},
	{"gemini-cli", "Gemini CLI", true},
	{"codex", "OpenAI Codex", true},
	{"copilot", "GitHub Copilot", true},
	{"grok", "Grok Build", true},
	{"pi", "Pi", true},
}

// offeredTools is installableTools minus the experimental ones unless
// --experimental is set.
func offeredTools() []installableTool {
	var out []installableTool
	for _, t := range installableTools {
		if !t.experimental || allowExperimental {
			out = append(out, t)
		}
	}
	return out
}

func isExperimentalTool(name string) bool {
	for _, t := range installableTools {
		if t.name == name {
			return t.experimental
		}
	}
	return false
}

// checkExperimental rejects an experimental tool unless --experimental is set.
func checkExperimental(name string) error {
	if name == cost.ToolPi && !allowExperimental {
		return fmt.Errorf("pi is experimental: it adds memory, the MCP server and cost read from Pi's own session files. Re-run with --experimental to install it anyway")
	}
	if isExperimentalTool(name) && !allowExperimental {
		return fmt.Errorf("%s is experimental: its hooks install and capture events, but cost tracking and the dashboard aren't verified for it yet. Re-run with --experimental to install it anyway", name)
	}
	return nil
}

func runInstall(cmd *cobra.Command, args []string) error {
	tools, err := resolveInstallTools(cmd, args)
	if err != nil {
		return err
	}
	if len(tools) == 0 {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "No tools selected.")
		return nil
	}

	if installLocalOnly {
		if err := persistLocalOnly(true); err != nil {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not save local-only setting: %v\n", err)
		} else {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Free / local-only mode enabled — events are captured locally and never sent.")
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
		}
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	exePath, err = stableExecutablePath(exePath)
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}

	for i, tool := range tools {
		if i > 0 {
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
		}
		if err := installTool(tool, exePath); err != nil {
			return fmt.Errorf("install %s: %w", tool, err)
		}
	}
	return nil
}

// persistLocalOnly writes the local_only flag into the config file so the Free
// tier survives across hook invocations. Like `config set --local-only`, it
// also clears per-env copies so the global value applies in every profile.
func persistLocalOnly(v bool) error {
	fc, err := client.LoadFileConfig()
	if err != nil {
		return err
	}
	if fc == nil {
		fc = &client.FileConfig{}
	}
	fc.LocalOnly = v
	forEachEnv(fc, func(c *client.Config) { c.LocalOnly = false })
	return client.SaveFileConfig(fc)
}

// stableExecutablePath returns an absolute path to the running binary that is
// safe to bake into AI-tool hook configs. Symlinks are resolved to a canonical path.
func stableExecutablePath(exePath string) (string, error) {
	return filepath.EvalSymlinks(exePath)
}

// installTool dispatches to the per-tool installer.
func installTool(name, exePath string) error {
	if err := installToolHooks(name, exePath); err != nil {
		return err
	}
	registerMCPForInstall(normalizeToolName(name), exePath, installNoMCP)
	installAgentSkillFor(normalizeToolName(name))
	return nil
}

func installToolHooks(name, exePath string) error {
	switch name {
	case "claude-code":
		return installClaudeCode(exePath)
	case "cursor":
		return installCursor(exePath)
	case "gemini-cli", "gemini":
		return installGemini(exePath)
	case "codex":
		return installCodex(exePath)
	case "copilot":
		return installCopilot(exePath)
	case "grok", "grok-build":
		return installGrok(exePath)
	case "pi":
		return installPi(exePath)
	default:
		return fmt.Errorf("installation not implemented for: %s", name)
	}
}

// resolveInstallTools turns CLI args — or an interactive prompt when none are
// given — into a validated, de-duplicated list of tool names. "all" expands to
// every supported tool.
func resolveInstallTools(cmd *cobra.Command, args []string) ([]string, error) {
	if len(args) == 0 {
		if !canPrompt() {
			return nil, fmt.Errorf("name one or more tools (e.g. `install cursor claude-code` or `install all`), or run in a terminal to choose interactively.\nSupported: %s", strings.Join(toolNames(), ", "))
		}
		return selectToolsInteractive(cmd)
	}
	seen := map[string]bool{}
	var out []string
	for _, tok := range args {
		t := normalizeToolName(strings.ToLower(strings.TrimSpace(tok)))
		if t == "all" {
			return toolNames(), nil
		}
		if !envelope.IsValidTool(t) {
			return nil, fmt.Errorf("unknown tool: %s. Supported: %s (or 'all')", tok, strings.Join(toolNames(), ", "))
		}
		if err := checkExperimental(t); err != nil {
			return nil, err
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out, nil
}

// selectToolsInteractive prompts the user to pick tools by number or name.
func selectToolsInteractive(cmd *cobra.Command) ([]string, error) {
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintln(out, "Which AI tools should PromptConduit set up?")
	for i, t := range offeredTools() {
		_, _ = fmt.Fprintf(out, "  %d) %s\n", i+1, toolLabel(t))
	}
	_, _ = fmt.Fprint(out, "Enter numbers (e.g. 1,2), names, or 'all': ")

	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		return nil, nil
	}
	return parseToolSelection(line)
}

// parseToolSelection resolves a comma-separated picker response (numbers,
// names, or "all").
func parseToolSelection(input string) ([]string, error) {
	input = strings.ToLower(strings.TrimSpace(input))
	if input == "" {
		return nil, nil
	}
	if input == "all" || input == "*" {
		return toolNames(), nil
	}
	seen := map[string]bool{}
	var out []string
	for _, tok := range strings.Split(input, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		var name string
		if n, err := strconv.Atoi(tok); err == nil {
			offered := offeredTools()
			if n < 1 || n > len(offered) {
				return nil, fmt.Errorf("invalid choice: %s (pick 1-%d)", tok, len(offered))
			}
			name = offered[n-1].name
		} else {
			name = normalizeToolName(tok)
			if !envelope.IsValidTool(name) {
				return nil, fmt.Errorf("unknown tool: %s", tok)
			}
			if err := checkExperimental(name); err != nil {
				return nil, err
			}
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

func normalizeToolName(s string) string {
	if s == "gemini" {
		return "gemini-cli"
	}
	if s == "grok-build" {
		return "grok"
	}
	return s
}

// toolNames lists the offered tools: what "all" expands to and what the
// pickers default to.
func toolNames() []string {
	offered := offeredTools()
	names := make([]string, len(offered))
	for i, t := range offered {
		names[i] = t.name
	}
	return names
}

func toolLabel(t installableTool) string {
	if t.experimental {
		return t.label + " (experimental)"
	}
	return t.label
}

// printLoginHint suggests `promptconduit login` after an install, but only
// when no API key is configured: init in cloud mode has just saved one, and
// telling that user sync is "optional" contradicts the mode they picked.
func printLoginHint(w io.Writer, heading string) {
	if client.LoadConfig().IsConfigured() {
		return
	}
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, heading)
	_, _ = fmt.Fprintln(w, "  promptconduit login")
}

// geminiToolFlag labels Gemini CLI's hooks: its payloads carry
// hook_event_name, so by content they look like Claude Code's.
const geminiToolFlag = " --tool gemini-cli"

// hookCommand is the command line a tool's hook runs. The tools hand it to a
// shell, so a path with a space must be quoted. Plain paths are left bare.
func hookCommand(exePath string) string {
	if runtime.GOOS == "windows" {
		// Backslashes are ordinary there, and only double quotes work in
		// every shell.
		if strings.ContainsAny(exePath, " \t&()'") {
			exePath = `"` + exePath + `"`
		}
	} else {
		exePath = shellQuote(exePath)
	}
	return exePath + " hook"
}

func installClaudeCode(exePath string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	settingsPath := filepath.Join(homeDir, ".claude", "settings.json")

	// Read existing settings or create new
	settings := make(map[string]interface{})
	if data, err := os.ReadFile(settingsPath); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("failed to parse existing settings: %w", err)
		}
	}

	// Build hook configuration
	hookCmd := hookCommand(exePath)
	hooks := buildClaudeCodeHooks(hookCmd)

	// Merge, never overwrite: strip only OUR previously-installed handlers
	// (so events we no longer ship, e.g. WorktreeCreate, get cleaned up),
	// keep every user-owned hook on the same events, then append ours.
	mergePromptConduitHooks(settings, hooks)

	// Write settings back
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		return fmt.Errorf("failed to create settings directory: %w", err)
	}

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal settings: %w", err)
	}

	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write settings: %w", err)
	}

	fmt.Println("✓ Installed PromptConduit hooks for Claude Code")
	fmt.Printf("  %s\n", settingsPath)
	fmt.Println()
	fmt.Println("Token-cost tracking works for Claude Code too (computed locally on each Stop):")
	fmt.Println("  This session:  promptconduit cost")
	fmt.Println("  Recent days:   promptconduit cost history")
	fmt.Println("  Live spend:    the editor extension (https://promptconduit.dev/docs/editor-extension)")
	printLoginHint(os.Stdout, "Optional — also sync events to the PromptConduit platform:")

	return nil
}

// buildClaudeCodeHooks registers for every event in the current Claude Code
// hooks reference (https://code.claude.com/docs/en/hooks) except for
// WorktreeCreate. Configuring a WorktreeCreate hook *replaces* the default
// `git worktree` behavior — Claude Code expects the hook to print the
// new worktree path on stdout, but our hook handler always prints
// `{"continue": true}`, which would cause `claude --worktree` and
// `isolation: "worktree"` subagents to fail outright. Until our hook
// handler can detect WorktreeCreate events and behave correctly (return
// the path), we don't register for that event.
//
// Matchers on no-matcher events (TaskCreated, TaskCompleted, TeammateIdle,
// PostToolBatch, etc.) are silently ignored per the spec, so we use
// `makeHook` for those rather than `makeMatcherHook` to keep the
// settings.json output tidy.
// claudeHookTimeoutSec bounds each PromptConduit hook run in Claude Code.
// Claude Code reads a hook's "timeout" in SECONDS. Older CLI versions
// wrote 5000 (meant as milliseconds), so a hung hook could block a session
// for about 83 minutes; reconcileClaudeHookTimeouts rewrites those. 30s
// leaves room for the Stop hook's local cost pass on long transcripts.
const claudeHookTimeoutSec = 30

// legacyClaudeHookTimeout is the value older CLIs wrote.
const legacyClaudeHookTimeout = 5000

func buildClaudeCodeHooks(hookCmd string) map[string]interface{} {
	makeHook := func(timeout int) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"type":    "command",
				"command": hookCmd,
				"timeout": timeout,
			},
		}
	}

	makeMatcherHook := func(timeout int) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"matcher": "*",
				"hooks":   makeHook(timeout),
			},
		}
	}

	plainEvent := func() []map[string]interface{} {
		return []map[string]interface{}{{"hooks": makeHook(claudeHookTimeoutSec)}}
	}

	return map[string]interface{}{
		// Session lifecycle
		"SessionStart": plainEvent(),
		"Setup":        plainEvent(), // --init-only / -p --init / -p --maintenance
		"SessionEnd":   plainEvent(),
		// Per-turn events
		"UserPromptSubmit":    plainEvent(),
		"UserPromptExpansion": plainEvent(), // slash-command expansion path
		"Stop":                plainEvent(), // Agent completes response
		"StopFailure":         plainEvent(), // Turn ends due to API error
		// Tool execution events (matchers filter on tool name)
		"PreToolUse":         makeMatcherHook(claudeHookTimeoutSec),
		"PostToolUse":        makeMatcherHook(claudeHookTimeoutSec),
		"PostToolUseFailure": makeMatcherHook(claudeHookTimeoutSec),
		"PostToolBatch":      plainEvent(), // no matcher support — fires once per batch
		"PermissionRequest":  makeMatcherHook(claudeHookTimeoutSec),
		"PermissionDenied":   makeMatcherHook(claudeHookTimeoutSec), // Auto mode denies a tool call
		// Agent and task events
		"SubagentStart": makeMatcherHook(claudeHookTimeoutSec), // matcher filters on agent type
		"SubagentStop":  makeMatcherHook(claudeHookTimeoutSec),
		"TaskCreated":   plainEvent(), // no matcher support
		"TaskCompleted": plainEvent(), // no matcher support
		"TeammateIdle":  plainEvent(), // no matcher support
		// File and configuration events
		"InstructionsLoaded": plainEvent(), // CLAUDE.md / .claude/rules/*.md loaded
		"ConfigChange":       plainEvent(),
		"CwdChanged":         plainEvent(),
		"FileChanged":        plainEvent(),
		// Context compaction events
		"PreCompact":  plainEvent(),
		"PostCompact": plainEvent(),
		// Worktree (only Remove — see Create note in function comment)
		"WorktreeRemove": plainEvent(),
		// MCP events (matcher filters on MCP server name)
		"Elicitation":       makeMatcherHook(claudeHookTimeoutSec),
		"ElicitationResult": makeMatcherHook(claudeHookTimeoutSec),
		// Notifications
		"Notification": makeMatcherHook(claudeHookTimeoutSec),
	}
}

func installCursor(exePath string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	settingsPath := filepath.Join(homeDir, ".cursor", "hooks.json")

	// Read existing settings or create new
	settings := make(map[string]interface{})
	if data, err := os.ReadFile(settingsPath); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("failed to parse existing settings: %w", err)
		}
	}

	// Build hook configuration
	hookCmd := hookCommand(exePath)
	hooks := buildCursorHooks(hookCmd)

	// Merge, never overwrite: strip only OUR previously-installed handlers
	// (so events we no longer ship, e.g. WorktreeCreate, get cleaned up),
	// keep every user-owned hook on the same events, then append ours.
	mergePromptConduitHooks(settings, hooks)

	// Write settings back
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		return fmt.Errorf("failed to create settings directory: %w", err)
	}

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal settings: %w", err)
	}

	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write settings: %w", err)
	}

	fmt.Println("✓ Installed PromptConduit hooks for Cursor")
	fmt.Printf("  %s\n", settingsPath)
	fmt.Println()

	// Sideload the bundled cost status-bar extension into Cursor (best-effort).
	installCostExtension(extension.Cursor)

	fmt.Println("Realtime token-cost tracking is now ON for Cursor — computed 100% locally.")
	fmt.Println("  This session:  promptconduit cost")
	fmt.Println("  Recent days:   promptconduit cost history")
	fmt.Println("  Live spend:    the PromptConduit status bar in Cursor")
	printLoginHint(os.Stdout, "Optional — also sync events to the PromptConduit platform:")

	return nil
}

// buildCursorHooks registers for every event the current Cursor agent + Tab
// hooks spec exposes (https://cursor.com/docs/hooks). Agent hooks cover the
// Cmd+K / Agent Chat flow; Tab hooks cover inline-completion autonomous
// edits, which deliberately get a separate policy from user-directed Agent
// operations.
//
// We register both the generic `preToolUse`/`postToolUse` AND the
// specific-tool variants (`beforeShellExecution`, `beforeMCPExecution`,
// `beforeReadFile`, `afterFileEdit`). The specific events are richer
// (they carry the actual command / file path / MCP server), and the
// generic ones backfill any tool category that doesn't have a dedicated
// hook. The platform dedupes server-side by event id.
func buildCursorHooks(hookCmd string) map[string]interface{} {
	makeHook := func() []map[string]interface{} {
		return []map[string]interface{}{
			{"command": hookCmd},
		}
	}

	return map[string]interface{}{
		// Session lifecycle
		"sessionStart": makeHook(),
		"sessionEnd":   makeHook(),
		// Generic tool use (fires for every tool, including the specific
		// ones below; we keep both for coverage of unknown tool kinds)
		"preToolUse":         makeHook(),
		"postToolUse":        makeHook(),
		"postToolUseFailure": makeHook(),
		// Subagent (Task tool) lifecycle
		"subagentStart": makeHook(),
		"subagentStop":  makeHook(),
		// Shell command execution
		"beforeShellExecution": makeHook(),
		"afterShellExecution":  makeHook(),
		// MCP tool execution
		"beforeMCPExecution": makeHook(),
		"afterMCPExecution":  makeHook(),
		// File access and edits
		"beforeReadFile": makeHook(),
		"afterFileEdit":  makeHook(),
		// Prompts and agent output
		"beforeSubmitPrompt": makeHook(),
		"afterAgentResponse": makeHook(),
		"afterAgentThought":  makeHook(),
		// Context window
		"preCompact": makeHook(),
		// Stop
		"stop": makeHook(),
		// Tab (inline completions) — separate policy from Agent operations
		"beforeTabFileRead": makeHook(),
		"afterTabFileEdit":  makeHook(),
	}
}

func installGemini(exePath string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	settingsPath := filepath.Join(homeDir, ".gemini", "settings.json")

	// Read existing settings or create new
	settings := make(map[string]interface{})
	if data, err := os.ReadFile(settingsPath); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("failed to parse existing settings: %w", err)
		}
	}

	// Build hook configuration
	hookCmd := hookCommand(exePath) + geminiToolFlag
	hooks := buildGeminiHooks(hookCmd)

	// Merge, never overwrite: strip only OUR previously-installed handlers
	// (so events we no longer ship, e.g. WorktreeCreate, get cleaned up),
	// keep every user-owned hook on the same events, then append ours.
	mergePromptConduitHooks(settings, hooks)

	// Write settings back
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		return fmt.Errorf("failed to create settings directory: %w", err)
	}

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal settings: %w", err)
	}

	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write settings: %w", err)
	}

	fmt.Println("✓ Installed PromptConduit hooks for Gemini CLI")
	fmt.Printf("  %s\n", settingsPath)
	printLoginHint(os.Stdout, "Optional — sync events to the PromptConduit platform:")

	return nil
}

// buildGeminiHooks registers for every event Gemini CLI's hooks reference
// exposes (https://github.com/google-gemini/gemini-cli/blob/main/docs/hooks/reference.md).
// Matchers are only meaningful on BeforeTool/AfterTool (regex on tool name);
// other events use `matcher: "*"` only when the spec calls for matcher
// filtering, otherwise we omit it.
//
// NOTE: AfterModel fires per response chunk during streaming, so it can be
// high-volume on long Gemini turns. We register it for completeness —
// downstream consumers (the platform + `promptconduit watch`) can filter
// or sample if it becomes a problem in practice.
func buildGeminiHooks(hookCmd string) map[string]interface{} {
	makeHook := func(timeout int) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"type":    "command",
				"command": hookCmd,
				"timeout": timeout,
			},
		}
	}

	makeMatcherHook := func(timeout int) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"matcher": "*",
				"hooks":   makeHook(timeout),
			},
		}
	}

	plainEvent := func() []map[string]interface{} {
		return []map[string]interface{}{{"hooks": makeHook(5000)}}
	}

	return map[string]interface{}{
		// Session lifecycle
		"SessionStart": plainEvent(),
		"SessionEnd":   plainEvent(),
		// Per-turn lifecycle
		"BeforeAgent": plainEvent(), // user submitted a prompt, before planning
		"AfterAgent":  plainEvent(), // final turn response produced
		// Model interaction (BeforeModel fires per LLM call; AfterModel
		// fires per response chunk — see note above)
		"BeforeModel":         plainEvent(),
		"AfterModel":          plainEvent(),
		"BeforeToolSelection": plainEvent(),
		// Tool execution (matcher = regex on tool name)
		"BeforeTool": makeMatcherHook(5000),
		"AfterTool":  makeMatcherHook(5000),
		// Context compaction
		"PreCompress": plainEvent(),
		// System alerts
		"Notification": plainEvent(),
	}
}

// installCodex registers our hook handler with OpenAI Codex CLI.
//
// Codex's config format mirrors Claude Code's (event keys → matcher groups →
// hook handlers), with two important differences from Claude Code:
//   - timeout is in SECONDS (not milliseconds).
//   - SessionEnd does not exist; sessions only emit SessionStart.
//
// We pass `--tool codex` to our hook binary because Codex's payload uses the
// same `hook_event_name` field name as Claude Code, so the existing
// detectTool heuristic would otherwise mistag the events.
//
// Spec: https://developers.openai.com/codex/hooks
func installCodex(exePath string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	settingsPath := filepath.Join(homeDir, ".codex", "hooks.json")

	// Read existing settings or create new
	settings := make(map[string]interface{})
	if data, err := os.ReadFile(settingsPath); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("failed to parse existing settings: %w", err)
		}
	}

	hookCmd := hookCommand(exePath) + " --tool codex"
	hooks := buildCodexHooks(hookCmd)

	// Merge, never overwrite: strip only OUR previously-installed handlers
	// (so events we no longer ship, e.g. WorktreeCreate, get cleaned up),
	// keep every user-owned hook on the same events, then append ours.
	mergePromptConduitHooks(settings, hooks)

	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		return fmt.Errorf("failed to create settings directory: %w", err)
	}

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal settings: %w", err)
	}

	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write settings: %w", err)
	}

	fmt.Println("✓ Installed PromptConduit hooks for OpenAI Codex CLI")
	fmt.Printf("  %s\n", settingsPath)
	printLoginHint(os.Stdout, "Optional — sync events to the PromptConduit platform:")

	return nil
}

// buildCodexHooks registers for every event in the Codex CLI hooks reference
// (https://developers.openai.com/codex/hooks). Codex's matcher rules:
//   - SessionStart matches start source: startup|resume|clear
//   - PreToolUse / PostToolUse / PermissionRequest match tool name
//   - UserPromptSubmit and Stop do not support matchers
//
// Codex's timeout field is in seconds; 30 is plenty for our hook
// (read stdin → spawn async send → return).
func buildCodexHooks(hookCmd string) map[string]interface{} {
	makeHook := func(timeoutSec int) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"type":    "command",
				"command": hookCmd,
				"timeout": timeoutSec,
			},
		}
	}

	makeMatcherHook := func(timeoutSec int) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"matcher": "*",
				"hooks":   makeHook(timeoutSec),
			},
		}
	}

	plainEvent := func() []map[string]interface{} {
		return []map[string]interface{}{{"hooks": makeHook(30)}}
	}

	return map[string]interface{}{
		// Session lifecycle (matcher = startup|resume|clear)
		"SessionStart": makeMatcherHook(30),
		// Per-turn (no matcher support)
		"UserPromptSubmit": plainEvent(),
		"Stop":             plainEvent(),
		// Tool execution (matcher = tool name regex: Bash, apply_patch, mcp__*)
		"PreToolUse":        makeMatcherHook(30),
		"PostToolUse":       makeMatcherHook(30),
		"PermissionRequest": makeMatcherHook(30),
	}
}

// CopilotHookFile is the basename we write into ~/.copilot/hooks/. Copilot
// loads every *.json in that directory, so owning a dedicated file lets us
// uninstall cleanly without parsing or merging anything else.
const CopilotHookFile = "promptconduit.json"

// installCopilot registers our hook handler with GitHub Copilot CLI.
//
// Unlike Claude Code / Codex / Gemini which use a single merged settings
// file, Copilot reads every *.json under ~/.copilot/hooks/ and combines
// them, so we own a dedicated file (promptconduit.json) — uninstall is a
// `rm` and idempotency is automatic.
//
// We pass `--tool copilot` to our hook binary because Copilot supports
// both camelCase events (its native format, with sessionId/cwd payload
// fields) AND PascalCase events (VS Code compatible, with hook_event_name
// payload field). We use camelCase below; setting --tool ensures correct
// attribution regardless of payload shape.
//
// Spec: https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-hooks-reference
func installCopilot(exePath string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	hooksDir := filepath.Join(homeDir, ".copilot", "hooks")
	settingsPath := filepath.Join(hooksDir, CopilotHookFile)

	hookCmd := hookCommand(exePath) + " --tool copilot"
	doc := map[string]interface{}{
		"version": 1,
		"hooks":   buildCopilotHooks(hookCmd),
	}

	if err := os.MkdirAll(hooksDir, 0755); err != nil {
		return fmt.Errorf("failed to create hooks directory: %w", err)
	}

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal hooks: %w", err)
	}

	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write hooks file: %w", err)
	}

	fmt.Println("✓ Installed PromptConduit hooks for GitHub Copilot CLI")
	fmt.Printf("  %s\n", settingsPath)
	printLoginHint(os.Stdout, "Optional — sync events to the PromptConduit platform:")

	return nil
}

// buildCopilotHooks registers for every event in the Copilot CLI hooks
// reference (camelCase form). Copilot's command-hook field semantics:
//   - `command` is a cross-platform fallback used when neither `bash` nor
//     `powershell` is set for the current platform. Since our hook is a
//     single binary that invokes the same way on both, we use `command`
//     alone and let Copilot pick.
//   - timeoutSec, not timeout. Default is 30s which is plenty for our path.
//
// Matcher-supporting events get `"*"` for now (matches everything).
// Note: under Copilot cloud agent, `notification` and `permissionRequest`
// don't fire; harmless to register, just no-ops there.
func buildCopilotHooks(hookCmd string) map[string]interface{} {
	makeCmd := func() []map[string]interface{} {
		return []map[string]interface{}{
			{
				"type":       "command",
				"command":    hookCmd,
				"timeoutSec": 30,
			},
		}
	}

	makeMatcherCmd := func(matcher string) []map[string]interface{} {
		return []map[string]interface{}{
			{
				"type":       "command",
				"command":    hookCmd,
				"timeoutSec": 30,
				"matcher":    matcher,
			},
		}
	}

	return map[string]interface{}{
		// Session lifecycle
		"sessionStart": makeCmd(),
		"sessionEnd":   makeCmd(),
		// Per-turn / agent lifecycle
		"userPromptSubmitted": makeCmd(),
		"agentStop":           makeCmd(),
		// Subagent lifecycle (matcher = agent name regex)
		"subagentStart": makeMatcherCmd("*"),
		"subagentStop":  makeCmd(),
		// Tool execution (matcher = tool name regex on preToolUse + permissionRequest)
		"preToolUse":         makeMatcherCmd("*"),
		"postToolUse":        makeCmd(),
		"postToolUseFailure": makeCmd(),
		"permissionRequest":  makeMatcherCmd("*"),
		// Context compaction (matcher = "manual"|"auto")
		"preCompact": makeMatcherCmd("*"),
		// System / errors
		"notification":  makeMatcherCmd("*"),
		"errorOccurred": makeCmd(),
	}
}

// GrokHookFile is the basename we write into ~/.grok/hooks/. Grok reads
// every *.json under that directory, so we own a dedicated file —
// uninstall is a `rm` and idempotency is automatic.
const GrokHookFile = "promptconduit.json"

// installGrok registers our hook handler with Grok Build (xAI).
//
// Spec: https://docs.x.ai/build/features/hooks
//
// Grok also scans ~/.claude/settings.json and ~/.cursor/hooks.json. We
// still write a native file so Grok-only users get capture, and we pass
// `--tool grok` so attribution is correct even if the payload looks like
// Claude's. Timeout is in seconds (default 5); we use 10.
func installGrok(exePath string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	hooksDir := filepath.Join(homeDir, ".grok", "hooks")
	settingsPath := filepath.Join(hooksDir, GrokHookFile)

	hookCmd := hookCommand(exePath) + " --tool grok"
	doc := map[string]interface{}{
		"hooks": buildGrokHooks(hookCmd),
	}

	if err := os.MkdirAll(hooksDir, 0755); err != nil {
		return fmt.Errorf("failed to create hooks directory: %w", err)
	}

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal hooks: %w", err)
	}

	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("failed to write hooks file: %w", err)
	}

	fmt.Println("✓ Installed PromptConduit hooks for Grok Build")
	fmt.Printf("  %s\n", settingsPath)
	fmt.Println()
	fmt.Println("If you also install PromptConduit for Claude Code or Cursor, Grok may")
	fmt.Println("fire those hooks too (it loads their config by default). Compat copies")
	fmt.Println("are skipped so only this native hook is captured.")
	printLoginHint(os.Stdout, "Optional — sync events to the PromptConduit platform:")

	return nil
}

// buildGrokHooks registers every documented Grok Build hook event.
// Config keys are PascalCase; stdin payloads use camelCase fields and
// snake_case hookEventName values. Matchers are omitted (match everything).
func buildGrokHooks(hookCmd string) map[string]interface{} {
	plainEvent := func() []map[string]interface{} {
		return []map[string]interface{}{
			{
				"hooks": []map[string]interface{}{
					{
						"type":    "command",
						"command": hookCmd,
						"timeout": 10,
					},
				},
			},
		}
	}

	return map[string]interface{}{
		"SessionStart":       plainEvent(),
		"SessionEnd":         plainEvent(),
		"UserPromptSubmit":   plainEvent(),
		"PreToolUse":         plainEvent(),
		"PostToolUse":        plainEvent(),
		"PostToolUseFailure": plainEvent(),
		"PermissionDenied":   plainEvent(),
		"Stop":               plainEvent(),
		"StopFailure":        plainEvent(),
		"StopCancelled":      plainEvent(),
		"Notification":       plainEvent(),
		"SubagentStart":      plainEvent(),
		"SubagentStop":       plainEvent(),
		"PreCompact":         plainEvent(),
		"PostCompact":        plainEvent(),
	}
}
