package mcpevents

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"claude-code":           "claude-code",
		"Claude Code":           "claude-code",
		"cursor-vscode":         "cursor-vscode",
		"gemini-cli-mcp-client": "gemini-cli-mcp-client",
		"2.1.0+build":           "2.1.0+build",
		"":                      "",
		"/Users/me/x":           "other",
		"name@host":             "other",
		"a-very-long-client-name-over-thirty-two-chars": "other",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuckets(t *testing.T) {
	if LatencyBucket(200*time.Millisecond) != "lt1s" || LatencyBucket(3*time.Second) != "1-10s" || LatencyBucket(time.Minute) != "10s+" {
		t.Fatal("latency buckets")
	}
	if OSFamily("darwin") != "macos" || OSFamily("linux") != "linux" || OSFamily("freebsd") != "other" {
		t.Fatal("os family")
	}
}

type capture struct {
	mu      sync.Mutex
	batches []Batch
}

func (c *capture) send(_ context.Context, b Batch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.batches = append(c.batches, b)
}

func (c *capture) n() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.batches)
}

func TestRecorderBatchesAndFlushesOnClose(t *testing.T) {
	c := &capture{}
	r := New("id", "1.0.0", "darwin", c.send)
	r.OnInitialize("Cursor VSCode", "1.2.3")
	for i := 0; i < BatchSize-1; i++ {
		r.OnToolCall("team_spend", i%2 == 0, time.Millisecond)
	}
	// 20 events: the batch goes out without waiting for the timer.
	deadline := time.Now().Add(2 * time.Second)
	for c.n() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if c.n() != 1 || len(c.batches[0].Events) != BatchSize {
		t.Fatalf("want one full batch, got %d batches", c.n())
	}
	b := c.batches[0]
	if b.Client != "cursor-vscode" || b.ClientVersion != "1.2.3" || b.OS != "macos" || b.V != 1 {
		t.Fatalf("batch = %+v", b)
	}
	r.OnToolCall("session_cost", false, time.Millisecond)
	r.Close()
	if c.n() != 2 || len(c.batches[1].Events) != 1 {
		t.Fatalf("Close should flush the rest, got %d batches", c.n())
	}
	r.OnToolCall("after_close", false, 0)
	r.Close()
	if c.n() != 2 {
		t.Fatal("events after Close must be dropped")
	}
}

func TestRecorderSendsNothingWithoutEvents(t *testing.T) {
	c := &capture{}
	New("id", "1.0.0", "linux", c.send).Close()
	if c.n() != 0 {
		t.Fatal("empty session sent a batch")
	}
}
