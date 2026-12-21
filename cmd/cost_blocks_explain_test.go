package cmd

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
)

// stopWithRepo is a Stop event carrying a vcs enrichment.
func stopWithRepo(sid, pid, repo, at string, reqs ...string) string {
	return `{"schema":2,"session_id":"` + sid + `","prompt_id":"` + pid + `","tool":"claude-code","hook_event":"Stop","captured_at":"` + at +
		`","raw_event":{},"enrichments":{"vcs":{"repo":"` + repo + `"},"cost":{"requests":[` + strings.Join(reqs, ",") + `]}}}`
}

func subagentStop(sid, agent, at string, usd float64) string {
	return `{"schema":2,"session_id":"` + sid + `","tool":"claude-code","hook_event":"SubagentStop","captured_at":"` + at + `","raw_event":{},` +
		`"enrichments":{"subagent":{"agent_id":"` + agent + `","phase":"stop","requests":3,"model":"opus","model_priced":true,` +
		`"tokens":{"input":50,"output":0,"cache_read":0,"cache_write":0},"usd":{"total":` + ftoa(usd) + `}}}}`
}

func TestExplainBlocksAttribution(t *testing.T) {
	start := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	win := usageWindow{Start: start, End: start.Add(blockLength)}
	now := start.Add(2 * time.Hour)
	at := func(m int) string { return start.Add(time.Duration(m) * time.Minute).Format(time.RFC3339) }

	log := strings.Join([]string{
		promptEvent("claude-code", "UserPromptSubmit", "sess-a", "p1", at(1), "work"),
		stopWithRepo("sess-a", "p1", "acme/api", at(10), pReq("a1", at(5), "opus", 6.00, 10), pReq("a2", at(6), "opus", 2.00, 10)),
		// Repeated across envelopes: counted once.
		stopWithRepo("sess-a", "p1", "acme/api", at(11), pReq("a2", at(6), "opus", 2.00, 10)),
		promptEvent("claude-code", "UserPromptSubmit", "sess-b", "p2", at(20), "other"),
		stopWithRepo("sess-b", "p2", "acme/web", at(30), pReq("b1", at(25), "opus", 1.00, 10)),
		// A subagent run: no prompt started it.
		subagentStop("sess-b", "ag1", at(40), 1.00),
		// Requests in a session that never saw a prompt (background).
		stopWithRepo("sess-c", "", "acme/ops", at(50), pReq("c1", at(45), "opus", 0.50, 10)),
		// Outside the window, in the future, another tool and junk: ignored.
		stopWithRepo("sess-a", "p1", "acme/api", at(-120), pReq("old", at(-130), "opus", 50, 10)),
		stopWithRepo("sess-a", "p1", "acme/api", at(300), pReq("future", at(200), "opus", 50, 10)),
		stopEvent("cursor", "sess-d", "g1", at(60), pReq("d1", at(60), "gpt", 9, 10)),
		`not json`,
	}, "\n")

	got, err := explainBlocks(strings.NewReader(log), []usageWindow{win}, now, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	ex := got[0]
	if len(ex.Sessions) != 3 {
		t.Fatalf("sessions: %+v", ex.Sessions)
	}
	want := []struct {
		id       string
		usd      float64
		requests int
		repo     string
	}{{"sess-a", 8, 2, "acme/api"}, {"sess-b", 2, 4, "acme/web"}, {"sess-c", 0.5, 1, "acme/ops"}}
	sum := 0.0
	for i, w := range want {
		s := ex.Sessions[i]
		if s.SessionID != w.id || !approx(s.USD, w.usd) || s.Requests != w.requests || s.Repo != w.repo {
			t.Errorf("session %d = %+v, want %+v", i, s, w)
		}
		sum += s.Share
	}
	if math.Abs(sum-1) > 0.001 {
		t.Errorf("shares add up to %v, want 1", sum)
	}
	if math.Abs(ex.Sessions[0].Share-8/10.5) > 0.001 {
		t.Errorf("share = %v", ex.Sessions[0].Share)
	}
	// Non-prompt: the subagent (1.00, 3 requests) plus sess-c's request (0.50).
	if np := ex.NonPrompt; !approx(np.USD, 1.5) || np.Requests != 4 || math.Abs(np.Share-1.5/10.5) > 0.001 {
		t.Errorf("non-prompt = %+v", np)
	}

	// All tools: the cursor session joins.
	all, err := explainBlocks(strings.NewReader(log), []usageWindow{win}, now, "all")
	if err != nil {
		t.Fatal(err)
	}
	if len(all[0].Sessions) != 4 || all[0].Sessions[0].SessionID != "sess-d" {
		t.Errorf("all tools: %+v", all[0].Sessions)
	}
}

func TestExplainBlocksTwoWindowsAndEmpty(t *testing.T) {
	s1 := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	s2 := s1.Add(6 * time.Hour)
	wins := []usageWindow{{Start: s1, End: s1.Add(blockLength)}, {Start: s2, End: s2.Add(blockLength)}}
	now := s2.Add(time.Hour)
	f := func(d time.Duration) string { return s1.Add(d).Format(time.RFC3339) }
	log := strings.Join([]string{
		stopEvent("claude-code", "x", "p", f(time.Hour), pReq("r1", f(time.Hour), "opus", 3, 1)),
		stopEvent("claude-code", "y", "p", f(7*time.Hour), pReq("r2", f(7*time.Hour), "opus", 4, 1)),
	}, "\n")
	got, err := explainBlocks(strings.NewReader(log), wins, now, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0].Sessions) != 1 || got[0].Sessions[0].SessionID != "x" || !approx(got[0].Sessions[0].Share, 1) {
		t.Errorf("first: %+v", got[0])
	}
	if len(got[1].Sessions) != 1 || got[1].Sessions[0].SessionID != "y" {
		t.Errorf("second: %+v", got[1])
	}
	empty, err := explainBlocks(strings.NewReader(""), wins, now, "")
	if err != nil || len(empty) != 2 || len(empty[0].Sessions) != 0 {
		t.Errorf("empty: %+v %v", empty, err)
	}
}

func TestCostBlocksExplainCommand(t *testing.T) {
	dir := t.TempDir()
	eventlog.SetDirForTest(dir)
	t.Cleanup(func() { eventlog.SetDirForTest("") })

	reset := func() {
		costJSON, blocksExplain, blocksBy, blocksTool, blocksPlan = false, false, "", defaultBlocksTool, ""
	}
	t.Cleanup(reset)
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetErr(&out)
		rootCmd.SetArgs(args)
		reset()
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}

	// Empty (missing) log: friendly message, exit 0.
	if s := run("cost", "blocks", "--explain"); !strings.Contains(s, "Nothing to explain") {
		t.Errorf("empty log output: %q", s)
	}
	var empty blocksReport
	if err := json.Unmarshal([]byte(run("cost", "blocks", "--by", "session", "--json")), &empty); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	var lines []string
	for i, usd := range []float64{1, 9, 4, 6, 2, 3, 0.5} {
		sid := "sess-" + itoa(int64(i))
		lines = append(lines, stopWithRepo(sid, "p", "acme/r"+itoa(int64(i)), ts(-20*time.Minute), pReq("r"+sid, ts(-30*time.Minute), "opus", usd, 10)))
	}
	lines = append(lines, subagentStop("sess-1", "ag1", ts(-10*time.Minute), 1))
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	human := run("cost", "blocks", "--explain")
	if !strings.Contains(human, "current block") || !strings.Contains(human, "sess-1") || !strings.Contains(human, "outside any prompt") || !strings.Contains(human, "and 2 more sessions") {
		t.Errorf("human output:\n%s", human)
	}
	if strings.Contains(human, "sess-0 ") {
		t.Errorf("top 5 should hide the smallest sessions:\n%s", human)
	}

	var rep blocksReport
	if err := json.Unmarshal([]byte(run("cost", "blocks", "--explain", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Current == nil || len(rep.Current.Sessions) != 7 || rep.Current.NonPrompt == nil {
		t.Fatalf("current: %+v", rep.Current)
	}
	sum := 0.0
	for _, s := range rep.Current.Sessions {
		sum += s.Share
	}
	if math.Abs(sum-1) > 0.001 || rep.Current.Sessions[0].SessionID != "sess-1" || !approx(rep.Current.Sessions[0].USD, 10) {
		t.Errorf("sessions: %+v (shares sum %v)", rep.Current.Sessions, sum)
	}
	if !approx(rep.Current.NonPrompt.USD, 1) || rep.Current.NonPrompt.Requests != 3 {
		t.Errorf("non-prompt: %+v", rep.Current.NonPrompt)
	}
	if !approx(rep.Current.USD, 26.5) {
		t.Errorf("block usd = %v", rep.Current.USD)
	}

	// Without the flag nothing extra is computed or printed.
	if s := run("cost", "blocks", "--json"); strings.Contains(s, `"sessions"`) {
		t.Errorf("sessions leaked without --explain: %q", s)
	}
	var bad bytes.Buffer
	rootCmd.SetOut(&bad)
	rootCmd.SetErr(&bad)
	rootCmd.SetArgs([]string{"cost", "blocks", "--by", "repo"})
	reset()
	if err := rootCmd.Execute(); err == nil {
		t.Error("--by repo should be rejected")
	}
}
