package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Plan: $700/week, reset Mon 00:00 UTC; paceNow = Wed 2026-12-16 12:00 UTC.
var paceResetPlan = planConfig{Plan: "custom", WeekUSD: 700, WeekReset: "mon 00:00"}

func TestPaceResetExcludesEarlierUsage(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.jsonl")
	lines := []string{
		toolCostLine("claude-code", "2026-12-14T10:00:00Z", costReq("a", "2026-12-14T10:00:00Z", true, 3, 100, 10, 0)),
		toolCostLine("claude-code", "2026-12-15T11:00:00Z", costReq("b", "2026-12-15T11:00:00Z", true, 6, 100, 10, 0)),
	}
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ms, err := usageSince(log, filepath.Join(dir, "cache.json"), paceNow)
	if err != nil {
		t.Fatal(err)
	}
	all, err := paceCompute(ms, paceNow, "claude-code", paceResetPlan)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	r, err := paceCompute(ms, paceNow, "claude-code", paceResetPlan, paceReset{At: at})
	if err != nil {
		t.Fatal(err)
	}
	if all.WeekUsedUSD != 9 || r.WeekUsedUSD != 6 || r.RemainingUSD != 694 || !r.WeekStart.Equal(at) {
		t.Fatalf("all %+v\nreset %+v", all, r)
	}
}

func TestPaceResetWindowEnd(t *testing.T) {
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		newWindow bool
		end       time.Time
		want      string
	}{
		{false, time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), "Tue Dec 15 09:00 (off-schedule reset; window ends Mon Dec 21 00:00, as scheduled)"},
		{true, time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), "Tue Dec 15 09:00 (off-schedule reset; window ends Tue Dec 22 09:00, new 7-day window)"},
	} {
		r, err := paceCompute(nil, paceNow, "claude-code", paceResetPlan, paceReset{At: at, NewWindow: c.newWindow})
		if err != nil {
			t.Fatal(err)
		}
		if !r.WeekResetsAt.Equal(c.end) {
			t.Errorf("newWindow=%v: ends %v, want %v", c.newWindow, r.WeekResetsAt, c.end)
		}
		if out := paceOutput(t, r); !strings.Contains(out, c.want) || !strings.Contains(out, `"reset_at"`) {
			t.Errorf("newWindow=%v: %s", c.newWindow, out)
		}
	}
}

func TestPaceResetBadTime(t *testing.T) {
	for _, bad := range []string{"", "yesterday", "2026-12-15", "2026-12-15 25:00"} {
		if _, err := parsePaceReset(bad, time.UTC); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	for _, good := range []string{"2026-12-15 09:00", "2026-12-15T10:00:00+01:00"} {
		at, err := parsePaceReset(good, time.UTC)
		if err != nil || !at.Equal(time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)) {
			t.Errorf("%q = %v %v", good, at, err)
		}
	}
	for want, r := range map[string]paceReset{
		"in the future": {At: paceNow.Add(time.Minute)},
		// The scheduled week it fell in ended Mon Dec 14.
		"already ended": {At: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)},
	} {
		if _, err := paceCompute(nil, paceNow, "claude-code", paceResetPlan, r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}
