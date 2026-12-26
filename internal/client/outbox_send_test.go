package client

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/envelope"
	"github.com/promptconduit/cli/internal/eventlog"
)

// A send that exhausts its retries is queued; the next successful send from
// the detached path replays it (same event_id, single attempt).
func TestFailedSendIsQueuedThenReplayed(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, string(body))
		mu.Unlock()
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	c := retryTestClient(t, srv, 5)
	eventlog.SetEnabled(true)
	t.Cleanup(func() { eventlog.SetEnabled(false) })

	first := `{"schema":2,"event_id":"queued-1","hook_event":"Stop","captured_at":"` +
		time.Now().UTC().Format(time.RFC3339) + `"}`
	if err := c.sendEnvelopeWithRetry([]byte(first)); err == nil {
		t.Fatal("want failure while the server is down")
	}
	if eventlog.OutboxCount(srv.URL) != 1 {
		t.Fatalf("outbox = %d, want the failed envelope queued", eventlog.OutboxCount(srv.URL))
	}

	down.Store(false)
	second := `{"schema":2,"event_id":"live-2","hook_event":"Stop"}`
	if err := c.sendEnvelopeWithRetry([]byte(second)); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if eventlog.OutboxCount(srv.URL) != 0 {
		t.Fatalf("outbox = %d, want it drained after a success", eventlog.OutboxCount(srv.URL))
	}
	mu.Lock()
	last := seen[len(seen)-1]
	mu.Unlock()
	if last != first {
		t.Fatalf("last request = %s, want the replayed envelope", last)
	}
	if st := eventlog.LoadStatus(); st.Replayed != 1 {
		t.Fatalf("replayed = %d, want 1", st.Replayed)
	}
}

// A prompt with an image is queued too when its send fails, without the file.
func TestFailedSendWithAttachmentsIsQueued(t *testing.T) {
	for status, want := range map[int]int{503: 1, 400: 0, 201: 0} {
		srv, _ := statusSequence(t, status)
		c := retryTestClient(t, srv, 5)
		eventlog.SetEnabled(true)
		t.Cleanup(func() { eventlog.SetEnabled(false) })

		env := envelope.NewWithAttachments("test", "claude-code", "UserPromptSubmit", "s", "", []byte(`{"prompt":"look"}`), nil,
			[]envelope.AttachmentMetadata{{AttachmentID: "picture-1", Filename: "x.png"}})
		c.SendEnvelopeWithAttachments(env, []AttachmentData{{AttachmentID: "picture-1", Filename: "x.png", Data: []byte("x")}})
		if got := eventlog.OutboxCount(srv.URL); got != want {
			t.Errorf("status %d: outbox = %d, want %d", status, got, want)
			continue
		}
		if want == 0 {
			continue
		}
		queued, err := os.ReadFile(eventlog.OutboxPath(srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(queued), env.EventID) || !strings.Contains(string(queued), "look") || strings.Contains(string(queued), "picture-1") {
			t.Errorf("queued envelope = %s", queued)
		}
		if len(env.Attachments) != 1 {
			t.Error("the caller's envelope was changed")
		}
	}
}

// 4xx is permanent: never queued.
func TestRejectedSendIsNotQueued(t *testing.T) {
	srv, _ := statusSequence(t, 400)
	c := retryTestClient(t, srv, 5)
	eventlog.SetEnabled(true)
	t.Cleanup(func() { eventlog.SetEnabled(false) })
	_ = c.sendEnvelopeWithRetry([]byte(testEnvelope))
	if eventlog.OutboxCount(srv.URL) != 0 {
		t.Fatal("a 4xx must not be queued for replay")
	}
}

func TestReplayOutcome(t *testing.T) {
	cases := []struct {
		status int
		err    error
		want   eventlog.ReplayResult
	}{
		{201, nil, eventlog.ReplayDelivered},
		{400, errors.New("x"), eventlog.ReplayRejected},
		{404, errors.New("x"), eventlog.ReplayRejected}, // unlisted 4xx: permanent, not a queue blocker
		{409, errors.New("x"), eventlog.ReplayRejected},
		{422, errors.New("x"), eventlog.ReplayRejected},
		{401, errors.New("x"), eventlog.ReplayStop}, // auth may clear: keep it
		{403, errors.New("x"), eventlog.ReplayStop},
		{408, errors.New("x"), eventlog.ReplayStop},
		{500, errors.New("x"), eventlog.ReplaySkip}, // this envelope only
		{502, errors.New("x"), eventlog.ReplaySkip},
		{503, errors.New("x"), eventlog.ReplayStop}, // server-level
		{504, errors.New("x"), eventlog.ReplayStop},
		{429, errors.New("x"), eventlog.ReplayStop},
		{0, errors.New("x"), eventlog.ReplayStop},
	}
	for _, c := range cases {
		if got := replayOutcome(c.status, c.err); got != c.want {
			t.Errorf("replayOutcome(%d) = %v, want %v", c.status, got, c.want)
		}
	}
}

// What gets queued matches what replay keeps: anything replay would remove as
// permanent is never queued, and everything it would keep is.
func TestReplayableMatchesReplayOutcome(t *testing.T) {
	for status := 400; status < 600; status++ {
		if http.StatusText(status) == "" {
			continue
		}
		queued := replayable(status)
		permanent := replayOutcome(status, errors.New("x")) == eventlog.ReplayRejected
		if queued == permanent {
			t.Errorf("status %d: replayable=%v but replay permanent=%v", status, queued, permanent)
		}
	}
}
