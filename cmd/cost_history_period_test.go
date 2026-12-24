package cmd

import (
	"strings"
	"testing"
	"time"
)

func periodRows(t *testing.T, log string, now time.Time, days int, by string) []costDay {
	t.Helper()
	rows, err := aggregateCostHistory(strings.NewReader(log), now, days, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return rollupCostDays(rows, by)
}

func periodLine(id, ts string, usd float64, in, cacheRead int64) string {
	return costLine(ts, costReq(id, ts, true, usd, in, 0, cacheRead))
}

func TestRollupWeekBoundaries(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	log := strings.Join([]string{
		periodLine("a", "2026-10-04T23:59:59Z", 1, 100, 0),   // Sunday, W40
		periodLine("b", "2026-10-05T00:00:00Z", 2, 100, 0),   // Monday, W41
		periodLine("c", "2026-10-11T23:59:59Z", 4, 100, 300), // Sunday, W41
		periodLine("d", "2026-10-12T00:00:00Z", 8, 100, 0),   // Monday, W42
	}, "\n")

	got := periodRows(t, log, now, 60, "week")
	want := []struct {
		period string
		cost   float64
	}{{"2026-W42", 8}, {"2026-W41", 6}, {"2026-W40", 1}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, w := range want {
		if got[i].Day != w.period || !approx(got[i].CostTotal, w.cost) {
			t.Errorf("row %d = %s %v, want %s %v", i, got[i].Day, got[i].CostTotal, w.period, w.cost)
		}
	}
	// Rates come from the week's summed tokens, not an average of the days'.
	w41 := costPeriods(got)[1]
	if w41.Requests != 2 || w41.Tokens != 500 ||
		w41.CacheHitRate == nil || !approx(*w41.CacheHitRate, 0.6) ||
		w41.UsdPerMillionTokens == nil || !approx(*w41.UsdPerMillionTokens, 12000) {
		t.Errorf("W41 = %+v", w41)
	}
}

func TestRollupAcrossYearEnd(t *testing.T) {
	now := time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC)
	log := strings.Join([]string{
		periodLine("a", "2026-12-31T12:00:00Z", 1, 10, 0),
		periodLine("b", "2027-01-01T12:00:00Z", 2, 10, 0),
		periodLine("c", "2027-01-04T12:00:00Z", 4, 10, 0),
	}, "\n")

	months := periodRows(t, log, now, 30, "month")
	if len(months) != 2 || months[0].Day != "2027-01" || !approx(months[0].CostTotal, 6) ||
		months[1].Day != "2026-12" || !approx(months[1].CostTotal, 1) {
		t.Errorf("months = %+v", months)
	}
	// ISO week 53 of 2026 runs Dec 28 - Jan 3.
	weeks := periodRows(t, log, now, 30, "week")
	if len(weeks) != 2 || weeks[0].Day != "2027-W01" || !approx(weeks[0].CostTotal, 4) ||
		weeks[1].Day != "2026-W53" || !approx(weeks[1].CostTotal, 3) {
		t.Errorf("weeks = %+v", weeks)
	}
}

func TestRollupEmptyLog(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	for _, by := range []string{"week", "month"} {
		got := costPeriods(periodRows(t, "", now, 60, by))
		if got == nil || len(got) != 0 {
			t.Errorf("%s: want an empty, non-null list, got %#v", by, got)
		}
	}
}

func TestRollupCountsUnpricedAndFallback(t *testing.T) {
	got := rollupCostDays([]costDay{
		{Day: "2026-10-05", Unpriced: 2, UnpricedModels: map[string]int{"m": 2}, Fallback: 1, FallbackModels: map[string]string{"n": "o"}},
		{Day: "2026-10-06", Unpriced: 1, UnpricedModels: map[string]int{"m": 1}, Fallback: 3, FallbackModels: map[string]string{"n": "o"}},
	}, "week")
	if len(got) != 1 || got[0].Unpriced != 3 || got[0].UnpricedModels["m"] != 3 || got[0].Fallback != 4 || got[0].FallbackModels["n"] != "o" {
		t.Errorf("got %+v", got)
	}
}

func TestRollupKeepsRetirements(t *testing.T) {
	day := costDay{Day: "2026-10-05"}
	day.addModel("claude-opus-4-1")
	day.finishRetirements()
	if len(day.Retirements) == 0 {
		t.Fatal("test model has no announced retirement")
	}
	got := costPeriods(rollupCostDays([]costDay{day, {Day: "2026-10-06"}}, "week"))
	if len(got) != 1 || len(got[0].Retirements) != len(day.Retirements) {
		t.Errorf("got %+v", got)
	}
}
