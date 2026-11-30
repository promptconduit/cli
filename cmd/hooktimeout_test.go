package cmd

import (
	"path/filepath"
	"testing"
)

// Claude Code reads hook timeouts in seconds; every handler we build must
// carry the seconds constant, never the old 5000.
func TestBuildClaudeCodeHooks_TimeoutInSeconds(t *testing.T) {
	hooks := buildClaudeCodeHooks(testExe + " hook")
	n := 0
	for event, raw := range hooks {
		for _, group := range raw.([]map[string]interface{}) {
			for _, h := range group["hooks"].([]map[string]interface{}) {
				n++
				if h["timeout"] != claudeHookTimeoutSec {
					t.Errorf("%s: timeout = %v, want %d", event, h["timeout"], claudeHookTimeoutSec)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no handlers built")
	}
}

func TestReconcileClaudeHookTimeouts_MigratesOnlyOurLegacyHandlers(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	ours := testExe + " hook"
	writeJSON(t, path, map[string]interface{}{
		"model": "opus",
		"hooks": map[string]interface{}{
			"Stop": []interface{}{
				map[string]interface{}{"hooks": []interface{}{
					map[string]interface{}{"type": "command", "command": ours, "timeout": 5000},
					map[string]interface{}{"type": "command", "command": userHookCmd, "timeout": 5000},
				}},
			},
			"PreToolUse": []interface{}{
				map[string]interface{}{"matcher": "*", "hooks": []interface{}{
					map[string]interface{}{"type": "command", "command": ours, "timeout": 5000},
				}},
			},
			"SessionStart": []interface{}{
				map[string]interface{}{"hooks": []interface{}{
					// A value the user chose by hand stays.
					map[string]interface{}{"type": "command", "command": ours, "timeout": 120},
				}},
			},
		},
	})

	var notices int
	reconcileClaudeHookTimeouts(home, func(string, ...interface{}) { notices++ })
	if notices != 1 {
		t.Fatalf("notices = %d, want 1", notices)
	}

	got := readJSON(t, path)
	if got["model"] != "opus" {
		t.Errorf("unrelated settings lost: %v", got["model"])
	}
	hooks := got["hooks"].(map[string]interface{})
	handler := func(event string, i int) map[string]interface{} {
		group := hooks[event].([]interface{})[0].(map[string]interface{})
		return group["hooks"].([]interface{})[i].(map[string]interface{})
	}
	if v := handler("Stop", 0)["timeout"]; v != float64(claudeHookTimeoutSec) {
		t.Errorf("our Stop timeout = %v, want %d", v, claudeHookTimeoutSec)
	}
	if v := handler("Stop", 1)["timeout"]; v != float64(5000) {
		t.Errorf("user hook timeout changed to %v", v)
	}
	if v := handler("PreToolUse", 0)["timeout"]; v != float64(claudeHookTimeoutSec) {
		t.Errorf("our PreToolUse timeout = %v, want %d", v, claudeHookTimeoutSec)
	}
	if v := handler("SessionStart", 0)["timeout"]; v != float64(120) {
		t.Errorf("hand-set timeout changed to %v", v)
	}

	// Second run is a no-op.
	reconcileClaudeHookTimeouts(home, func(string, ...interface{}) { notices++ })
	if notices != 1 {
		t.Error("second reconcile should be quiet")
	}
}

func TestReconcileClaudeHookTimeouts_NoSettingsFile(t *testing.T) {
	home := t.TempDir()
	reconcileClaudeHookTimeouts(home, func(string, ...interface{}) { t.Error("unexpected notice") })
}
