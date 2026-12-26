package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// fixClaudeHookTimeouts rewrites the timeout of every PromptConduit handler
// that still carries the legacy 5000 (seconds, in Claude Code's reading) to
// claudeHookTimeoutSec. It touches only our handlers and only that legacy
// value, so a timeout the user set by hand is kept. Returns how many changed.
func fixClaudeHookTimeouts(hooks map[string]interface{}) int {
	return fixPromptConduitHandlers(hooks, func(h map[string]interface{}) bool {
		if t, ok := h["timeout"].(float64); !ok || t != legacyClaudeHookTimeout {
			return false
		}
		h["timeout"] = claudeHookTimeoutSec
		return true
	})
}

// fixPromptConduitHandlers calls fix on each of our handlers in a hooks map
// and returns how many it changed.
func fixPromptConduitHandlers(hooks map[string]interface{}, fix func(h map[string]interface{}) bool) int {
	fixed := 0
	visit := func(v interface{}) {
		if isPromptConduitHandler(v) && fix(v.(map[string]interface{})) {
			fixed++
		}
	}
	for _, raw := range hooks {
		entries, ok := raw.([]interface{})
		if !ok {
			continue
		}
		for _, entry := range entries {
			visit(entry)
			group, ok := entry.(map[string]interface{})
			if !ok {
				continue
			}
			inner, ok := group["hooks"].([]interface{})
			if !ok {
				continue
			}
			for _, h := range inner {
				visit(h)
			}
		}
	}
	return fixed
}

// reconcileClaudeHookTimeouts migrates an existing Claude Code install whose
// hooks were written with the legacy timeout. It runs on every interactive
// command (see maybeMigrateHooks), not only after an upgrade: the
// one-time upgrade detection can be used up by a process that skips the
// post-upgrade work (a detached `upgrade` child run by the new binary), so
// the migration must not depend on it. Idempotent and cheap: a settings file
// without the legacy number is never parsed. Quiet unless it changed
// something; it never creates the file.
func reconcileClaudeHookTimeouts(home string, notice func(format string, args ...interface{})) {
	path := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if !bytes.Contains(data, []byte(strconv.Itoa(legacyClaudeHookTimeout))) {
		return
	}
	if !rewriteHooks(path, data, fixClaudeHookTimeouts) {
		return
	}
	notice("promptconduit: set the Claude Code hook timeout to %ds (it was %d seconds) in %s\n",
		claudeHookTimeoutSec, legacyClaudeHookTimeout, path)
}

// unlabelledHookRe matches our hook command, as raw JSON, without a --tool.
var unlabelledHookRe = regexp.MustCompile(`promptconduit(?:\.exe)?(?:'|\\")?\s+hook"`)

// reconcileGeminiHookLabel adds the --tool label to hooks an older CLI
// installed for Gemini CLI. Its events look like Claude Code's, so without the
// label they were filed under claude-code. Same rules as the timeout
// migration: only our own handlers, and quiet unless something changed.
func reconcileGeminiHookLabel(home string, notice func(format string, args ...interface{})) {
	path := filepath.Join(home, ".gemini", "settings.json")
	data, err := os.ReadFile(path)
	if err != nil || !unlabelledHookRe.Match(data) {
		return
	}
	if !rewriteHooks(path, data, func(hooks map[string]interface{}) int {
		return fixPromptConduitHandlers(hooks, func(h map[string]interface{}) bool {
			command := h["command"].(string)
			if !strings.HasSuffix(command, " hook") {
				return false
			}
			h["command"] = command + geminiToolFlag
			return true
		})
	}) {
		return
	}
	notice("promptconduit: labelled the Gemini CLI hooks in %s, so their events are filed under gemini-cli\n", path)
}

// rewriteHooks applies fix to the "hooks" object of the settings file at path,
// whose content is data, and saves the file when fix changed something.
func rewriteHooks(path string, data []byte, fix func(hooks map[string]interface{}) int) bool {
	settings := map[string]interface{}{}
	if err := json.Unmarshal(data, &settings); err != nil {
		return false
	}
	hooks, ok := settings["hooks"].(map[string]interface{})
	if !ok || fix(hooks) == 0 {
		return false
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return false
	}
	// The file may be a symlink into a dotfiles folder: replace what it points
	// to, not the link.
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(target)
	mode := os.FileMode(0o644)
	if err == nil {
		mode = info.Mode().Perm()
	}
	// Write a temp file and rename it, so the tool never reads a half-written
	// settings file.
	tmp := target + ".promptconduit-tmp"
	if err := os.WriteFile(tmp, out, mode); err != nil {
		return false
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return false
	}
	return true
}

// maybeMigrateHooks runs the hook migrations above for the current user on
// every command that may pay for an update check, so never inside the hook,
// the MCP server or the detached upgrade child. It ignores
// disable_auto_update: it corrects what an older CLI wrote by mistake and
// touches only our own handlers.
func maybeMigrateHooks(cmd *cobra.Command) {
	if skipUpdateCheckFor(cmd) {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	notice := func(format string, a ...interface{}) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format, a...)
	}
	reconcileClaudeHookTimeouts(home, notice)
	reconcileGeminiHookLabel(home, notice)
}
