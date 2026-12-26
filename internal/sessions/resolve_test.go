package sessions

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestClaudeDescendants(t *testing.T) {
	out := `
89754 35241 zsh
53134 89754 claude
11351 89754 claude
92000 53134 claude
15823 35241 zsh
77777 15823 claude
`
	parents, comms := parseProcessTree(out)
	got := claudeDescendants("89754", parents, comms)
	want := []string{"53134", "11351", "92000"}
	if !reflect.DeepEqual(sortedStrings(got), sortedStrings(want)) {
		t.Fatalf("claudeDescendants\n got: %v\nwant: %v", got, want)
	}
	got2 := claudeDescendants("15823", parents, comms)
	if !reflect.DeepEqual(got2, []string{"77777"}) {
		t.Fatalf("other shell: got %v", got2)
	}
}

func sortedStrings(ss []string) []string {
	cp := append([]string(nil), ss...)
	for i := 0; i < len(cp); i++ {
		for j := i + 1; j < len(cp); j++ {
			if cp[j] < cp[i] {
				cp[i], cp[j] = cp[j], cp[i]
			}
		}
	}
	return cp
}

func TestParseResumeSessionID(t *testing.T) {
	cases := []struct {
		args string
		want string
	}{
		{"claude --resume b7c88043-1234-5678-9abc-def012345678", "b7c88043-1234-5678-9abc-def012345678"},
		{"claude", ""},
		{"/usr/local/bin/claude --resume abc --add-dir /tmp/foo", "abc"},
	}
	for _, tc := range cases {
		if got := parseResumeSessionID(tc.args); got != tc.want {
			t.Fatalf("parseResumeSessionID(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestParseTranscriptSessionID(t *testing.T) {
	root := claudeProjectsDir()
	if root == "" {
		t.Skip("no home dir")
	}
	path := filepath.Join(root, "encoded-dir", "session-uuid-1234.jsonl")
	out := "p53134\nn" + path + "\nn/dev/null\n"
	if got := parseTranscriptSessionID(out); got != "session-uuid-1234" {
		t.Fatalf("got %q", got)
	}
}

func TestEncodeProjectPath(t *testing.T) {
	got := encodeProjectPath("/Users/x/GitHub/foo")
	want := "-Users-x-GitHub-foo"
	if got != want {
		t.Fatalf("encodeProjectPath = %q, want %q", got, want)
	}
}

func TestListRecentTranscripts(t *testing.T) {
	dir := t.TempDir()

	mustTouch := func(name string, mod time.Time) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	mustTouch("older.jsonl", now.Add(-30*time.Minute))
	mustTouch("newer.jsonl", now.Add(-1*time.Minute))

	got := listRecentTranscripts(dir, now.Add(-time.Hour))
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2", len(got))
	}
	if sessionIDFromTranscriptPath(got[0]) != "newer" {
		t.Fatalf("newest first: got %q", got[0])
	}
}

func TestResolveFallbackCandidates_transcript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	projects := filepath.Join(home, ".claude", "projects")
	cwd := "/tmp/my-project"
	projDir := filepath.Join(projects, encodeProjectPath(cwd))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(projDir, "sess-abc.jsonl")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cands := resolveFallbackCandidates("53134", cwd, now)
	if len(cands) != 1 || cands[0].SessionID != "sess-abc" {
		t.Fatalf("got %#v", cands)
	}
}

func TestRecentSessionStartsFromEvents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	lines := []string{
		`{"schema":2,"tool":"claude-code","hook_event":"SessionStart","session_id":"old","captured_at":"2026-07-01T10:00:00Z","raw_event":{"cwd":"/a"}}`,
		`{"schema":2,"tool":"claude-code","hook_event":"SessionStart","session_id":"new","captured_at":"2026-07-01T12:00:00Z","raw_event":{"cwd":"/a"}}`,
		`{"schema":2,"tool":"cursor","hook_event":"sessionStart","session_id":"c1","captured_at":"2026-07-01T12:00:00Z","raw_event":{"cwd":"/a"}}`,
	}
	if err := os.WriteFile(path, []byte(stringsJoin(lines)), 0o644); err != nil {
		t.Fatal(err)
	}
	now, _ := time.Parse(time.RFC3339, "2026-07-01T13:00:00Z")
	got, err := recentSessionStartsFromEvents(path, "/a", now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"new", "old"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v want %#v", got, want)
	}
}

func TestDedupeCandidates(t *testing.T) {
	in := []ResolveCandidate{
		{SessionID: "a", PID: "1"},
		{SessionID: "a", PID: "2"},
		{SessionID: "b", PID: "3"},
	}
	got := dedupeCandidates(in)
	if len(got) != 2 || got[0].SessionID != "a" || got[1].SessionID != "b" {
		t.Fatalf("got %#v", got)
	}
}

func stringsJoin(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += "\n"
		}
		out += s
	}
	return out + "\n"
}

// Two claude processes in one folder: when both name their session, only those
// two are candidates, each with its own pid. When one doesn't, the recent
// sessions of the folder are offered.
func TestResolveTwoSessionsInOneFolder(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("macOS and Linux only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := "/tmp/my-project"
	dir := filepath.Join(home, ".claude", "projects", encodeProjectPath(cwd))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"A", "B", "idle"} {
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	resolve := func(args map[string]string) ResolveResult {
		return resolveFromShellPID("10", resolveProbe{
			ps:       func(context.Context) (string, error) { return "10 1 zsh\n11 10 claude\n12 10 claude\n", nil },
			procArgs: func(_ context.Context, pid string) (string, error) { return args[pid], nil },
			lsof:     func(context.Context, string) (string, error) { return "", nil },
			procCwd:  func(context.Context, string) (string, error) { return cwd, nil },
			now:      time.Now,
		})
	}

	got := resolve(map[string]string{"11": "claude --resume A", "12": "claude --resume B"})
	pids := map[string]string{}
	for _, c := range got.Candidates {
		pids[c.SessionID] = c.PID
	}
	if !got.Ambiguous || len(pids) != 2 || pids["A"] != "11" || pids["B"] != "12" {
		t.Errorf("both known: %+v", got)
	}

	got = resolve(map[string]string{"11": "claude --resume A", "12": "claude"})
	if !got.Ambiguous || len(got.Candidates) != 3 {
		t.Errorf("one unknown: %+v", got)
	}
}
