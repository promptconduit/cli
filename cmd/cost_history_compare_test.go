package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func compareRows(t *testing.T, log string, now time.Time, days int) historyCompare {
	t.Helper()
	rows, err := aggregateCostHistoryBy(strings.NewReader(log), now, days*2, time.UTC, dayBucket)
	if err != nil {
		t.Fatal(err)
	}
	return splitCompareWindows(rows, now, days, time.UTC)
}

func TestCompareWindowBoundaries(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	// --days 2: current = Oct 7-8, previous = Oct 5-6. Probe every edge.
	log := strings.Join([]string{
		costLine("2026-10-08T10:00:00Z", costReq("cur-today", "2026-10-08T10:00:00Z", true, 1, 1, 1, 0)),
		costLine("2026-10-07T00:00:00Z", costReq("cur-first", "2026-10-07T00:00:00Z", true, 2, 1, 1, 0)),
		costLine("2026-10-06T23:59:59Z", costReq("prev-last", "2026-10-06T23:59:59Z", true, 4, 1, 1, 0)),
		costLine("2026-10-05T00:00:00Z", costReq("prev-first", "2026-10-05T00:00:00Z", true, 8, 1, 1, 0)),
		costLine("2026-10-04T23:59:59Z", costReq("too-old", "2026-10-04T23:59:59Z", true, 100, 1, 1, 0)),
	}, "\n")
	c := compareRows(t, log, now, 2)

	if c.Current.From != "2026-10-07" || c.Current.To != "2026-10-08" {
		t.Errorf("current window = %s..%s", c.Current.From, c.Current.To)
	}
	if c.Previous.From != "2026-10-05" || c.Previous.To != "2026-10-06" {
		t.Errorf("previous window = %s..%s", c.Previous.From, c.Previous.To)
	}
	if c.Current.Cost != 3 || c.Current.Requests != 2 {
		t.Errorf("current = %+v, want cost 3 / 2 requests", c.Current)
	}
	if c.Previous.Cost != 12 || c.Previous.Requests != 2 {
		t.Errorf("previous = %+v, want cost 12 / 2 requests (no overlap, no gap)", c.Previous)
	}
	if len(c.Days) != 2 {
		t.Errorf("days = %d rows, want only the current window's 2", len(c.Days))
	}
	if c.DeltaPct.Cost == nil || *c.DeltaPct.Cost != -75 {
		t.Errorf("cost delta = %v, want -75", c.DeltaPct.Cost)
	}
}

func TestCompareZeroPreviousIsNA(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	log := costLine("2026-10-08T10:00:00Z", costReq("r1", "2026-10-08T10:00:00Z", true, 1.5, 10, 5, 0))
	c := compareRows(t, log, now, 7)

	if c.Previous.Cost != 0 || c.DeltaPct.Cost != nil || c.DeltaPct.Requests != nil || c.DeltaPct.Tokens != nil {
		t.Fatalf("empty previous period should give nil deltas, got %+v", c)
	}
	var buf bytes.Buffer
	printCompareSummary(&buf, c)
	if !strings.Contains(buf.String(), "cost n/a, requests n/a, tokens n/a") {
		t.Errorf("summary missing n/a:\n%s", buf.String())
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["previous"]; !ok {
		t.Error("json lacks previous")
	}
	if string(got["delta_pct"]) != `{"cost_total":null,"requests":null,"tokens":null}` {
		t.Errorf("delta_pct = %s", got["delta_pct"])
	}
}

func TestCompareDeltaPercent(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	log := strings.Join([]string{
		costLine("2026-10-08T10:00:00Z", costReq("a", "2026-10-08T10:00:00Z", true, 3, 10, 0, 0)),
		costLine("2026-10-01T10:00:00Z", costReq("b", "2026-10-01T10:00:00Z", true, 2, 5, 0, 0)),
	}, "\n")
	c := compareRows(t, log, now, 7)
	if c.DeltaPct.Cost == nil || *c.DeltaPct.Cost != 50 {
		t.Errorf("cost delta = %v, want 50", c.DeltaPct.Cost)
	}
	if got := fmtPct(c.DeltaPct.Tokens); got != "+100.0%" {
		t.Errorf("tokens delta = %s", got)
	}
}
