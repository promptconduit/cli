package client

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Secrets a user might paste into a prompt or a command might print. Built
// at runtime so this file holds no literal that looks like a real key.
var syncTestSecrets = []string{
	"sk-ant-api03-" + strings.Repeat("A1b2", 10),
	"sk-proj-" + strings.Repeat("Z9y8", 8),
	"sk_" + strings.Repeat("0123456789abcdef", 4),
	"pc_" + strings.Repeat("c3D4", 8),
	"AKIA" + strings.Repeat("Z9Y8", 4),
	"ghp_" + strings.Repeat("Q", 36),
	"ghr_" + strings.Repeat("R", 76),
	"github_pat_" + strings.Repeat("S", 22) + "_" + strings.Repeat("T", 59),
	"ghs_123456_eyJ" + strings.Repeat("U", 30) + ".eyJ" + strings.Repeat("V", 30) + "." + strings.Repeat("W", 30),
}

func newSyncSink(t *testing.T, reply string) (*Client, *[]byte) {
	t.Helper()
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return NewClient(&Config{APIURL: srv.URL, APIKey: "k", TimeoutSeconds: 5}, "test"), &got
}

func transcriptLine(secret string) string {
	return `{"type":"user","message":{"role":"user","content":"use ` + secret + ` or\n` + secret + `\t` + secret + `\r` + secret + `\u001b[0m\u001b[32m` + secret + `\u001b[0m please"},"api_key":"hunter2-plain"}`
}

const cleanTranscriptLine = `{"type":"assistant","message":{"content":"nothing secret here","usage":{"input_tokens":12}}}`

func syncTestMessages() []RawTranscriptMessage {
	var msgs []RawTranscriptMessage
	for i, s := range syncTestSecrets {
		msgs = append(msgs, RawTranscriptMessage{RawJSON: transcriptLine(s), Sequence: i})
	}
	return append(msgs, RawTranscriptMessage{RawJSON: cleanTranscriptLine, Sequence: len(msgs)})
}

func assertMaskedMessages(t *testing.T, body []byte) {
	t.Helper()
	for _, s := range syncTestSecrets {
		if strings.Contains(string(body), s) {
			t.Errorf("upload carried a secret in full: %s...", s[:8])
		}
	}
	if strings.Contains(string(body), "hunter2-plain") {
		t.Error(`upload carried an "api_key" value in full`)
	}
	var req struct {
		RawMessages []RawTranscriptMessage `json:"raw_messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("request is not JSON: %v", err)
	}
	if len(req.RawMessages) != len(syncTestSecrets)+1 {
		t.Fatalf("got %d messages, want %d", len(req.RawMessages), len(syncTestSecrets)+1)
	}
	for i, m := range req.RawMessages {
		if !json.Valid([]byte(m.RawJSON)) {
			t.Errorf("message %d is no longer valid JSON: %s", i, m.RawJSON)
		}
	}
	if last := req.RawMessages[len(req.RawMessages)-1].RawJSON; last != cleanTranscriptLine {
		t.Errorf("clean line changed: %s", last)
	}
}

func TestSyncTranscriptRawMasksSecrets(t *testing.T) {
	c, got := newSyncSink(t, `{}`)
	msgs := syncTestMessages()
	orig := msgs[0].RawJSON
	if _, err := c.SyncTranscriptRaw(&RawTranscriptSyncRequest{SessionID: "s", Tool: "claude-code", RawMessages: msgs}); err != nil {
		t.Fatal(err)
	}
	assertMaskedMessages(t, *got)
	if msgs[0].RawJSON != orig {
		t.Error("caller's messages were modified")
	}
}

func TestUploadChunkMasksSecrets(t *testing.T) {
	c, got := newSyncSink(t, `{"received":true}`)
	if _, err := c.UploadChunk(&ChunkedUploadRequest{UploadID: "u", RawMessages: syncTestMessages()}); err != nil {
		t.Fatal(err)
	}
	assertMaskedMessages(t, *got)
}

func TestSyncPlanMasksSecrets(t *testing.T) {
	c, got := newSyncSink(t, `{"plan_id":"p"}`)
	content := "# Plan\n\nexport ANTHROPIC_API_KEY=" + syncTestSecrets[0] + "\n"
	if _, err := c.SyncPlan(&PlanSyncRequest{Tool: "claude-code", Filename: "p.md", Content: content}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(*got), syncTestSecrets[0]) {
		t.Error("plan upload carried a secret in full")
	}
	if !strings.Contains(string(*got), "# Plan") {
		t.Error("plan content lost")
	}
}
