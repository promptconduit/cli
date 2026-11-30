package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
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
// hooks were written with the legacy timeout. It runs once after a CLI
// upgrade. Quiet unless it changed something; it never creates the file.
func reconcileClaudeHookTimeouts(home string, notice func(format string, args ...interface{})) {
	path := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(path)
	if err != nil {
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
	if err := os.WriteFile(path, out, mode); err != nil {
		return
	}
	notice("promptconduit: set the Claude Code hook timeout to %ds (it was %d seconds) in %s\n",
		claudeHookTimeoutSec, legacyClaudeHookTimeout, path)
}

// reconcileClaudeHookTimeoutsForUser is the post-upgrade entry point.
func reconcileClaudeHookTimeoutsForUser(notice func(format string, args ...interface{})) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	reconcileClaudeHookTimeouts(home, notice)
}
