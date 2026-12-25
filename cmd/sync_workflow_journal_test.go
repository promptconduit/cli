package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	gosync "sync"
	"testing"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/sync"
)

// TestWorkflowJournalsAreNotUploaded: every workflow writes a journal.jsonl,
// so as transcripts they would all share the session id "journal" and replace
// each other. No sync path uploads them; the workflow agents' own transcripts
// still go.
func TestWorkflowJournalsAreNotUploaded(t *testing.T) {
	for _, mode := range []string{"full", "single-file"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", home)
			t.Setenv(client.EnvLocalOnly, "")

			var mu gosync.Mutex
			var sessions []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/v1/transcripts/sync") {
					var req client.RawTranscriptSyncRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Errorf("decode upload: %v", err)
					}
					mu.Lock()
					sessions = append(sessions, req.SessionID)
					mu.Unlock()
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(client.TranscriptSyncResponse{ConversationID: "c", MessageCount: 1, Status: "created"})
			}))
			defer srv.Close()
			t.Setenv(client.EnvAPIKey, "k")
			t.Setenv(client.EnvAPIURL, srv.URL)

			project := filepath.Join(home, ".claude", "projects", "p")
			workflows := filepath.Join(project, "sess", "subagents", "workflows")
			main := filepath.Join(project, "sess.jsonl")
			journals := []string{
				filepath.Join(workflows, "wf_1", "journal.jsonl"),
				filepath.Join(workflows, "wf_2", "journal.jsonl"),
			}
			const message = `{"type":"user","uuid":"u","timestamp":"2026-12-24T10:00:00Z","message":{"role":"user","content":"hi"}}` + "\n"
			files := map[string]string{
				main: message,
				filepath.Join(workflows, "wf_1", "agent-a.jsonl"): message,
				filepath.Join(workflows, "wf_2", "agent-b.jsonl"): message,
				journals[0]: `{"type":"started","key":"v2:1","agentId":"a"}` + "\n",
				journals[1]: `{"type":"started","key":"v2:2","agentId":"b"}` + "\n",
			}
			for p, content := range files {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			sm, err := sync.NewStateManager()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "full" {
				syncCmd.SetContext(context.Background())
				if err := runSync(syncCmd, []string{"claude-code"}); err != nil {
					t.Fatal(err)
				}
			} else {
				cfg := client.LoadConfig()
				if err := runSingleFileSync(cfg, sm, main, func() {}); err != nil {
					t.Fatal(err)
				}
				// A retry an older version recorded names the journal itself:
				// it uploads nothing and is not retried again.
				sm.AddFailedSync("journal", journals[0], "boom")
				if err := runSingleFileSync(cfg, sm, journals[0], func() {}); err != nil {
					t.Fatal(err)
				}
				if sm.HasFailedSyncForFile(journals[0]) {
					t.Error("the journal's failed-sync record was kept")
				}
			}

			slices.Sort(sessions)
			if want := []string{"agent-a", "agent-b", "sess"}; !slices.Equal(sessions, want) {
				t.Errorf("uploaded sessions = %v, want %v", sessions, want)
			}
		})
	}
}

func TestIsWorkflowJournal(t *testing.T) {
	for path, want := range map[string]bool{
		"/p/sess/subagents/workflows/wf_1/journal.jsonl": true,
		"/p/sess/subagents/workflows/wf_1/agent-a.jsonl": false,
		"/p/sess/subagents/journal.jsonl":                false,
		"/p/journal.jsonl":                               false,
	} {
		if got := sync.IsWorkflowJournal(filepath.FromSlash(path)); got != want {
			t.Errorf("IsWorkflowJournal(%s) = %v, want %v", path, got, want)
		}
	}
}
