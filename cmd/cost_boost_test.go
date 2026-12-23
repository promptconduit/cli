package cmd

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testBoost = &planBoost{Multiplier: 2, From: "2026-12-21", To: "2027-01-03"}

func boostPlan(b *planBoost) planConfig {
	return planConfig{Plan: "custom", BlockUSD: 40, WeekUSD: 400, Boost: b}
}

func TestBoostHalvesPercentInsideWindow(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ms := []usageMinute{minuteAt(now.Add(-time.Hour), 20)}

	plain, err := blocksForecast(ms, now, "claude-code", boostPlan(nil))
	if err != nil {
		t.Fatal(err)
	}
	got, err := blocksForecast(ms, now, "claude-code", boostPlan(testBoost))
	if err != nil {
		t.Fatal(err)
	}
	if *plain.Current.Percent != 50 || *got.Current.Percent != 25 || *plain.Week.Percent != 5 || *got.Week.Percent != 2.5 {
		t.Errorf("percent: plain %v/%v, boosted %v/%v", *plain.Current.Percent, *plain.Week.Percent, *got.Current.Percent, *got.Week.Percent)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"boost":{"multiplier":2,`) || got.Current.BoostMultiplier != 2 || got.BoostHint != "" {
		t.Errorf("boosted json = %s", b)
	}
	if plain.Boost != nil || plain.BoostHint == "" {
		t.Errorf("without a boost: boost %v, hint %q", plain.Boost, plain.BoostHint)
	}
	var out bytes.Buffer
	renderBlocksHuman(&out, got, now)
	if !strings.Contains(out.String(), "2x limit boost") {
		t.Errorf("table isn't labeled:\n%s", out.String())
	}
	if s := statuslineBlock(got, now); !strings.HasPrefix(s, "block 25% (2x boost)") {
		t.Errorf("statusline = %q", s)
	}

	pace, err := paceCompute(ms, now, "claude-code", boostPlan(testBoost))
	if err != nil {
		t.Fatal(err)
	}
	if pace.WeekLimitUSD != 800 || pace.Boost == nil {
		t.Errorf("pace limit = %v, boost %v", pace.WeekLimitUSD, pace.Boost)
	}

	// $50 in one block is over a $40 limit, and under it when doubled.
	ms[0].USD = 50
	fit, err := planFitCompute(ms, now, "claude-code", 1, boostPlan(testBoost), &planLimits{BlockUSD: 40, WeekUSD: 40})
	if err != nil {
		t.Fatal(err)
	}
	row := fit.Plans[len(fit.Plans)-1]
	if row.BlocksUnder != 1 || row.WeeksUnder != 1 || fit.Boost == nil || fit.BoostedWeeks != 1 || fit.BoostedBlocks != 1 {
		t.Errorf("plan-fit row %+v, report boost %v (%d weeks, %d blocks)", row, fit.Boost, fit.BoostedWeeks, fit.BoostedBlocks)
	}
}

func TestBoostOutsideWindowChangesNothing(t *testing.T) {
	for _, now := range []time.Time{
		time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), // before
		time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC),  // after
	} {
		ms := []usageMinute{minuteAt(now.Add(-time.Hour), 20)}
		for name, run := range map[string]func(planConfig) (interface{}, error){
			"blocks": func(c planConfig) (interface{}, error) { return blocksForecast(ms, now, "claude-code", c) },
			"pace":   func(c planConfig) (interface{}, error) { return paceCompute(ms, now, "claude-code", c) },
			"plan-fit": func(c planConfig) (interface{}, error) {
				return planFitCompute(ms, now, "claude-code", 1, c, nil)
			},
		} {
			plain, err1 := run(boostPlan(nil))
			boosted, err2 := run(boostPlan(testBoost))
			if err1 != nil || err2 != nil {
				t.Fatal(err1, err2)
			}
			if !reflect.DeepEqual(plain, boosted) {
				t.Errorf("%s at %s differs:\n%+v\n%+v", name, now.Format(boostDateLayout), plain, boosted)
			}
		}
	}
}

func TestCalibrateDuringBoostStoresBaseline(t *testing.T) {
	planHistoryFixture(t) // $8 used in the current block
	now := time.Now()
	runPlanCmd(t, "boost", "2", "--from", now.AddDate(0, 0, -1).Format(boostDateLayout), "--to", now.AddDate(0, 0, 1).Format(boostDateLayout))
	runPlanCmd(t, "--calibrate", "25")

	// $8 shown as 25% is a $32 boosted limit, so $16 at baseline.
	if c := readPlanConfig(planPath()); c.BlockUSD != 16 || c.Boost == nil {
		t.Errorf("saved plan = %+v", c)
	}
	records := planHistoryJSON(t)
	if len(records) != 1 || records[0].LimitUSD != 16 || records[0].BoostMultiplier != 2 {
		t.Errorf("history = %+v", records)
	}
}

func TestPlanBoostSetAndClear(t *testing.T) {
	planHistoryFixture(t)
	for _, bad := range []struct {
		m        float64
		from, to string
	}{{1, "2026-12-21", "2027-01-03"}, {2, "", "2027-01-03"}, {2, "2027-01-03", "2026-12-21"}} {
		if _, err := newBoost(bad.m, bad.from, bad.to); err == nil {
			t.Errorf("newBoost(%v, %q, %q) accepted", bad.m, bad.from, bad.to)
		}
	}
	runPlanCmd(t, "boost", "2", "--from", testBoost.From, "--to", testBoost.To)
	if c := readPlanConfig(planPath()); c.Boost == nil || *c.Boost != *testBoost || c.Plan != "pro" {
		t.Fatalf("saved plan = %+v", c)
	}
	runPlanCmd(t, "boost", "--clear")
	if c := readPlanConfig(planPath()); c.Boost != nil || c.Plan != "pro" {
		t.Errorf("after clear = %+v", c)
	}
}
