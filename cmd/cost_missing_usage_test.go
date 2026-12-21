package cmd

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestMissingUsageHistoryAndSessions(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, loc)
	line := func(reqs ...string) string {
		return `{"schema":2,"session_id":"s1","tool":"claude-code","captured_at":"2026-10-08T10:00:00Z","enrichments":{"cost":{"requests":[` + strings.Join(reqs, ",") + `]}}}`
	}
	withMissing := line(
		costReq("a", "2026-10-08T09:00:00Z", true, 1.5, 100, 50, 0),
		costReq("m1", "2026-10-08T09:01:00Z", true, 0, 0, 0, 0),
		costReq("m2", "2026-10-08T09:02:00Z", true, 0, 0, 0, 0),
	)
	without := line(costReq("a", "2026-10-08T09:00:00Z", true, 1.5, 100, 50, 0))

	days, err := aggregateCostHistory(strings.NewReader(withMissing), now, 1, loc)
	if err != nil || len(days) != 1 {
		t.Fatalf("days=%v err=%v", days, err)
	}
	base, _ := aggregateCostHistory(strings.NewReader(without), now, 1, loc)
	d := days[0]
	if d.MissingUsage != 2 || d.Requests != 3 {
		t.Fatalf("missing=%d requests=%d", d.MissingUsage, d.Requests)
	}
	// Nothing is estimated: totals match the log without the usage-less requests.
	if d.CostTotal != base[0].CostTotal || d.Input != base[0].Input || d.Output != base[0].Output {
		t.Fatalf("totals changed: %+v vs %+v", d, base[0])
	}

	rows, err := aggregateCostSessions(strings.NewReader(withMissing), now, 1, loc, "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if rows[0].MissingUsageRequests != 2 || rows[0].Requests != 3 || rows[0].Tokens != 150 || rows[0].USD != 1.5 {
		t.Fatalf("row: %+v", rows[0])
	}
}

func TestPrintMissingUsageNote(t *testing.T) {
	var b bytes.Buffer
	printMissingUsageNote(&b, 0, 10)
	if b.Len() != 0 {
		t.Fatalf("note printed for zero: %q", b.String())
	}
	printMissingUsageNote(&b, 2, 8)
	if !strings.Contains(b.String(), "2 request(s) (25.0%) had no usage data; total is a lower bound") {
		t.Fatalf("got %q", b.String())
	}
}
