package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/logger"
	"github.com/promptconduit/cli/internal/transcriptcheck"
)

func TestCheckTranscriptLogsOncePerSession(t *testing.T) {
	isolatedHome(t)
	logger.SetDirForTest(t.TempDir())
	t.Cleanup(func() { logger.SetDirForTest("") })
	base := client.ConfigDir()
	absent := filepath.Join(t.TempDir(), "gone.jsonl")

	checkTranscript(base, "sess-1", absent, "/repo", time.Now())
	checkTranscript(base, "sess-1", absent, "/repo", time.Now())

	data, _ := os.ReadFile(logger.Path())
	if n := strings.Count(string(data), "transcript saving is off for session sess-1"); n != 1 {
		t.Errorf("logged %d times, want once:\n%s", n, data)
	}
	if got := transcriptcheck.List(base, time.Now()); len(got) != 1 || got[0].SessionID != "sess-1" {
		t.Errorf("recorded = %+v", got)
	}
}

func TestSetupStatusWarnsAboutMissingTranscripts(t *testing.T) {
	isolatedHome(t)
	st := callTool(t, "setup_status", `{}`)["structuredContent"].(map[string]interface{})
	if _, ok := st["warnings"]; ok {
		t.Fatalf("warnings present with nothing recorded: %v", st)
	}

	transcriptcheck.Observe(client.ConfigDir(), "0fb10889", "", "/repo/timmy", time.Now())
	st = callTool(t, "setup_status", `{}`)["structuredContent"].(map[string]interface{})
	warnings, _ := st["warnings"].([]interface{})
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "transcript saving is off for session 0fb10889") ||
		!strings.Contains(warnings[0].(string), "CLAUDE_CODE_FORCE_SESSION_PERSISTENCE=1") {
		t.Errorf("warnings = %v", st["warnings"])
	}
	sessions, _ := st["sessions_without_transcript"].([]interface{})
	if len(sessions) != 1 || sessions[0].(map[string]interface{})["cwd"] != "/repo/timmy" {
		t.Errorf("sessions_without_transcript = %v", st["sessions_without_transcript"])
	}
}

// A headless runner can leave dozens of transcript-less sessions; setup_status
// and status collapse them into one warning with a count.
func TestManyMissingTranscriptsCollapse(t *testing.T) {
	isolatedHome(t)
	base := client.ConfigDir()
	now := time.Now()
	for i := 0; i < 73; i++ {
		transcriptcheck.Observe(base, fmt.Sprintf("s%02d", i), "", "/repo", now.Add(time.Duration(i)*time.Second))
	}
	st := callTool(t, "setup_status", `{}`)["structuredContent"].(map[string]interface{})
	warnings, _ := st["warnings"].([]interface{})
	if len(warnings) != 1 {
		t.Fatalf("want one warning, got %d: %v", len(warnings), warnings)
	}
	w := warnings[0].(string)
	for _, want := range []string{"73 Claude Code sessions", "s72, s71, s70", "CLAUDE_CODE_FORCE_SESSION_PERSISTENCE=1"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
	if n, _ := st["sessions_without_transcript_count"].(float64); n != 73 {
		t.Errorf("count = %v", st["sessions_without_transcript_count"])
	}
	if s, _ := st["sessions_without_transcript"].([]interface{}); len(s) != transcriptcheck.ShowNewest {
		t.Errorf("list should hold the newest %d, got %d", transcriptcheck.ShowNewest, len(s))
	}

	var buf bytes.Buffer
	printMissingTranscripts(&buf, transcriptcheck.List(base, now.Add(time.Minute)))
	out := buf.String()
	if lines := strings.Count(out, "\n"); lines > 7 {
		t.Errorf("status printed %d lines:\n%s", lines, out)
	}
	if !strings.Contains(out, "…and 70 more") {
		t.Errorf("status lacks the remainder count:\n%s", out)
	}
}

func TestPrintMissingTranscripts(t *testing.T) {
	var buf bytes.Buffer
	printMissingTranscripts(&buf, nil)
	if buf.Len() != 0 {
		t.Errorf("printed with no entries: %q", buf.String())
	}
	printMissingTranscripts(&buf, []transcriptcheck.Entry{{SessionID: "abc", Cwd: "/r", FirstSeen: time.Now()}})
	out := buf.String()
	for _, want := range []string{"1 Claude Code session(s)", "abc in /r", "CLAUDE_CODE_FORCE_SESSION_PERSISTENCE=1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
