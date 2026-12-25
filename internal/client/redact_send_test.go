package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/promptconduit/cli/internal/envelope"
)

// Secrets a user might paste into a prompt or a shell command. The local event
// log masks them (eventlog.RedactBody); what is uploaded must too.
var uploadSecrets = []string{
	"sk-ant-api03-" + strings.Repeat("Z", 40),
	"sk-proj-" + strings.Repeat("Y", 40),
	"sk_" + strings.Repeat("a1", 32),
	"pc_" + strings.Repeat("c3D4", 8),
	"AKIA" + strings.Repeat("Z9Y8", 4),
	"ghp_" + strings.Repeat("Q", 36),
	"ghr_" + strings.Repeat("R", 76),
	"github_pat_" + strings.Repeat("S", 22) + "_" + strings.Repeat("T", 59),
	"ghs_123456_eyJ" + strings.Repeat("U", 30) + ".eyJ" + strings.Repeat("V", 30) + "." + strings.Repeat("W", 30),
}

func secretPayload() []byte {
	return []byte(`{"prompt":"export ANTHROPIC_API_KEY=` + uploadSecrets[0] +
		` OPENAI_API_KEY=` + uploadSecrets[1] +
		` and promptconduit config set --api-key=` + uploadSecrets[2] +
		` lines:\n` + strings.Join(uploadSecrets, `\n`) +
		`\t` + strings.Join(uploadSecrets, `\t`) +
		`\r` + strings.Join(uploadSecrets, `\r`) +
		`\u001b[32m` + strings.Join(uploadSecrets, `\u001b[0m\u001b[1;32m`) + `\u001b[0m"}`)
}

// captureServer records every request body it receives.
func captureServer(t *testing.T, status int, reply string) (*httptest.Server, func() string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(bodies, "\n")
	}
}

func assertMasked(t *testing.T, sent string) {
	t.Helper()
	if sent == "" {
		t.Fatal("nothing was sent")
	}
	for _, s := range uploadSecrets {
		if strings.Contains(sent, s) {
			t.Errorf("upload contains an unmasked secret %q…", s[:10])
		}
	}
	if !strings.Contains(sent, "***REDACTED***") {
		t.Error("upload carries no redaction mask")
	}
}

func TestSingleSendMasksSecrets(t *testing.T) {
	srv, sent := captureServer(t, http.StatusAccepted, `{"status":"queued"}`)
	c := NewClient(&Config{APIURL: srv.URL, APIKey: "test", TimeoutSeconds: 5}, "test")
	env := envelope.New("test", "claude-code", "UserPromptSubmit", "s", "p", secretPayload(), nil)
	envJSON, err := env.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.attemptEventSend(envJSON); err != nil {
		t.Fatal(err)
	}
	assertMasked(t, sent())
}

func TestBatchSendMasksSecrets(t *testing.T) {
	srv, sent := captureServer(t, http.StatusOK, `{"accepted":1,"results":[]}`)
	c := NewClient(&Config{APIURL: srv.URL, APIKey: "test", TimeoutSeconds: 5}, "test")
	env := envelope.New("test", "claude-code", "UserPromptSubmit", "s", "p", secretPayload(), nil)
	envJSON, err := env.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	// A spool line written before uploads were masked is masked on the way out.
	if _, _, err := c.postBatch(context.Background(), [][]byte{envJSON, envJSON}); err != nil {
		t.Fatal(err)
	}
	assertMasked(t, sent())
}

func TestAttachmentSendMasksSecrets(t *testing.T) {
	srv, sent := captureServer(t, http.StatusCreated, `{"status":"processed"}`)
	c := NewClient(&Config{APIURL: srv.URL, APIKey: "test", TimeoutSeconds: 5}, "test")
	env := envelope.New("test", "claude-code", "UserPromptSubmit", "s", "p", secretPayload(), nil)
	resp := c.SendEnvelopeWithAttachments(env, nil)
	if !resp.Success {
		t.Fatalf("send failed: %s", resp.Error)
	}
	assertMasked(t, sent())
}

func TestRedactForSendKeepsCleanEnvelopes(t *testing.T) {
	env := envelope.New("test", "claude-code", "Stop", "s", "p", []byte(`{"a":1}`), nil)
	envJSON, err := env.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if got := redactForSend(envJSON); string(got) != string(envJSON) {
		t.Errorf("clean envelope changed:\n got %s\nwant %s", got, envJSON)
	}
}
