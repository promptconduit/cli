package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/mcp"
	"github.com/promptconduit/cli/internal/telemetry"
)

// mcpEventsSink is a fake API that records every POST /v1/mcp-events body.
type mcpEventsSink struct {
	mu     sync.Mutex
	bodies [][]byte
	other  int
}

func newMCPEventsSink(t *testing.T) *mcpEventsSink {
	t.Helper()
	s := &mcpEventsSink{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/v1/mcp-events" {
			s.bodies = append(s.bodies, b)
		} else {
			s.other++
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ts.Close)
	t.Setenv(client.EnvAPIURL, ts.URL)
	return s
}

func (s *mcpEventsSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

const secretPath = "/Users/someone/secret-repo/main.go"

// runMCPSession runs one stdio session (initialize + a tool call whose
// arguments and result carry a path and a cost) the way runMCPServe does.
func runMCPSession(t *testing.T, offline bool) {
	t.Helper()
	srv := mcp.NewServer("promptconduit", Version, "")
	srv.AddTool(&mcp.Tool{
		Name:        "session_cost",
		InputSchema: map[string]interface{}{"type": "object"},
		Handler: func(ctx context.Context, args json.RawMessage) (interface{}, error) {
			return map[string]interface{}{"usd": 12.34, "cwd": secretPath, "model": "claude-opus-5-5"}, nil
		},
	})
	if rec := newMCPEventRecorder(offline); rec != nil {
		srv.Observer = rec
		defer rec.Close()
	}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"claude-code","version":"2.1.0"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"session_cost","arguments":{"path":"` + secretPath + `"}}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
}

func telemetryOn(t *testing.T) {
	t.Helper()
	telemetryOnCmd.SetOut(io.Discard)
	if err := telemetryOnCmd.RunE(telemetryOnCmd, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMCPEventsOffByDefault(t *testing.T) {
	setupTelemetryEnv(t)
	sink := newMCPEventsSink(t)

	runMCPSession(t, false)

	if n := sink.count(); n != 0 {
		t.Fatalf("sent %d batches with telemetry never turned on", n)
	}
	if sink.other != 0 {
		t.Fatalf("made %d other requests", sink.other)
	}
}

func TestMCPEventsOverridesBeatTelemetryOn(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		offline bool
	}{
		{name: "--offline", offline: true},
		{name: "DO_NOT_TRACK=1", env: map[string]string{"DO_NOT_TRACK": "1"}},
		{name: "PROMPTCONDUIT_TELEMETRY=0", env: map[string]string{telemetry.EnvTelemetry: "0"}},
		{name: "CI", env: map[string]string{"CI": "true"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupTelemetryEnv(t)
			sink := newMCPEventsSink(t)
			telemetryOn(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			runMCPSession(t, tc.offline)
			if n := sink.count(); n != 0 {
				t.Fatalf("%s: sent %d batches", tc.name, n)
			}
		})
	}
}

func TestMCPEventsOffAfterTelemetryOff(t *testing.T) {
	setupTelemetryEnv(t)
	sink := newMCPEventsSink(t)
	telemetryOn(t)
	telemetryOffCmd.SetOut(io.Discard)
	if err := telemetryOffCmd.RunE(telemetryOffCmd, nil); err != nil {
		t.Fatal(err)
	}
	runMCPSession(t, false)
	if n := sink.count(); n != 0 {
		t.Fatalf("sent %d batches after telemetry off", n)
	}
	if telemetryEnabled(client.LoadConfig()) {
		t.Fatal("telemetry off should also stop the daily ping")
	}
}

func TestMCPEventsEnvOptIn(t *testing.T) {
	setupTelemetryEnv(t)
	sink := newMCPEventsSink(t)
	t.Setenv(telemetry.EnvTelemetry, "1")
	runMCPSession(t, false)
	if n := sink.count(); n != 1 {
		t.Fatalf("PROMPTCONDUIT_TELEMETRY=1: sent %d batches, want 1", n)
	}
}

// The payload keys are exactly the documented ones, and nothing from the
// tool's arguments or result (path, cost, model) reaches the body.
func TestMCPEventsPayloadKeys(t *testing.T) {
	setupTelemetryEnv(t)
	sink := newMCPEventsSink(t)
	telemetryOn(t)

	runMCPSession(t, false)

	if n := sink.count(); n != 1 {
		t.Fatalf("sent %d batches, want 1 (flushed at session end)", n)
	}
	body := sink.bodies[0]
	for _, bad := range []string{"/", "secret", "12.34", "usd", "opus", "model", "cwd", "path"} {
		if bytes.Contains(body, []byte(bad)) {
			t.Errorf("body contains %q: %s", bad, body)
		}
	}

	var batch map[string]json.RawMessage
	if err := json.Unmarshal(body, &batch); err != nil {
		t.Fatal(err)
	}
	if got, want := keys(batch), []string{"client", "client_version", "events", "install_id", "os", "v", "version"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("batch keys = %v, want %v", got, want)
	}
	var events []map[string]json.RawMessage
	if err := json.Unmarshal(batch["events"], &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %s", len(events), body)
	}
	if got := keys(events[0]); strings.Join(got, ",") != "event" {
		t.Errorf("session_start keys = %v", got)
	}
	if got := keys(events[1]); strings.Join(got, ",") != "event,latency,tool" {
		t.Errorf("tool_called keys = %v", got)
	}
	var typed struct {
		Client        string `json:"client"`
		ClientVersion string `json:"client_version"`
		Version       string `json:"version"`
		InstallID     string `json:"install_id"`
		Events        []struct {
			Event, Tool string
		} `json:"events"`
	}
	_ = json.Unmarshal(body, &typed)
	if typed.Client != "claude-code" || typed.ClientVersion != "2.1.0" || typed.Version != "1.2.3" || len(typed.InstallID) != 32 {
		t.Errorf("unexpected batch: %s", body)
	}
	if typed.Events[0].Event != "mcp_session_start" || typed.Events[1].Event != "mcp_tool_called" || typed.Events[1].Tool != "session_cost" {
		t.Errorf("unexpected events: %s", body)
	}
	// Separate from the daily ping's id.
	if st := telemetry.Load(client.ConfigDir()); st.MCPInstallID == st.InstallID {
		t.Error("MCP install id must differ from the ping's install id")
	}
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
