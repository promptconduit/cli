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
)

func pReq(id, ts, model string, usd float64, tokens int64) string {
	return `{"request_id":"` + id + `","ts":"` + ts + `","model":"` + model + `","model_priced":true,` +
		`"tokens":{"input":` + itoa(tokens) + `,"output":0,"cache_read":0,"cache_write":0},"usd":{"total":` + ftoa(usd) + `}}`
}

func promptEvent(tool, hook, sid, pid, at, prompt string) string {
	b, _ := json.Marshal(prompt)
	return `{"schema":2,"session_id":"` + sid + `","prompt_id":"` + pid + `","tool":"` + tool +
		`","hook_event":"` + hook + `","captured_at":"` + at + `","raw_event":{"prompt":` + string(b) + `}}`
}

func stopEvent(tool, sid, pid, at string, reqs ...string) string {
	return `{"schema":2,"session_id":"` + sid + `","prompt_id":"` + pid + `","tool":"` + tool +
		`","hook_event":"Stop","captured_at":"` + at + `","raw_event":{},"enrichments":{"cost":{"requests":[` + strings.Join(reqs, ",") + `]}}}`
}

func promptsFixture() string {
	long := "Refactor the whole payments module and also update every test, then write docs for each public function in it"
	return strings.Join([]string{
		promptEvent("claude-code", "UserPromptSubmit", "aaaaaaaa-1", "p1", "2026-10-08T10:00:00Z", "small fix"),
		stopEvent("claude-code", "aaaaaaaa-1", "p1", "2026-10-08T10:01:00Z", pReq("r1", "2026-10-08T10:00:30Z", "sonnet", 1.00, 100)),
		promptEvent("claude-code", "UserPromptSubmit", "aaaaaaaa-1", "p2", "2026-10-08T11:00:00Z", long),
		// Two requests in one turn, one repeated in a later Stop (counted once).
		stopEvent("claude-code", "aaaaaaaa-1", "p2", "2026-10-08T11:05:00Z",
			pReq("r2", "2026-10-08T11:01:00Z", "opus", 4.00, 400), pReq("r3", "2026-10-08T11:02:00Z", "sonnet", 1.00, 100)),
		stopEvent("claude-code", "aaaaaaaa-1", "p2", "2026-10-08T11:06:00Z", pReq("r3", "2026-10-08T11:02:00Z", "sonnet", 1.00, 100)),
		// Subagent stop without a prompt id lands on the session's latest prompt.
		`{"schema":2,"session_id":"aaaaaaaa-1","tool":"claude-code","hook_event":"SubagentStop","captured_at":"2026-10-08T11:07:00Z","raw_event":{},` +
			`"enrichments":{"subagent":{"agent_id":"ag1","phase":"stop","model":"opus","model_priced":true,"tokens":{"input":50,"output":0,"cache_read":0,"cache_write":0},"usd":{"total":2.00}}}}`,
		promptEvent("cursor", "beforeSubmitPrompt", "cccccccc-3", "g1", "2026-10-08T09:00:00Z", "cursor\nprompt"),
		stopEvent("cursor", "cccccccc-3", "g1", "2026-10-08T09:01:00Z", pReq("c1", "2026-10-08T09:00:30Z", "gpt", 3.00, 30)),
		promptEvent("claude-code", "UserPromptSubmit", "dddddddd-4", "p4", "2026-10-01T09:00:00Z", "old"),
		stopEvent("claude-code", "dddddddd-4", "p4", "2026-10-01T09:01:00Z", pReq("o1", "2026-10-01T09:00:30Z", "opus", 50, 1)),
		`not json`,
	}, "\n")
}

var promptsNow = time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)

func TestAggregateCostPromptsRanking(t *testing.T) {
	got, total, err := aggregateCostPrompts(strings.NewReader(promptsFixture()), promptsNow, 3, 3, time.UTC, "")
	if err != nil {
		t.Fatal(err)
	}
	if !approx(total, 11.00) {
		t.Errorf("total = %v, want 11", total)
	}
	if len(got) != 3 {
		t.Fatalf("rows = %d, want 3: %+v", len(got), got)
	}
	// p2: 4+1+2 (subagent) = 7, cursor g1: 3, p1: 1.
	wantPrompts := []string{
		"Refactor the whole payments module and also update every tes",
		"cursor prompt",
		"small fix",
	}
	wantUSD := []float64{7, 3, 1}
	for i, r := range got {
		if r.Prompt != wantPrompts[i] || !approx(r.USD, wantUSD[i]) {
			t.Errorf("row %d = %q $%v, want %q $%v", i, r.Prompt, r.USD, wantPrompts[i], wantUSD[i])
		}
	}
	if len([]rune(got[0].Prompt)) != 60 {
		t.Errorf("prompt length = %d, want 60", len([]rune(got[0].Prompt)))
	}
	top := got[0]
	if top.Model != "opus" || top.Tokens != 550 || !approx(top.SharePct, 7.0/11.0*100) || top.Tool != "claude-code" {
		t.Errorf("top row: %+v", top)
	}
}

func TestAggregateCostPromptsDaysFilter(t *testing.T) {
	// 3 days back from Oct 8 starts Oct 6, so the Oct 1 turn is out; 10 days has it.
	in, _, _ := aggregateCostPrompts(strings.NewReader(promptsFixture()), promptsNow, 3, 0, time.UTC, "")
	if len(in) != 3 {
		t.Errorf("3 days: %d turns, want 3", len(in))
	}
	wide, total, _ := aggregateCostPrompts(strings.NewReader(promptsFixture()), promptsNow, 10, 0, time.UTC, "")
	if len(wide) != 4 || wide[0].Prompt != "old" || !approx(total, 61) {
		t.Errorf("10 days: %d turns, total %v, top %q", len(wide), total, wide[0].Prompt)
	}
}

func TestAggregateCostPromptsToolFilter(t *testing.T) {
	got, total, err := aggregateCostPrompts(strings.NewReader(promptsFixture()), promptsNow, 7, 0, time.UTC, "cursor")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Tool != "cursor" || !approx(got[0].USD, 3) || !approx(total, 3) || !approx(got[0].SharePct, 100) {
		t.Fatalf("cursor filter: %+v total %v", got, total)
	}
}

func TestAggregateCostPromptsBadDays(t *testing.T) {
	if _, _, err := aggregateCostPrompts(strings.NewReader(""), promptsNow, 0, 1, time.UTC, ""); err == nil {
		t.Error("want error for days < 1")
	}
}

func TestCostPromptsCommand(t *testing.T) {
	dir := t.TempDir()
	eventlog.SetDirForTest(dir)
	t.Cleanup(func() { eventlog.SetDirForTest("") })

	reset := func() { costJSON, costPromptsDays, costPromptsLimit, costPromptsTool = false, 7, 10, "" }
	reset()
	t.Cleanup(reset)

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetErr(&out)
		rootCmd.SetArgs(args)
		reset() // cobra flags persist between Execute calls
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}

	// Empty (missing) log: friendly message, exit 0.
	if s := run("cost", "prompts"); !strings.Contains(s, "No AI turns") {
		t.Errorf("empty log output: %q", s)
	}
	if s := run("cost", "prompts", "--json"); !strings.Contains(s, `"turns":[]`) {
		t.Errorf("empty json: %q", s)
	}

	// A fixture dated now so the default 7-day window includes it.
	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	var lines []string
	for i, usd := range []float64{1, 9, 4, 6} {
		pid := "p" + itoa(int64(i))
		lines = append(lines,
			promptEvent("claude-code", "UserPromptSubmit", "sess-"+pid, pid, ts(-time.Hour), "prompt "+pid),
			stopEvent("claude-code", "sess-"+pid, pid, ts(-50*time.Minute), pReq("r"+pid, ts(-55*time.Minute), "opus", usd, 10)))
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var rep costPromptsReport
	if err := json.Unmarshal([]byte(run("cost", "prompts", "--limit", "3", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Turns) != 3 || rep.Turns[0].USD != 9 || rep.Turns[1].USD != 6 || rep.Turns[2].USD != 4 {
		t.Fatalf("turns: %+v", rep.Turns)
	}
	if !approx(rep.TotalUSD, 20) {
		t.Errorf("total = %v", rep.TotalUSD)
	}
	if s := run("cost", "prompts", "--limit", "1"); !strings.Contains(s, "prompt p1") {
		t.Errorf("table output: %q", s)
	}
}
