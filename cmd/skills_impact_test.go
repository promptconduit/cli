package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFormatSkillsImpact(t *testing.T) {
	var data map[string]interface{}
	_ = json.Unmarshal([]byte(`{
		"estimated_monthly_savings_usd": 10,
		"caveat": "Correlation, not causation.",
		"repos": [
			{"repo_name": "acme/web", "adopted_at": "2027-01-01T00:00:00Z", "enough_data": true, "invocations": 4,
			 "before": {"sessions": 6, "median_cost_usd": 3, "median_turns": 12, "median_tokens": 2000, "tool_error_rate": 0.2},
			 "after": {"sessions": 6, "median_cost_usd": 2, "median_turns": 9, "median_tokens": 1500, "tool_error_rate": null},
			 "estimated_monthly_savings_usd": 10},
			{"repo_name": "acme/docs", "adopted_at": "2027-01-01T00:00:00Z", "enough_data": false,
			 "before": {"sessions": 0}, "after": {"sessions": 3}, "note": "Not enough data yet"},
			{"repo_name": "acme/api", "adopted_at": "2027-01-01T00:00:00Z", "enough_data": true, "invocations": 0, "never_invoked": true,
			 "before": {"sessions": 873, "median_cost_usd": 3}, "after": {"sessions": 44, "median_cost_usd": 3.1},
			 "estimated_monthly_savings_usd": null, "note": "Approved but never invoked since adoption: no savings estimate."}
		],
		"skills": [
			{"name": "ship", "invocations": 4, "never_invoked": false},
			{"name": "ci-status-check", "invocations": 0, "never_invoked": true}
		]}`), &data)
	out := formatSkillsImpact(data)
	for _, want := range []string{
		"Estimated savings: $10.00/month",
		"acme/web (since 2027-01-01, 6 before / 6 after sessions, 4 uses)",
		"cost/session  $3.00 -> $2.00",
		"tool errors   20.0% -> -",
		"acme/docs (since 2027-01-01, 0 before / 3 after sessions, uses ?)\n  Not enough data yet",
		"acme/api (since 2027-01-01, 873 before / 44 after sessions, 0 uses)\n  Approved but never invoked since adoption: no savings estimate.\n\n",
		"  ship  4 uses\n",
		"  ci-status-check  0 uses (never invoked: no savings estimate)\n",
		"Correlation, not causation.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(formatSkillsImpact(map[string]interface{}{}), "nothing to compare") {
		t.Error("empty report")
	}
}

func TestMCPSkillsImpact(t *testing.T) {
	isolatedHome(t)
	srv, _ := fakeSkillsAPI(t)
	t.Setenv("PROMPTCONDUIT_API_URL", srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	r := callTool(t, "skills_impact", `{}`)
	if r["isError"] == true {
		t.Fatalf("skills_impact = %v", r)
	}
	if sc := r["structuredContent"].(map[string]interface{}); sc["estimated_monthly_savings_usd"] != nil {
		t.Errorf("personal impact = %v", sc)
	}

	team, _ := fakeTeamAPI(t)
	t.Setenv("PROMPTCONDUIT_API_URL", team.URL)
	r = callTool(t, "skills_impact", `{"org":"acme"}`)
	if r["isError"] == true {
		t.Fatalf("team skills_impact = %v", r)
	}
	if sc := r["structuredContent"].(map[string]interface{}); sc["estimated_monthly_savings_usd"] != 12.5 {
		t.Errorf("team impact = %v", sc)
	}
}
