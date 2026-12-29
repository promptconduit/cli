package client

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func transcriptLine(secret string) string {
	return `{"type":"user","message":{"role":"user","content":"use ` + secret + ` or\n` + secret + `\t` + secret + `\r` + secret + `\u001b[0m\u001b[32m` + secret + `\u001b[0m please"},"api_key":"hunter2-plain"}`
}

const cleanTranscriptLine = `{"type":"assistant","message":{"content":"nothing secret here","usage":{"input_tokens":12}}}`

func syncTestMessages() []RawTranscriptMessage {
	var msgs []RawTranscriptMessage
	for i, s := range uploadSecrets {
		msgs = append(msgs, RawTranscriptMessage{RawJSON: transcriptLine(s), Sequence: i})
	}
	return append(msgs, RawTranscriptMessage{RawJSON: cleanTranscriptLine, Sequence: len(msgs)})
}

func assertMaskedMessages(t *testing.T, body string) {
	t.Helper()
	for _, s := range uploadSecrets {
		if strings.Contains(body, s) {
			t.Errorf("upload carried a secret in full: %s...", s[:8])
		}
	}
	if strings.Contains(body, "hunter2-plain") {
		t.Error(`upload carried an "api_key" value in full`)
	}
	var req struct {
		RawMessages []RawTranscriptMessage `json:"raw_messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("request is not JSON: %v", err)
	}
	if len(req.RawMessages) != len(uploadSecrets)+1 {
		t.Fatalf("got %d messages, want %d", len(req.RawMessages), len(uploadSecrets)+1)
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
	srv, sent := captureServer(t, http.StatusOK, `{}`)
	c := NewClient(&Config{APIURL: srv.URL, APIKey: "k", TimeoutSeconds: 5}, "test")
	msgs := syncTestMessages()
	orig := msgs[0].RawJSON
	if _, err := c.SyncTranscriptRaw(&RawTranscriptSyncRequest{SessionID: "s", Tool: "claude-code", RawMessages: msgs}); err != nil {
		t.Fatal(err)
	}
	assertMaskedMessages(t, sent())
	if msgs[0].RawJSON != orig {
		t.Error("caller's messages were modified")
	}
}

func TestUploadChunkMasksSecrets(t *testing.T) {
	srv, sent := captureServer(t, http.StatusOK, `{"received":true}`)
	c := NewClient(&Config{APIURL: srv.URL, APIKey: "k", TimeoutSeconds: 5}, "test")
	if _, err := c.UploadChunk(&ChunkedUploadRequest{UploadID: "u", RawMessages: syncTestMessages()}); err != nil {
		t.Fatal(err)
	}
	assertMaskedMessages(t, sent())
}

func TestSyncPlanMasksSecrets(t *testing.T) {
	srv, sent := captureServer(t, http.StatusOK, `{"plan_id":"p"}`)
	c := NewClient(&Config{APIURL: srv.URL, APIKey: "k", TimeoutSeconds: 5}, "test")
	content := "# Plan\n\nexport ANTHROPIC_API_KEY=" + uploadSecrets[0] + "\n"
	if _, err := c.SyncPlan(&PlanSyncRequest{Tool: "claude-code", Filename: "p.md", Content: content}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sent(), uploadSecrets[0]) {
		t.Error("plan upload carried a secret in full")
	}
	if !strings.Contains(sent(), "# Plan") {
		t.Error("plan content lost")
	}
}
