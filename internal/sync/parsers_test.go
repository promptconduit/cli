package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudeParserNeverUsesTheTimeOfParsing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, err := NewClaudeCodeParser()
	if err != nil {
		t.Fatal(err)
	}
	const first, last = "2026-01-02T03:04:05Z", "2026-01-02T03:09:00Z"
	mtime := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	untimed := `{"type":"mode","mode":"plan"}`
	user := func(ts string) string {
		return `{"type":"user","timestamp":"` + ts + `","message":{"content":"hi"}}`
	}
	for name, tc := range map[string]struct {
		lines      []string
		start, end string
		messages   []string
	}{
		"untimed first and last": {
			[]string{`{"type":"summary","summary":"s"}`, untimed, user(first), user(last), untimed},
			first, last, []string{first, first, last, last},
		},
		"none at all": {
			[]string{untimed}, mtime.Format(time.RFC3339), mtime.Format(time.RFC3339), []string{mtime.Format(time.RFC3339)},
		},
	} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeJSONL(t, path, tc.lines...)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		conv, err := p.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if conv.StartedAt != tc.start || conv.EndedAt != tc.end {
			t.Errorf("%s: %s to %s, want %s to %s", name, conv.StartedAt, conv.EndedAt, tc.start, tc.end)
		}
		var got []string
		for _, m := range conv.Messages {
			got = append(got, m.Timestamp)
		}
		if strings.Join(got, " ") != strings.Join(tc.messages, " ") {
			t.Errorf("%s: message times %v, want %v", name, got, tc.messages)
		}
	}
}

func TestCursorParserReadsDisplayTimestamps(t *testing.T) {
	home, p := setupCursorHome(t)
	path := filepath.Join(home, ".cursor", "projects", "demo", "agent-transcripts", "s", "s.jsonl")
	writeJSONL(t, path, strings.Replace(syntheticUserLine, "2026-01-02T03:04:05.000Z", "Tuesday, Jul 21, 2026, 1:22 AM (UTC-4)", 1))
	conv, err := p.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2026-07-21T05:22:00Z"; conv.StartedAt != want || conv.Messages[0].Timestamp != want {
		t.Errorf("StartedAt %q, message %q, want %q", conv.StartedAt, conv.Messages[0].Timestamp, want)
	}
}

// A line longer than 10 MB used to end the read without an error, so a cut-off
// session looked complete.
func TestCodexAndCopilotReadVeryLongLines(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	codex, err := NewCodexParser()
	if err != nil {
		t.Fatal(err)
	}
	copilot, err := NewCopilotParser()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeJSONL(t, path,
		`{"role":"user","content":"`+strings.Repeat("a", 11*1024*1024)+`"}`,
		`{"role":"assistant","content":"after"}`)
	for _, p := range []Parser{codex, copilot} {
		conv, err := p.ParseFile(path)
		if err != nil {
			t.Fatalf("%s: %v", p.GetToolName(), err)
		}
		if len(conv.Messages) != 2 {
			t.Errorf("%s: %d messages, want 2", p.GetToolName(), len(conv.Messages))
		}
	}
}

func TestCodexRepoNameKeepsHyphens(t *testing.T) {
	for path, want := range map[string]string{
		"/h/.codex/my-app/s.jsonl":  "my-app",
		"/h/.codex/plain/s.jsonl":   "plain",
		"/h/.codex/-my-app/s.jsonl": "my-app",

		"/h/.codex/sessions/2026/12/25/rollout.jsonl": "",
	} {
		if got := repoNameFromPath(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}
