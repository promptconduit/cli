package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// usageFixture has two MCP servers, one skill, one non-MCP tool and an old call.
// Every input and output string contains SECRET.
var usageFixture = strings.Join([]string{
	// alpha/search: logged by PostToolUse and again by its batch.
	`{"hook_event":"PostToolUse","session_id":"s1","captured_at":"2026-12-20T10:00:00Z","raw_event":{"tool_name":"mcp__alpha__search","tool_use_id":"t1","tool_input":{"q":"SECRET-in"},"tool_response":[{"type":"text","text":"SECRET-out"}]}}`,
	`{"hook_event":"PostToolBatch","session_id":"s1","captured_at":"2026-12-20T10:00:01Z","raw_event":{"tool_calls":[{"tool_name":"mcp__alpha__search","tool_use_id":"t1","tool_input":{"q":"SECRET-in"},"tool_response":"SECRET-out"}]}}`,
	`{"hook_event":"PostToolUseFailure","session_id":"s2","captured_at":"2026-12-21T10:00:00Z","raw_event":{"tool_name":"mcp__alpha__fetch","tool_use_id":"t2","tool_input":{"url":"SECRET-in"},"error":"SECRET-err"}}`,
	`{"hook_event":"PostToolUse","session_id":"s2","captured_at":"2026-12-21T11:00:00Z","raw_event":{"tool_name":"mcp__beta__run","tool_use_id":"t3","tool_input":{"cmd":"SECRET-in"},"tool_response":{"isError":true,"text":"SECRET-out"}}}`,
	`{"hook_event":"PostToolUse","session_id":"s2","captured_at":"2026-12-21T12:00:00Z","raw_event":{"tool_name":"Skill","tool_use_id":"t4","tool_input":{"skill":"ship","args":"SECRET-args"},"tool_response":{"output":"SECRET-out"}}}`,
	`{"hook_event":"PostToolUse","session_id":"s2","captured_at":"2026-12-21T12:30:00Z","raw_event":{"tool_name":"Bash","tool_use_id":"t5","tool_input":{"command":"SECRET-in"}}}`,
	`{"hook_event":"PreToolUse","session_id":"s2","captured_at":"2026-12-21T12:31:00Z","raw_event":{"tool_name":"mcp__beta__run","tool_use_id":"t6"}}`,
	`{"hook_event":"PostToolUse","session_id":"s0","captured_at":"2026-11-01T10:00:00Z","raw_event":{"tool_name":"mcp__alpha__search","tool_use_id":"t0"}}`,
}, "\n") + "\n"

func runUsage(t *testing.T, log, since string, asJSON bool) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	if log != "" {
		if err := os.MkdirAll(filepath.Dir(eventlog.EventsJSONLPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(eventlog.EventsJSONLPath(), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	usageMCPSince, usageMCPJSON = since, asJSON
	t.Cleanup(func() { usageMCPSince, usageMCPJSON = "", false })
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := runUsageMCP(cmd, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestUsageMCPCounts(t *testing.T) {
	rep, err := computeUsage(strings.NewReader(usageFixture), time.Time{}, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.MCPServers) != 2 {
		t.Fatalf("servers = %+v", rep.MCPServers)
	}
	alpha, beta := rep.MCPServers[0], rep.MCPServers[1]
	if alpha.Server != "alpha" || alpha.usageStats != (usageStats{Calls: 3, Failures: 1, Sessions: 3, LastUsed: "2026-12-21"}) || len(alpha.Tools) != 2 {
		t.Errorf("alpha = %+v", alpha)
	}
	if beta.Server != "beta" || beta.usageStats != (usageStats{Calls: 1, Failures: 1, Sessions: 1, LastUsed: "2026-12-21"}) {
		t.Errorf("beta = %+v", beta)
	}
	if len(rep.Skills) != 1 || rep.Skills[0].Skill != "ship" || rep.Skills[0].Calls != 1 {
		t.Errorf("skills = %+v", rep.Skills)
	}
}

func TestUsageMCPSinceAndJSON(t *testing.T) {
	out := runUsage(t, usageFixture, "2026-12-01", true)
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if got["since"] == nil {
		t.Error("since missing")
	}
	alpha := got["mcp_servers"].([]any)[0].(map[string]any)
	if alpha["server"] != "alpha" || alpha["calls"] != float64(2) || alpha["sessions"] != float64(2) {
		t.Errorf("--since kept the old call: %v", alpha)
	}
	for _, key := range []string{"server", "calls", "failures", "sessions", "last_used", "tools"} {
		if _, ok := alpha[key]; !ok {
			t.Errorf("server is missing %q", key)
		}
	}
	tool := alpha["tools"].([]any)[0].(map[string]any)
	skill := got["skills"].([]any)[0].(map[string]any)
	for _, key := range []string{"calls", "failures", "sessions", "last_used"} {
		if _, ok := tool[key]; !ok {
			t.Errorf("tool is missing %q", key)
		}
		if _, ok := skill[key]; !ok {
			t.Errorf("skill is missing %q", key)
		}
	}
	if tool["tool"] == nil || skill["skill"] != "ship" {
		t.Errorf("tool = %v, skill = %v", tool, skill)
	}
}

func TestUsageMCPNeverPrintsInputsOrOutputs(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		out := runUsage(t, usageFixture, "", asJSON)
		if !strings.Contains(out, "alpha") || !strings.Contains(out, "ship") {
			t.Fatalf("report is missing names:\n%s", out)
		}
		if strings.Contains(out, "SECRET") {
			t.Errorf("input or output leaked (json=%v):\n%s", asJSON, out)
		}
	}
}

func TestUsageMCPEmptyLog(t *testing.T) {
	if out := runUsage(t, "", "", false); !strings.Contains(out, "No MCP or skill calls") {
		t.Errorf("output = %q", out)
	}
}
