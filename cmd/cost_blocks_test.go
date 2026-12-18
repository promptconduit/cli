package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func toolCostLine(tool, capturedAt string, reqs ...string) string {
	return `{"schema":2,"tool":"` + tool + `","captured_at":"` + capturedAt + `","enrichments":{"cost":{"requests":[` + strings.Join(reqs, ",") + `]}}}`
}

func minuteAt(t time.Time, usd float64) usageMinute {
	return usageMinute{Minute: t.Unix(), Tool: "claude-code", USD: usd, Tokens: 100, Requests: 1}
}

func TestBuildBlocks(t *testing.T) {
	base := time.Date(2026, 12, 14, 9, 20, 0, 0, time.UTC)
	ms := []usageMinute{
		minuteAt(base, 1),                                 // block 09:00-14:00
		minuteAt(base.Add(4*time.Hour), 2),                // 13:20, same block
		minuteAt(base.Add(4*time.Hour+50*time.Minute), 3), // 14:10, new block 14:00-19:00
		minuteAt(base.Add(12*time.Hour), 4),               // 21:20, new block 21:00-02:00
	}
	got := buildBlocks(ms, time.UTC)
	if len(got) != 3 {
		t.Fatalf("want 3 blocks, got %d: %+v", len(got), got)
	}
	wantStarts := []int{9, 14, 21}
	wantUSD := []float64{3, 3, 4}
	for i, b := range got {
		if b.Start.Hour() != wantStarts[i] || b.End.Sub(b.Start) != blockLength {
			t.Errorf("block %d: %v-%v", i, b.Start, b.End)
		}
		if b.USD != wantUSD[i] {
			t.Errorf("block %d usd = %v, want %v", i, b.USD, wantUSD[i])
		}
	}
}

func TestForecast(t *testing.T) {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := start.Add(2 * time.Hour)

	// $20 in 2h = $10/h; $35 limit leaves $15 = 1.5h → 15:30, before the 17:00 end.
	w := usageWindow{Start: start, End: start.Add(blockLength), USD: 20}
	w.forecast(now, 35)
	if !w.Active || w.BurnUSDHour != 10 || w.RunsOutAt == nil || !w.RunsOutAt.Equal(start.Add(210*time.Minute)) {
		t.Fatalf("forecast = %+v (runs out %v)", w, w.RunsOutAt)
	}
	if w.Percent == nil || *w.Percent != 57.1 {
		t.Errorf("percent = %v", w.Percent)
	}
	if s := statuslineBlock(blocksReport{Current: &w}, now); s != "block 57% · runs out ~15:30" {
		t.Errorf("statusline = %q", s)
	}

	// Slow burn: lasts the block.
	slow := usageWindow{Start: start, End: start.Add(blockLength), USD: 2}
	slow.forecast(now, 35)
	if slow.RunsOutAt != nil || slow.LimitReached {
		t.Errorf("slow burn should last the block: %+v", slow)
	}
	if s := statuslineBlock(blocksReport{Current: &slow}, now); s != "block 6% · resets 17:00" {
		t.Errorf("statusline = %q", s)
	}

	// Over the limit.
	over := usageWindow{Start: start, End: start.Add(blockLength), USD: 40}
	over.forecast(now, 35)
	if !over.LimitReached || over.RunsOutAt != nil {
		t.Errorf("over limit: %+v", over)
	}

	// No limit: no percent, no projection.
	none := usageWindow{Start: start, End: start.Add(blockLength), USD: 40}
	none.forecast(now, 0)
	if none.Percent != nil || none.RunsOutAt != nil || statuslineBlock(blocksReport{Current: &none}, now) != "" {
		t.Errorf("no limit: %+v", none)
	}

	// A block that just started uses the minimum burn window.
	fresh := usageWindow{Start: start, End: start.Add(blockLength), USD: 1}
	fresh.forecast(start.Add(time.Minute), 35)
	if fresh.BurnUSDHour != 6 {
		t.Errorf("fresh burn = %v, want 6 (1 USD over 10 minutes)", fresh.BurnUSDHour)
	}
}

func TestWeekReset(t *testing.T) {
	wd, h, m, err := parseWeekReset("Thu 18:30")
	if err != nil || wd != time.Thursday || h != 18 || m != 30 {
		t.Fatalf("parse = %v %v %v %v", wd, h, m, err)
	}
	if wd, h, _, err := parseWeekReset(""); err != nil || wd != time.Monday || h != 0 {
		t.Fatalf("default = %v %v %v", wd, h, err)
	}
	for _, bad := range []string{"xyz", "mon 25:00", "mon 09:00 extra"} {
		if _, _, _, err := parseWeekReset(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	// Monday 2026-12-14 16:00: a Thursday 18:30 reset last happened Thu Dec 10.
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	if got := weekStart(now, time.Thursday, 18, 30); !got.Equal(time.Date(2026, 12, 10, 18, 30, 0, 0, time.UTC)) {
		t.Errorf("weekStart thu = %v", got)
	}
	// A reset later today hasn't happened yet: last week's.
	if got := weekStart(now, time.Monday, 18, 0); !got.Equal(time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("weekStart mon 18:00 = %v", got)
	}
	if got := weekStart(now, time.Monday, 9, 0); !got.Equal(time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("weekStart mon 09:00 = %v", got)
	}
}

func TestPlanLimits(t *testing.T) {
	if l := (planConfig{Plan: "max5"}).limits(); l.BlockUSD != 35 || l.WeekUSD != 350 {
		t.Errorf("max5 = %+v", l)
	}
	if l := (planConfig{Plan: "max5", BlockUSD: 50}).limits(); l.BlockUSD != 50 || l.WeekUSD != 350 {
		t.Errorf("override = %+v", l)
	}
	if l := (planConfig{Plan: "custom", WeekUSD: 99}).limits(); l.BlockUSD != 0 || l.WeekUSD != 99 {
		t.Errorf("custom = %+v", l)
	}
	if err := validatePlanName("max40"); err == nil {
		t.Error("max40 should be rejected")
	}
}

func TestUsageSinceIncremental(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "events.jsonl")
	cachePath := filepath.Join(dir, blocksCacheFile)
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)

	first := strings.Join([]string{
		toolCostLine("claude-code", "2026-12-14T12:05:00Z",
			costReq("a", "2026-12-14T12:05:10Z", true, 2, 10, 10, 80),
			costReq("b", "2026-12-14T12:05:40Z", true, 3, 0, 0, 0)),
		toolCostLine("cursor", "2026-12-14T13:00:00Z", costReq("c", "2026-12-14T13:00:00Z", true, 5, 1, 1, 0)),
		// Older than the cache keeps.
		toolCostLine("claude-code", "2026-11-01T12:00:00Z", costReq("old", "2026-11-01T12:00:00Z", true, 9, 1, 1, 0)),
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	ms, err := usageSince(logPath, cachePath, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].USD != 5 || ms[0].Requests != 2 || ms[0].Tokens != 100 || ms[1].Tool != "cursor" {
		t.Fatalf("first pass = %+v", ms)
	}

	// Append a repeat of "a" (counted once) and a new request in the same minute.
	f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(toolCostLine("claude-code", "2026-12-14T12:06:00Z",
		costReq("a", "2026-12-14T12:05:10Z", true, 2, 10, 10, 80),
		costReq("d", "2026-12-14T12:05:50Z", true, 1, 0, 0, 0)) + "\n")
	_ = f.Close()
	ms, err = usageSince(logPath, cachePath, now)
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].USD != 6 || ms[0].Requests != 3 {
		t.Fatalf("second pass = %+v", ms)
	}

	rep, err := blocksForecast(ms, now, "claude-code", planConfig{Plan: "pro"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Current == nil || rep.Current.USD != 6 || rep.Current.Start.Hour() != 12 || rep.Week.USD != 6 {
		t.Fatalf("report = %+v current=%+v", rep, rep.Current)
	}
	all, _ := blocksForecast(ms, now, "all", planConfig{})
	if all.Week.USD != 11 || all.Current.Percent != nil {
		t.Fatalf("all tools = %+v", all.Week)
	}

	// A rewritten (shorter) log rescans from the top.
	if err := os.WriteFile(logPath, []byte(toolCostLine("claude-code", "2026-12-14T15:00:00Z",
		costReq("e", "2026-12-14T15:00:00Z", true, 1, 0, 0, 0))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ms, _ = usageSince(logPath, cachePath, now)
	if len(ms) != 1 || ms[0].USD != 1 {
		t.Fatalf("after rewrite = %+v", ms)
	}
}

func TestCalibrateLimit(t *testing.T) {
	got, err := calibrateLimit(8, 40)
	if err != nil || got != 20 {
		t.Fatalf("calibrateLimit(8, 40) = %v, %v; want 20", got, err)
	}
	for _, pct := range []float64{0, -5, 100.5, 250} {
		if _, err := calibrateLimit(8, pct); err == nil {
			t.Errorf("percent %v should be rejected", pct)
		}
	}
	if _, err := calibrateLimit(0, 40); err == nil {
		t.Error("no usage should be rejected")
	}
	if got, err := calibrateLimit(8, 100); err != nil || got != 8 {
		t.Errorf("100%% = %v, %v", got, err)
	}
}

func TestCalibrateApplyUndoAndBlocks(t *testing.T) {
	c := planConfig{Plan: "pro", WeekUSD: 99}
	after := applyCalibration(c, 20, false)
	if after.BlockUSD != 20 || after.Plan != "pro" || after.WeekUSD != 99 {
		t.Fatalf("after calibrate = %+v", after)
	}
	if got := after.limits().BlockUSD; got != 20 {
		t.Errorf("block limit = %v", got)
	}

	// cost blocks shows the calibrated percent: $8 used of a $20 limit is 40%.
	now := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	ms := []usageMinute{minuteAt(now.Add(-30*time.Minute), 8)}
	rep, err := blocksForecast(ms, now, "claude-code", after)
	if err != nil || rep.Current == nil || rep.Current.Percent == nil || *rep.Current.Percent != 40 {
		t.Fatalf("calibrated report = %+v, %v", rep.Current, err)
	}

	back, err := undoCalibration(after)
	if err != nil {
		t.Fatal(err)
	}
	if back.Plan != "pro" || back.BlockUSD != 0 || back.WeekUSD != 99 || back.CalibratePrev != nil {
		t.Errorf("undo = %+v", back)
	}
	if _, err := undoCalibration(back); err == nil {
		t.Error("second undo should fail")
	}

	// From no plan at all, undo returns to no plan.
	fresh := applyCalibration(planConfig{}, 50, true)
	if fresh.Plan != "custom" || fresh.WeekUSD != 50 {
		t.Fatalf("fresh = %+v", fresh)
	}
	if back, _ := undoCalibration(fresh); back != (planConfig{}) {
		t.Errorf("undo from nothing = %+v", back)
	}
}
