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

// fixtureLog: Monday 2026-12-14 16:00 UTC is "now"; with weeks=2 the weeks are
// Dec 7-13 and Dec 14-20.
//
//	Dec 8  10:00  $200  (block A)  ┐ week 1 = $310
//	Dec 9  10:00  $10   (block B)  │
//	Dec 10 10:00  $100  (block D)  ┘
//	Dec 14 09:00  $20   (block C)    week 2 = $20
//
// plus a cursor request and a request older than the window, both ignored.
func fixtureLog() string {
	line := func(tool, ts, id string, usd float64) string {
		return toolCostLine(tool, ts, costReq(id, ts, true, usd, 1, 1, 0))
	}
	return strings.Join([]string{
		line("claude-code", "2026-12-08T10:00:00Z", "a", 200),
		line("claude-code", "2026-12-09T10:00:00Z", "b", 10),
		line("claude-code", "2026-12-10T10:00:00Z", "d", 100),
		line("claude-code", "2026-12-14T09:00:00Z", "c", 20),
		line("cursor", "2026-12-14T09:30:00Z", "x", 500),
		line("claude-code", "2026-11-01T10:00:00Z", "old", 900),
	}, "\n") + "\n"
}

func TestPlanFitFixture(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	logPath := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(logPath, []byte(fixtureLog()), 0o600); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	ms, err := scanUsageSince(logPath, cutoff, now)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := planFitCompute(ms, now, "claude-code", 2, planConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.NoData || len(rep.Plans) != 3 {
		t.Fatalf("want 3 presets, got %+v", rep)
	}
	if rep.PeakWeekUSD != 310 || math.Abs(rep.MonthlyUSD-707.1429) > 1e-4 {
		t.Errorf("peak %v monthly %v", rep.PeakWeekUSD, rep.MonthlyUSD)
	}
	want := map[string][4]int{ // weeks under, weeks total, blocks under, blocks total
		"pro":   {1, 2, 1, 4},
		"max5":  {2, 2, 2, 4},
		"max20": {2, 2, 3, 4},
	}
	for _, p := range rep.Plans {
		w := want[p.Preset]
		if p.WeeksUnder != w[0] || p.WeeksTotal != w[1] || p.BlocksUnder != w[2] || p.BlocksTotal != w[3] {
			t.Errorf("%s = %+v, want %v", p.Preset, p, w)
		}
		if p.PeakWeekUSD != 310 {
			t.Errorf("%s peak = %v", p.Preset, p.PeakWeekUSD)
		}
	}
	if rep.Plans[0].WeeksPct != 50 || rep.Plans[0].BlocksPct != 25 {
		t.Errorf("pro pct = %v / %v", rep.Plans[0].WeeksPct, rep.Plans[0].BlocksPct)
	}

	// A custom limit adds a fourth row.
	rep, _ = planFitCompute(ms, now, "claude-code", 2, planConfig{}, &planLimits{BlockUSD: 250, WeekUSD: 300})
	last := rep.Plans[len(rep.Plans)-1]
	if len(rep.Plans) != 4 || last.Preset != "custom" || last.WeeksUnder != 1 || last.BlocksUnder != 4 {
		t.Errorf("custom row = %+v", rep.Plans)
	}

	// Human output: one row per preset with the percent of weeks under.
	var buf bytes.Buffer
	renderPlanFitHuman(&buf, rep)
	for _, s := range []string{"Claude Pro", "Claude Max 5x", "Claude Max 20x", "Custom", "50% (1/2)", "estimates"} {
		if !strings.Contains(buf.String(), s) {
			t.Errorf("output missing %q:\n%s", s, buf.String())
		}
	}
}

func runPlanFit(t *testing.T, args ...string) string {
	t.Helper()
	planFitWeeks, planFitTool, planFitBlock, planFitWeek, costJSON = planFitDefaultWeeks, defaultBlocksTool, 0, 0, false
	_ = costPlanFitCmd.Flags().Parse(args)
	var buf bytes.Buffer
	costPlanFitCmd.SetOut(&buf)
	if err := runCostPlanFit(costPlanFitCmd, nil); err != nil {
		t.Fatalf("plan-fit %v: %v", args, err)
	}
	return buf.String()
}

func TestPlanFitCommandEmptyLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	eventlog.SetDirForTest(t.TempDir())
	t.Cleanup(func() { eventlog.SetDirForTest("") })

	out := runPlanFit(t, "--weeks", "4")
	if !strings.Contains(out, "No claude-code usage") {
		t.Errorf("want friendly no-data message, got %q", out)
	}
}

func TestPlanFitCommandJSON(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	eventlog.SetDirForTest(dir)
	t.Cleanup(func() { eventlog.SetDirForTest("") })
	ts := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"),
		[]byte(toolCostLine("claude-code", ts, costReq("r1", ts, true, 5, 1, 1, 0))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var rep struct {
		Plans []map[string]interface{} `json:"plans"`
	}
	if err := json.Unmarshal([]byte(runPlanFit(t, "--weeks", "4", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Plans) != 3 {
		t.Fatalf("plans = %v", rep.Plans)
	}
	for _, p := range rep.Plans {
		for _, k := range []string{"preset", "weeks_under", "blocks_under", "peak_week_usd"} {
			if _, ok := p[k]; !ok {
				t.Errorf("row %v missing key %q", p["preset"], k)
			}
		}
		if p["peak_week_usd"].(float64) != 5 || p["weeks_under"].(float64) != 4 || p["blocks_under"].(float64) != 1 {
			t.Errorf("row = %v", p)
		}
	}
}

func TestPlanFitRejectsBadWeeks(t *testing.T) {
	planFitWeeks = 0
	defer func() { planFitWeeks = planFitDefaultWeeks }()
	if err := runCostPlanFit(costPlanFitCmd, nil); err == nil {
		t.Error("--weeks 0 should fail")
	}
}
