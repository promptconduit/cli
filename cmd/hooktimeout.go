package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/spf13/cobra"
)

// fixClaudeHookTimeouts rewrites the timeout of every PromptConduit handler
// that still carries the legacy 5000 (seconds, in Claude Code's reading) to
// claudeHookTimeoutSec. It touches only our handlers and only that legacy
// value, so a timeout the user set by hand is kept. Returns how many changed.
func fixClaudeHookTimeouts(hooks map[string]interface{}) int {
	fixed := 0
	fix := func(v interface{}) {
		if !isPromptConduitHandler(v) {
			return
		}
		h := v.(map[string]interface{})
		if t, ok := h["timeout"].(float64); ok && t == legacyClaudeHookTimeout {
			h["timeout"] = claudeHookTimeoutSec
			fixed++
		}
	}
	for _, raw := range hooks {
		entries, ok := raw.([]interface{})
		if !ok {
			continue
		}
		for _, entry := range entries {
			fix(entry)
			group, ok := entry.(map[string]interface{})
			if !ok {
				continue
			}
			inner, ok := group["hooks"].([]interface{})
			if !ok {
				continue
			}
			for _, h := range inner {
				fix(h)
			}
		}
	}
	return fixed
}

// reconcileClaudeHookTimeouts migrates an existing Claude Code install whose
// hooks were written with the legacy timeout. It runs on every interactive
// command (see maybeMigrateHookTimeouts), not only after an upgrade: the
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
	settings := map[string]interface{}{}
	if err := json.Unmarshal(data, &settings); err != nil {
		return
	}
	hooks, ok := settings["hooks"].(map[string]interface{})
	if !ok {
		return
	}
	n := fixClaudeHookTimeouts(hooks)
	if n == 0 {
		return
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return
	}
	info, err := os.Stat(path)
	mode := os.FileMode(0o644)
	if err == nil {
		mode = info.Mode().Perm()
	}
	// Write a temp file and rename it, so Claude Code never reads a
	// half-written settings.json.
	tmp := path + ".promptconduit-tmp"
	if err := os.WriteFile(tmp, out, mode); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return
	}
	notice("promptconduit: set the Claude Code hook timeout to %ds (it was %d seconds) in %s\n",
		claudeHookTimeoutSec, legacyClaudeHookTimeout, path)
}

// maybeMigrateHookTimeouts runs the timeout migration for the current user on
// every command that may pay for an update check, so never inside the hook,
// the MCP server or the detached upgrade child. It ignores
// disable_auto_update: it corrects a value an older CLI wrote by mistake and
// touches only our own handlers.
func maybeMigrateHookTimeouts(cmd *cobra.Command) {
	if skipUpdateCheckFor(cmd) {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	reconcileClaudeHookTimeouts(home, func(format string, a ...interface{}) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format, a...)
	})
}
