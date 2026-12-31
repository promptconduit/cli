package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// These bodies have the full shape the API returns, with made-up values. Keep
// the field names as the API sends them: reading other names prints zeros.
const (
	insightsSummaryBody = `{
		"user": {"id": "u1", "name": "Dev"},
		"period": {"start": "2026-12-24", "end": "2026-12-31", "days": 7},
		"summary": {
			"sessions": 809, "sessions_change": 0.1128,
			"prompts": 2866, "prompts_change": -0.25,
			"tool_invocations": 76266, "tool_success_rate": 0.9723, "success_rate_change": 0.0066,
			"active_days": 6, "streak": {"current": 1, "best": 42}
		},
		"token_usage": {
			"total": 83807379, "total_change": 1.7626, "input": 123545, "output": 83683834,
			"cache_creation": 936405157, "cache_read": 6962712783, "cache_hit_rate": 0.8814
		},
		"comparison": {"previous_period": {"sessions": 727, "prompts": 3821, "total_tokens": 30336880, "tool_success_rate": 0.9658}}
	}`
	insightsToolsBody = `{
		"tools": [
			{"name": "Bash", "invocations": 40009, "share": 0.7835, "success_rate": 0.968, "success_rate_change": 0.0102, "mastery_level": "master", "trend": "stable"},
			{"name": "mcp__example__long_tool_name", "invocations": 12, "share": 0.0002, "success_rate": 0.75, "success_rate_change": 0, "mastery_level": "needs_attention", "trend": "stable"}
		],
		"recommendations": [{"tool": "Grep", "type": "tip", "message": "m"}]
	}`
	insightsErrorsBody = `{
		"summary": {"total_failures": 1282, "failure_rate": 0.0277, "trend": "stable", "trend_change": 0},
		"by_tool": [{"tool": "Bash", "failures": 1282, "rate": 0.032, "errors": [{"pattern": "file not found", "count": 109, "suggestion": "s"}]}]
	}`
	insightsSessionsBody = `{
		"sessions": [
			{"id": "e5a5f912-ab4a-445e-98d9-380ff195dfe0", "session_id": "4fb99568", "started_at": "2026-12-31T09:50:19.073Z", "ended_at": "2026-12-31T16:01:43.452Z", "last_activity_at": "2026-12-31T16:01:43.452Z", "duration_minutes": 371, "repo_name": "acme/web", "branch": "main", "tool": "claude-code", "prompts": 7, "tool_invocations": 63, "summary": "s", "has_transcript": true},
			{"id": "b33e4bec", "session_id": "b33e4bec", "started_at": "2026-12-30T05:42:50.366Z", "ended_at": "2026-12-30T05:42:50.366Z", "last_activity_at": "2026-12-30T05:42:50.366Z", "duration_minutes": null, "repo_name": null, "branch": null, "tool": "cursor", "prompts": 1, "tool_invocations": 0, "summary": null, "has_transcript": false}
		],
		"pagination": {"page": 1, "limit": 10, "total": 6925, "total_pages": 693}
	}`
)

func TestInsightsTextViews(t *testing.T) {
	tests := []struct {
		name  string
		write func(io.Writer, map[string]interface{}) error
		body  string
		want  []string // each line's text with runs of spaces collapsed
	}{
		{"summary", writeInsightsSummary, insightsSummaryBody, []string{
			"Period: 2026-12-24 to 2026-12-31 (7 days)",
			"Sessions: 809", "Prompts: 2,866", "Tool Calls: 76,266", "Tool Success: 97.2%",
			"Tokens: 83,807,379", "Cache Hit Rate: 88.1%", "Active Days: 6",
			"Current Streak: 1 day", "Longest Streak: 42 days",
			"Sessions: +11% increase (was 727)", "Prompts: -25% decrease (was 3,821)", "Tokens: +176% increase (was 30,336,880)",
		}},
		{"tools", writeToolsBreakdown, insightsToolsBody, []string{
			"40,009 78.3% 96.8% master Bash",
			"12 0.0% 75.0% needs attention mcp__example__long_tool_name",
		}},
		{"tools empty", writeToolsBreakdown, `{"tools":[],"recommendations":[]}`, []string{"No tool usage data found for this period."}},
		{"errors", writeErrorPatterns, insightsErrorsBody, []string{
			"Failed tool calls: 1,282 (2.8% of calls)", "Bash: 1,282 failed", "109 file not found",
		}},
		{"errors empty", writeErrorPatterns, `{"summary":{"total_failures":0,"failure_rate":0},"by_tool":[]}`, []string{"No failed tool calls found."}},
		{"sessions", writeSessionsList, insightsSessionsBody, []string{
			"e5a5f912 claude-code acme/web 7 prompts 63 tool calls 2026-12-31",
			"b33e4bec cursor (no repo) 1 prompt 0 tool calls 2026-12-30",
			"Showing 2 of 6,925 total sessions",
		}},
		{"sessions empty", writeSessionsList, `{"sessions":[],"pagination":{"total":0}}`, []string{"No sessions found."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var data map[string]interface{}
			if err := json.Unmarshal([]byte(tt.body), &data); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := tt.write(&buf, data); err != nil {
				t.Fatal(err)
			}
			lines := map[string]bool{}
			for _, l := range strings.Split(buf.String(), "\n") {
				lines[strings.Join(strings.Fields(l), " ")] = true
			}
			for _, want := range tt.want {
				if !lines[want] {
					t.Errorf("missing line %q in:\n%s", want, buf.String())
				}
			}
		})
	}
}
