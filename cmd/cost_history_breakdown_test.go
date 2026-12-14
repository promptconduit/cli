package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func toolLine(tool, line string) string {
	return strings.Replace(line, `{"schema":2,`, `{"schema":2,"tool":"`+tool+`",`, 1)
}

func breakdownLog() string {
	return strings.Join([]string{
		toolLine("claude-code", costLine("2026-10-29T09:10:00Z", costReq("r1", "2026-10-29T09:10:00Z", true, 1.00, 10, 1, 0))),
		toolLine("cursor", costLine("2026-10-29T09:50:00Z", costReq("r2", "2026-10-29T09:50:00Z", true, 0.50, 5, 1, 0))),
		toolLine("claude-code", costLine("2026-10-28T23:30:00Z", costReq("r3", "2026-10-28T23:30:00Z", true, 2.00, 20, 2, 0))),
		toolLine("claude-code", subagentLine("2026-10-29T14:05:00Z", "a1", "claude-opus-5-5", 4, 2.50, "true")),
	}, "\n")
}

func TestHourlyBuckets(t *testing.T) {
	now := time.Date(2026, 10, 29, 15, 0, 0, 0, time.UTC)
	rows, err := aggregateCostHistoryBy(strings.NewReader(breakdownLog()), now, 7, time.UTC, hourBucket)
	if err != nil {
		t.Fatal(err)
	}
	hours := hourlyBuckets(rows)
	if len(hours) != 24 {
		t.Fatalf("want 24 buckets, got %d", len(hours))
	}
	if h := hours[9]; !approx(h.CostTotal, 1.50) || h.Requests != 2 || h.Tokens != 17 {
		t.Errorf("hour 9 = %+v", h)
	}
	if h := hours[14]; !approx(h.CostTotal, 2.50) || !approx(h.SubagentCost, 2.50) || h.Requests != 4 {
		t.Errorf("hour 14 (subagent) = %+v", h)
	}
	if h := hours[23]; !approx(h.CostTotal, 2.00) {
		t.Errorf("hour 23 = %+v", h)
	}
	if hours[0].Requests != 0 || hours[0].Hour != 0 {
		t.Errorf("hour 0 should be zero-filled: %+v", hours[0])
	}
}

func TestByToolRowsPerDayAndTool(t *testing.T) {
	now := time.Date(2026, 10, 29, 15, 0, 0, 0, time.UTC)
	rows, err := aggregateCostHistoryBy(strings.NewReader(breakdownLog()), now, 7, time.UTC, dayToolBucket)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("want 3 day/tool rows, got %+v", rows)
	}
	want := []struct {
		day, tool string
		usd       float64
	}{{"2026-10-29", "claude-code", 3.50}, {"2026-10-29", "cursor", 0.50}, {"2026-10-28", "claude-code", 2.00}}
	for i, w := range want {
		if rows[i].Day != w.day || rows[i].Tool != w.tool || !approx(rows[i].CostTotal, w.usd) {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], w)
		}
	}
	if !approx(rows[0].SubagentCost, 2.50) {
		t.Errorf("subagent spend must stay included: %+v", rows[0])
	}
}

func TestDefaultBucketUnchangedAndNoToolField(t *testing.T) {
	now := time.Date(2026, 10, 29, 15, 0, 0, 0, time.UTC)
	rows, _ := aggregateCostHistory(strings.NewReader(breakdownLog()), now, 7, time.UTC)
	if len(rows) != 2 || !approx(rows[0].CostTotal, 4.00) {
		t.Fatalf("default rows = %+v", rows)
	}
	data, _ := json.Marshal(rows[0])
	if strings.Contains(string(data), `"tool"`) {
		t.Errorf("default JSON must not carry tool: %s", data)
	}
}

func TestCostHistoryFlagValidation(t *testing.T) {
	defer func(d int, h bool, b string) { costDays, costHourly, costBy = d, h, b }(costDays, costHourly, costBy)
	cmd := costHistoryCmd
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cases := []struct {
		days   int
		hourly bool
		by     string
		errHas string
	}{
		{400, false, "", "at most 365"},
		{7, false, "model", "must be \"tool\""},
		{7, true, "tool", "cannot be combined"},
	}
	for _, c := range cases {
		costDays, costHourly, costBy = c.days, c.hourly, c.by
		err := runCostHistory(cmd, nil)
		if err == nil || !strings.Contains(err.Error(), c.errHas) {
			t.Errorf("days=%d by=%q: err=%v, want %q", c.days, c.by, err, c.errHas)
		}
	}
}
