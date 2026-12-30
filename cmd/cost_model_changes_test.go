package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/cost"
)

func modelLine(id, ts, model string, sidechain bool) string {
	return fmt.Sprintf(`{"type":"assistant","requestId":%q,"sessionId":"models","isSidechain":%t,"timestamp":%q,"message":{"model":%q,"usage":{"input_tokens":10,"output_tokens":10}}}`+"\n",
		id, sidechain, ts, model)
}

type refuseNetwork struct{ requests []string }

func (r *refuseNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests = append(r.requests, req.URL.String())
	return nil, errors.New("network refused by test")
}

// runModelSession runs `cost session --session models` through the root
// command, so the startup hooks run too, and fails on any HTTP request.
func runModelSession(t *testing.T, main, subagent string) (human string, changes []cost.ModelChange, subagents []cost.SubagentModel) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".claude", "projects", "p")
	files := map[string]string{filepath.Join(dir, "models.jsonl"): main}
	if subagent != "" {
		files[filepath.Join(dir, "models", "subagents", "agent-1.jsonl")] = subagent
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	net := &refuseNetwork{}
	oldTransport, oldSession, oldJSON, oldVersion := http.DefaultTransport, costSession, costJSON, Version
	http.DefaultTransport = net
	// A release version, so no startup hook is skipped just for being "dev".
	Version = "1.0.0"
	t.Cleanup(func() {
		http.DefaultTransport, costSession, costJSON, Version = oldTransport, oldSession, oldJSON, oldVersion
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(os.Stdout)
	})

	// The startup hooks (update check, rate card, telemetry) send from child
	// processes the transport can't see, so they must skip this command.
	if !skipUpdateCheckFor(costSessionCmd) {
		t.Fatal("cost session must skip the background network hooks")
	}
	run := func(extra ...string) []byte {
		var buf bytes.Buffer
		rootCmd.SetOut(&buf)
		costJSON = false
		rootCmd.SetArgs(append([]string{"cost", "session", "--session", "models"}, extra...))
		if err := rootCmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	human = string(run())
	var report struct {
		Changes   []cost.ModelChange   `json:"model_changes"`
		Subagents []cost.SubagentModel `json:"subagent_models"`
	}
	if err := json.Unmarshal(run("--json"), &report); err != nil {
		t.Fatal(err)
	}
	if len(net.requests) > 0 {
		t.Errorf("cost session made network requests: %v", net.requests)
	}
	return human, report.Changes, report.Subagents
}

func TestCostSessionReportsMainThreadModelChange(t *testing.T) {
	human, changes, subagents := runModelSession(t,
		modelLine("a", "2026-12-01T10:00:00Z", "claude-opus-4-8", false)+
			modelLine("b", "2026-12-01T10:01:00Z", "claude-opus-4-8", false)+
			modelLine("c", "2026-12-01T10:02:00Z", "claude-sonnet-5-5", false), "")
	want := cost.ModelChange{Timestamp: "2026-12-01T10:02:00Z", PreviousModel: "claude-opus-4-8", NewModel: "claude-sonnet-5-5"}
	if len(changes) != 1 || changes[0] != want {
		t.Errorf("model_changes = %+v, want [%+v]", changes, want)
	}
	if len(subagents) != 0 {
		t.Errorf("subagent_models = %+v, want empty", subagents)
	}
	for _, s := range []string{"Model changed:", "claude-opus-4-8 → claude-sonnet-5-5", "cannot verify vendor-side routing"} {
		if !strings.Contains(human, s) {
			t.Errorf("output lacks %q:\n%s", s, human)
		}
	}
}

func TestCostSessionSubagentModelIsNotAChange(t *testing.T) {
	human, changes, subagents := runModelSession(t,
		modelLine("a", "2026-12-01T10:00:00Z", "claude-opus-4-8", false)+
			modelLine("b", "2026-12-01T10:02:00Z", "claude-opus-4-8", false),
		modelLine("s", "2026-12-01T10:01:00Z", "claude-sonnet-5-5", true))
	if changes == nil || len(changes) != 0 {
		t.Errorf("model_changes = %#v, want an empty array", changes)
	}
	if len(subagents) != 1 || subagents[0] != (cost.SubagentModel{Model: "claude-sonnet-5-5", Requests: 1}) {
		t.Errorf("subagent_models = %+v", subagents)
	}
	if strings.Contains(human, "Model changed") || strings.Contains(human, "vendor-side") {
		t.Errorf("change line shown without a change:\n%s", human)
	}
	if !strings.Contains(human, "Subagent models (requests): claude-sonnet-5-5 ×1") {
		t.Errorf("output lacks the subagent line:\n%s", human)
	}
}
