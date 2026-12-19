package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/promptconduit/cli/internal/memory"
)

func TestIsSessionStart(t *testing.T) {
	cases := []struct {
		tool, event string
		want        bool
	}{
		{"claude-code", "SessionStart", true},
		{"cursor", "sessionStart", true},
		{"cursor", "SessionStart", false},
		{"claude-code", "sessionStart", false},
		{"cursor", "beforeSubmitPrompt", false},
		{"gemini-cli", "SessionStart", false},
	}
	for _, c := range cases {
		if got := isSessionStart(c.tool, c.event); got != c.want {
			t.Errorf("isSessionStart(%q, %q) = %v, want %v", c.tool, c.event, got, c.want)
		}
	}
}

func TestContinueResponseCursorSessionStart(t *testing.T) {
	b, _ := json.Marshal(continueResponse("sessionStart", "## Memory"))
	if want := `{"additional_context":"## Memory","continue":true}`; string(b) != want {
		t.Fatalf("got %s\nwant %s", b, want)
	}
	b, _ = json.Marshal(continueResponse("sessionStart", ""))
	if string(b) != `{"continue":true}` {
		t.Fatalf("empty context should add nothing: %s", b)
	}
}

// The Cursor session-start reply carries the same block as Claude Code's,
// and `memory inject off` stops both.
func TestCursorSessionMemoryHonoursInjectOff(t *testing.T) {
	eventlog.SetDirForTest(t.TempDir())
	t.Cleanup(func() { eventlog.SetDirForTest("") })
	dir := t.TempDir()
	st := memoryStore()
	if _, err := st.Write(memory.Entry{Scope: "portfolio", Kind: "decision", Body: "Use pnpm, not npm."}); err != nil {
		t.Fatal(err)
	}

	block := sessionMemoryContext(dir)
	if !strings.Contains(block, "Use pnpm, not npm.") {
		t.Fatalf("want the memory in the block, got %q", block)
	}
	reply := continueResponse(cursorSessionStart, block)
	if reply["additional_context"] != block {
		t.Fatalf("Cursor reply lacks additional_context: %v", reply)
	}

	if err := st.SetInjectEnabled(false); err != nil {
		t.Fatal(err)
	}
	if got := sessionMemoryContext(dir); got != "" {
		t.Fatalf("inject off should add nothing, got %q", got)
	}
	b, _ := json.Marshal(continueResponse(cursorSessionStart, sessionMemoryContext(dir)))
	if string(b) != `{"continue":true}` {
		t.Fatalf("inject off: Cursor reply should be plain, got %s", b)
	}
}
