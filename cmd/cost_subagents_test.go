package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
)

func rankFixture(t *testing.T) modelRank {
	t.Helper()
	table, err := cost.LoadBundledPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	return tableRank(table)
}

// withSession injects a session_id into an envelope line built by the helpers.
func withSession(line, session string) string {
	return strings.Replace(line, `{"schema":2,`, `{"schema":2,"session_id":"`+session+`",`, 1)
}

// subLine is a SubagentStop for a session with explicit cache-read tokens.
func subLine(session, capturedAt, agentID, model string, calls int, usd float64, cacheRead int64) string {
	return `{"schema":2,"session_id":"` + session + `","captured_at":"` + capturedAt + `","enrichments":{"subagent":{"agent_id":"` + agentID +
		`","phase":"stop","requests":` + itoa(int64(calls)) + `,"model":"` + model +
		`","tokens":{"input":10,"output":5,"cache_read":` + itoa(cacheRead) + `,"cache_write":0},"usd":{"total":` + ftoa(usd) + `},"model_priced":true}}}`
}

func subagentFixture() string {
	main := func(session, id string, usd float64) string {
		return withSession(costLine("2026-12-19T09:00:00Z", strings.Replace(costReq(id, "2026-12-19T09:00:00Z", true, usd, 10, 1, 0), `"model_priced"`, `"model":"claude-opus-5-5","model_priced"`, 1)), session)
	}
	return strings.Join([]string{
		// hot: two Opus subagents, 4 calls re-reading 800k tokens => 200k avg.
		main("hot", "h1", 1.00),
		subLine("hot", "2026-12-19T09:10:00Z", "a1", "claude-opus-5-5", 2, 3.00, 400000),
		subLine("hot", "2026-12-19T09:11:00Z", "a2", "claude-opus-5-5", 2, 1.00, 400000),
		subLine("hot", "2026-12-19T09:11:30Z", "a2", "claude-opus-5-5", 2, 1.00, 400000), // replay
		// cool: Opus main, Haiku subagent re-reading little.
		main("cool", "c1", 4.00),
		subLine("cool", "2026-12-19T09:20:00Z", "b1", "claude-haiku-5-5", 4, 1.00, 40000),
		// old: outside a one-day window.
		subLine("old", "2026-12-16T09:20:00Z", "o1", "claude-opus-5-5", 1, 9.00, 1000),
		`not json "cost":`,
	}, "\n")
}

func fixtureNow() time.Time { return time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC) }

func sessionByID(rep subagentReport, id string) *subagentSession {
	for i := range rep.Sessions {
		if rep.Sessions[i].SessionID == id {
			return &rep.Sessions[i]
		}
	}
	return nil
}

func TestSubagentReportFlagsCostlyHighReread(t *testing.T) {
	rep, err := computeSubagentReport(strings.NewReader(subagentFixture()), fixtureNow(), 1, time.UTC, defaultRereadThreshold, rankFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Sessions) != 2 || sessionByID(rep, "old") != nil {
		t.Fatalf("want sessions hot and cool only, got %+v", rep.Sessions)
	}
	hot, cool := sessionByID(rep, "hot"), sessionByID(rep, "cool")
	if hot.Subagents != 2 || hot.Calls != 4 || hot.AvgCacheReadPerCall != 200000 {
		t.Errorf("hot = %+v", hot)
	}
	if !approx(hot.SubagentCost, 4.00) || !approx(hot.SubagentShare, 0.8) {
		t.Errorf("hot cost/share = %v/%v, want 4/0.8", hot.SubagentCost, hot.SubagentShare)
	}
	if !hot.Flagged || !hot.SubagentsOnCostliest || len(hot.Reasons) != 2 {
		t.Errorf("hot should be flagged for both reasons: %+v", hot)
	}
	if len(hot.Models) != 1 || hot.Models[0].Model != "claude-opus-5-5" || hot.Models[0].Subagents != 2 {
		t.Errorf("hot models = %+v", hot.Models)
	}
	if cool.Flagged || cool.SubagentsOnCostliest || cool.AvgCacheReadPerCall != 10000 {
		t.Errorf("cool should not be flagged: %+v", cool)
	}
	if rep.Flagged != 1 || rep.Suggestion == "" {
		t.Errorf("flagged=%d suggestion=%q", rep.Flagged, rep.Suggestion)
	}
}

func TestSubagentReportDaysAndThreshold(t *testing.T) {
	rank := rankFixture(t)
	wide, _ := computeSubagentReport(strings.NewReader(subagentFixture()), fixtureNow(), 7, time.UTC, defaultRereadThreshold, rank)
	if len(wide.Sessions) != 3 || sessionByID(wide, "old") == nil {
		t.Errorf("--days 7 should include the older session, got %d sessions", len(wide.Sessions))
	}
	// A low threshold flags the Haiku session on re-read alone.
	low, _ := computeSubagentReport(strings.NewReader(subagentFixture()), fixtureNow(), 1, time.UTC, 5000, rank)
	if c := sessionByID(low, "cool"); !c.Flagged || c.SubagentsOnCostliest || len(c.Reasons) != 1 {
		t.Errorf("cool at threshold 5000: %+v", c)
	}
	// A huge threshold leaves only the costliest-model reason.
	high, _ := computeSubagentReport(strings.NewReader(subagentFixture()), fixtureNow(), 1, time.UTC, 10000000, rank)
	if h := sessionByID(high, "hot"); !h.Flagged || len(h.Reasons) != 1 {
		t.Errorf("hot at threshold 10M: %+v", h)
	}
}

type failTransport struct{ hit *bool }

func (f failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	*f.hit = true
	return nil, errors.New("network disabled in test")
}

// TestCostSubagentsCommandJSONLocalOnly runs the command against a fixture
// event log with every HTTP client rigged to fail: output must still be
// complete, and no request may be attempted.
func TestCostSubagentsCommandJSONLocalOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	hit := false
	oldT, oldC := http.DefaultTransport, http.DefaultClient.Transport
	http.DefaultTransport = failTransport{&hit}
	http.DefaultClient.Transport = failTransport{&hit}
	t.Cleanup(func() { http.DefaultTransport, http.DefaultClient.Transport = oldT, oldC })

	// Rebase the fixture onto yesterday, inside a three-day window: today's
	// 09:00 UTC may still be in the future.
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	log := strings.ReplaceAll(subagentFixture(), "2026-12-19", yesterday)
	log = strings.ReplaceAll(log, "2026-12-16", time.Now().UTC().AddDate(0, 0, -10).Format("2006-01-02"))
	if err := os.MkdirAll(filepath.Dir(eventlog.EventsJSONLPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(eventlog.EventsJSONLPath(), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	costSubagentsCmd.SetOut(&buf)
	subagentsDays, subagentsThreshold, costJSON = 3, defaultRereadThreshold, true
	t.Cleanup(func() { subagentsDays, costJSON = 1, false })
	if err := runCostSubagents(costSubagentsCmd, nil); err != nil {
		t.Fatal(err)
	}
	if hit {
		t.Fatal("cost subagents attempted a network request")
	}
	var rep subagentReport
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		t.Fatalf("bad JSON: %v\n%s", err, buf.String())
	}
	hot := sessionByID(rep, "hot")
	if hot == nil || hot.Subagents != 2 || hot.Calls != 4 || hot.AvgCacheReadPerCall != 200000 || !hot.Flagged || hot.Models[0].Model != "claude-opus-5-5" {
		t.Errorf("hot = %+v", hot)
	}
	if !strings.Contains(buf.String(), `"subagent_share"`) {
		t.Error("JSON missing subagent_share")
	}
}

func TestCostSubagentsEmptyLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var buf bytes.Buffer
	costSubagentsCmd.SetOut(&buf)
	subagentsDays, subagentsThreshold, costJSON = 3, defaultRereadThreshold, false
	if err := runCostSubagents(costSubagentsCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "No subagent runs") {
		t.Errorf("got %q", buf.String())
	}
}
