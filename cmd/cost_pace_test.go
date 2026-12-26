package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Plan: custom $700/week, reset Mon 00:00 UTC. now = Wed 2026-12-16 12:00 UTC.
// Week started Mon Dec 14; 4.5 days left.
func paceFixture(t *testing.T, weekUSD, todayUSD float64, now time.Time) paceReport {
	t.Helper()
	ts := func(s string) int64 {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v.Unix()
	}
	ms := []usageMinute{
		{Minute: ts("2026-12-14T10:00:00Z"), Tool: "claude-code", USD: 100},
		{Minute: ts("2026-12-13T10:00:00Z"), Tool: "claude-code", USD: 999}, // last week
		{Minute: ts("2026-12-16T09:00:00Z"), Tool: "claude-code", USD: todayUSD},
		{Minute: ts("2026-12-16T09:00:00Z"), Tool: "cursor", USD: 500},
	}
	cfg := planConfig{Plan: "custom", WeekUSD: weekUSD, WeekReset: "mon 00:00"}
	r, err := paceCompute(ms, now, "claude-code", cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var paceNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func TestPaceOnPace(t *testing.T) {
	// 600 was left when today began, 5 days before the reset -> 120 a day.
	r := paceFixture(t, 700, 115, paceNow)
	if r.WeekUsedUSD != 215 || r.RemainingUSD != 485 || r.DaysLeft != 4.5 {
		t.Fatalf("got %+v", r)
	}
	if r.DailyBudgetUSD != 120 || r.TodayUSD != 115 || r.Status != paceOnPace {
		t.Fatalf("got %+v", r)
	}
}

// On the last day, spending part of what the morning had left is not "behind".
func TestPaceCountsTodayOnce(t *testing.T) {
	ms := []usageMinute{
		{Minute: paceNow.AddDate(0, 0, -1).Unix(), Tool: "claude-code", USD: 500},
		{Minute: paceNow.Add(-time.Hour).Unix(), Tool: "claude-code", USD: 120},
	}
	r, err := paceCompute(ms, paceNow, "claude-code", planConfig{Plan: "custom", WeekUSD: 700, WeekReset: "thu 00:00"})
	if err != nil {
		t.Fatal(err)
	}
	if r.RemainingUSD != 80 || r.DailyBudgetUSD != 200 || r.Status != paceAhead {
		t.Fatalf("got %+v", r)
	}
}

func TestPaceAhead(t *testing.T) {
	r := paceFixture(t, 700, 20, paceNow)
	if r.Status != paceAhead {
		t.Fatalf("status %q", r.Status)
	}
}

func TestPaceBehind(t *testing.T) {
	r := paceFixture(t, 700, 250, paceNow)
	if r.Status != paceBehind {
		t.Fatalf("status %q", r.Status)
	}
}

func TestPaceOverLimit(t *testing.T) {
	r := paceFixture(t, 150, 100, paceNow)
	if r.RemainingUSD != 0 || r.DailyBudgetUSD != 10 || r.Status != paceBehind {
		t.Fatalf("got %+v", r)
	}
}

func TestPaceResetBoundary(t *testing.T) {
	// Exactly at the reset: a fresh week, 7 days left, nothing used.
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	r := paceFixture(t, 700, 0, now)
	if r.WeekUsedUSD != 0 || r.DaysLeft != 7 || r.DailyBudgetUSD != 100 || r.TodayUSD != 0 {
		t.Fatalf("got %+v", r)
	}
	// One minute before: still last week, and all that was left this morning
	// is the budget for today.
	before := now.Add(-time.Minute)
	ms := []usageMinute{{Minute: before.Add(-time.Hour).Unix(), Tool: "claude-code", USD: 100}}
	r2, err := paceCompute(ms, before, "claude-code", planConfig{Plan: "custom", WeekUSD: 700, WeekReset: "mon 00:00"})
	if err != nil {
		t.Fatal(err)
	}
	if r2.RemainingUSD != 600 || r2.DailyBudgetUSD != 700 || r2.DaysLeft > 0.01 {
		t.Fatalf("got %+v", r2)
	}
}

func TestPaceResetEarlierToday(t *testing.T) {
	// Reset at 06:00 today: usage before it belongs to last week.
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ms := []usageMinute{
		{Minute: time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC).Unix(), Tool: "claude-code", USD: 50},
		{Minute: time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC).Unix(), Tool: "claude-code", USD: 10},
	}
	r, err := paceCompute(ms, now, "claude-code", planConfig{Plan: "custom", WeekUSD: 700, WeekReset: "wed 06:00"})
	if err != nil {
		t.Fatal(err)
	}
	if r.WeekUsedUSD != 10 || r.TodayUSD != 10 {
		t.Fatalf("got %+v", r)
	}
}

func TestPaceNoPlan(t *testing.T) {
	r, err := paceCompute(nil, paceNow, "claude-code", planConfig{})
	if err != nil || r.HasPlan {
		t.Fatalf("got %+v %v", r, err)
	}
	var b bytes.Buffer
	renderPaceHuman(&b, r)
	if !strings.Contains(b.String(), "promptconduit cost plan") {
		t.Fatalf("message %q", b.String())
	}
}

func TestPaceJSONFields(t *testing.T) {
	r := paceFixture(t, 700, 100, paceNow)
	var b bytes.Buffer
	if err := printMemoryJSON(&b, r); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"week_used_usd", "remaining_usd", "days_left", "daily_budget_usd", "today_usd", "status"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
}
