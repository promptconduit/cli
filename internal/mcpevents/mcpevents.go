// Package mcpevents records how agents use `promptconduit mcp`: which agent
// app started a session and which tool it called. It is OFF by default and
// only `promptconduit telemetry on` (or PROMPTCONDUIT_TELEMETRY=1) turns it
// on; an MCP tool call can never turn it on. `promptconduit mcp --offline`,
// PROMPTCONDUIT_TELEMETRY=0 and DO_NOT_TRACK=1 always win.
//
// A batch carries exactly the fields in Batch and Event: a random install id
// (separate from the daily ping's, reset by `promptconduit telemetry reset`),
// the CLI version, the OS family, the agent app's name and version from MCP
// initialize, and per event the event name, the tool name, whether it failed
// and a coarse latency bucket. Never tool arguments or results, costs,
// session or transcript content, prompts, paths, repo/branch/file names,
// model names, or team or account names.
//
// Sends are batched (20 events, 5 minutes, or session end), run in the
// background with a short timeout, and their errors are dropped: a tool call
// never waits on them.
package mcpevents

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// Path is the public endpoint batches are POSTed to.
	Path = "/v1/mcp-events"

	EventSessionStart = "mcp_session_start"
	EventToolCalled   = "mcp_tool_called"

	// BatchSize and FlushEvery bound how long an event waits before sending.
	BatchSize  = 20
	FlushEvery = 5 * time.Minute

	sendTimeout  = 3 * time.Second
	closeTimeout = 2 * time.Second
	maxSlugLen   = 32
)

// Batch is the complete JSON body of POST /v1/mcp-events. Every key is
// pinned by a test; add one only alongside the README and privacy page.
type Batch struct {
	V             int     `json:"v"`
	InstallID     string  `json:"install_id"`
	Version       string  `json:"version"`
	OS            string  `json:"os"`
	Client        string  `json:"client"`
	ClientVersion string  `json:"client_version,omitempty"`
	Events        []Event `json:"events"`
}

// Event is one usage event. Tool, Error and Latency are set on
// mcp_tool_called only.
type Event struct {
	Event   string `json:"event"`
	Tool    string `json:"tool,omitempty"`
	Error   bool   `json:"error,omitempty"`
	Latency string `json:"latency,omitempty"`
}

var slugRE = regexp.MustCompile(`^[a-z0-9._+-]{1,32}$`)

// Slug lowercases s and turns spaces into dashes; anything still outside
// [a-z0-9._+-] (or longer than 32) becomes "other". Empty stays empty.
func Slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), "-")
	if !slugRE.MatchString(s) {
		return "other"
	}
	return s
}

// OSFamily maps runtime.GOOS to macos, linux, windows or other.
func OSFamily(goos string) string {
	switch goos {
	case "darwin":
		return "macos"
	case "linux", "windows":
		return goos
	}
	return "other"
}

// LatencyBucket is the coarse duration recorded with a tool call.
func LatencyBucket(d time.Duration) string {
	switch {
	case d < time.Second:
		return "lt1s"
	case d < 10*time.Second:
		return "1-10s"
	}
	return "10s+"
}

// Sender delivers one batch. It must respect ctx and may fail silently.
type Sender func(ctx context.Context, b Batch)

// HTTPSender POSTs batches to apiURL + Path. Responses and errors are ignored.
func HTTPSender(hc *http.Client, apiURL, userAgent string) Sender {
	if hc == nil {
		hc = http.DefaultClient
	}
	url := strings.TrimRight(apiURL, "/") + Path
	return func(ctx context.Context, b Batch) {
		body, err := json.Marshal(b)
		if err != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", userAgent)
		resp, err := hc.Do(req)
		if err != nil {
			return
		}
		_ = resp.Body.Close()
	}
}

// Recorder buffers events for one MCP session. Its methods are safe for
// concurrent use and never block on the network, except Close, which waits
// up to two seconds for the last batch.
type Recorder struct {
	installID, version, os string
	send                   Sender

	mu            sync.Mutex
	client        string
	clientVersion string
	pending       []Event
	closed        bool
	wg            sync.WaitGroup
	stop          chan struct{}
}

// New returns a recorder that flushes every FlushEvery until Close.
func New(installID, version, goos string, send Sender) *Recorder {
	r := &Recorder{installID: installID, version: version, os: OSFamily(goos), send: send, stop: make(chan struct{})}
	go r.tick()
	return r
}

func (r *Recorder) tick() {
	t := time.NewTicker(FlushEvery)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			r.flush(false)
		}
	}
}

// OnInitialize records mcp_session_start with the agent app's name and version.
func (r *Recorder) OnInitialize(name, version string) {
	r.mu.Lock()
	r.client = Slug(name)
	if r.client == "" {
		r.client = "other"
	}
	r.clientVersion = Slug(version)
	if r.clientVersion == "other" {
		r.clientVersion = ""
	}
	r.mu.Unlock()
	r.add(Event{Event: EventSessionStart})
}

// OnToolCall records mcp_tool_called for a registered tool.
func (r *Recorder) OnToolCall(tool string, failed bool, took time.Duration) {
	r.add(Event{Event: EventToolCalled, Tool: Slug(tool), Error: failed, Latency: LatencyBucket(took)})
}

func (r *Recorder) add(e Event) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.pending = append(r.pending, e)
	full := len(r.pending) >= BatchSize
	r.mu.Unlock()
	if full {
		r.flush(false)
	}
}

// flush sends what is pending: in the background, or (wait) before returning.
func (r *Recorder) flush(wait bool) {
	r.mu.Lock()
	if len(r.pending) == 0 {
		r.mu.Unlock()
		return
	}
	client := r.client
	if client == "" {
		client = "other"
	}
	b := Batch{V: 1, InstallID: r.installID, Version: r.version, OS: r.os, Client: client, ClientVersion: r.clientVersion, Events: r.pending}
	r.pending = nil
	r.mu.Unlock()

	timeout := sendTimeout
	if wait {
		timeout = closeTimeout
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		r.send(ctx, b)
	}()
	if wait {
		r.wg.Wait()
	}
}

// Close sends the last batch and stops the timer. Later events are dropped.
func (r *Recorder) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	close(r.stop)
	r.flush(true)
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.wg.Wait()
}
