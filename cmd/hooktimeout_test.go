package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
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

// The hook, the MCP server and the detached upgrade child never touch
// settings.json; ordinary commands migrate it, whatever the update cache says.
func TestMaybeMigrateHooks_SkipsHookPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".claude", "settings.json")
	writeJSON(t, path, map[string]interface{}{
		"hooks": map[string]interface{}{
			"Stop": []interface{}{
				map[string]interface{}{"hooks": []interface{}{
					map[string]interface{}{"type": "command", "command": testExe + " hook", "timeout": 5000},
				}},
			},
		},
	})
	before, _ := os.ReadFile(path)

	root := &cobra.Command{Use: "promptconduit"}
	hook := &cobra.Command{Use: "hook"}
	status := &cobra.Command{Use: "status"}
	root.AddCommand(hook, status)
	root.SetErr(io.Discard)

	maybeMigrateHooks(hook)
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("hook command rewrote settings.json: %s", after)
	}
	maybeMigrateHooks(status)
	after, _ := os.ReadFile(path)
	if strings.Contains(string(after), "5000") || !strings.Contains(string(after), `"timeout": 30`) {
		t.Fatalf("status did not migrate: %s", after)
	}
	if _, err := os.Stat(path + ".promptconduit-tmp"); !os.IsNotExist(err) {
		t.Error("temp file left behind")
	}
}

// settings.json is often a symlink into a dotfiles repo: the link stays and
// the file it points to is migrated.
func TestReconcileClaudeHookTimeouts_KeepsSymlink(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "dotfiles", "claude.json")
	writeJSON(t, real, map[string]interface{}{"hooks": map[string]interface{}{
		"Stop": []interface{}{map[string]interface{}{"type": "command", "command": testExe + " hook", "timeout": 5000}},
	}})
	link := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "dotfiles", "claude.json"), link); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}
	reconcileClaudeHookTimeouts(home, func(string, ...interface{}) {})
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced (%v, %v)", info.Mode(), err)
	}
	if data, _ := os.ReadFile(real); strings.Contains(string(data), "5000") {
		t.Errorf("the linked file was not migrated: %s", data)
	}
}

// Gemini hooks from an older install get the --tool label once; the user's own
// hooks and ones already labelled stay as they are.
func TestReconcileGeminiHookLabel(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".gemini", "settings.json")
	writeJSON(t, path, map[string]interface{}{"theme": "dark", "hooks": map[string]interface{}{
		"BeforeTool": []interface{}{map[string]interface{}{"matcher": "*", "hooks": []interface{}{
			map[string]interface{}{"type": "command", "command": testExe + " hook", "timeout": 5000},
			map[string]interface{}{"type": "command", "command": userHookCmd},
		}}},
		"AfterTool": []interface{}{map[string]interface{}{"hooks": []interface{}{
			map[string]interface{}{"type": "command", "command": testExe + " hook --tool other"},
		}}},
	}})
	notices := 0
	for i := 0; i < 2; i++ {
		reconcileGeminiHookLabel(home, func(string, ...interface{}) { notices++ })
	}
	if notices != 1 {
		t.Errorf("notices = %d, want 1", notices)
	}
	got := readJSON(t, path)
	if c := strings.Join(collectCommands(t, got, "BeforeTool"), "|"); c != testExe+" hook --tool gemini-cli|"+userHookCmd {
		t.Errorf("BeforeTool = %s", c)
	}
	if c := collectCommands(t, got, "AfterTool"); c[0] != testExe+" hook --tool other" || got["theme"] != "dark" {
		t.Errorf("AfterTool = %v, theme = %v", c, got["theme"])
	}
}
