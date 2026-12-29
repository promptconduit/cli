package cmd

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
)

// Spend read incrementally and as a whole is the same whether the log is one
// file or was closed into a segment on the way, including from a cache written
// by a version that didn't know segments.
func TestCostTotalsAcrossSegments(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	line := func(id string, at time.Time, usd float64) string {
		ts := at.Format(time.RFC3339)
		return fmt.Sprintf(`{"schema":2,"tool":"claude-code","session_id":"s","captured_at":"%s","enrichments":{"cost":{"requests":[{"request_id":"%s","ts":"%s","model":"m","model_priced":true,"tokens":{"input":1},"usd":{"total":%g}}]}}}`, ts, id, ts, usd) + "\n"
	}
	first := line("a", now.Add(-3*time.Hour), 1) + line("b", now.Add(-2*time.Hour), 2)
	second := line("c", now.Add(-time.Hour), 4)
	third := line("b", now.Add(-2*time.Hour), 2) + line("d", now.Add(-time.Minute), 8) // b is logged twice

	dir := t.TempDir()
	log := filepath.Join(dir, "events.jsonl")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(log, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	today, blocks := filepath.Join(dir, "today.json"), filepath.Join(dir, "blocks.json")
	check := func(step string, want float64) {
		t.Helper()
		got, err := todayCost(log, today, now, time.UTC)
		if err != nil || math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: today = %v, %v; want %v", step, got, err, want)
		}
		minutes, err := usageSince(log, blocks, now)
		sum := 0.0
		for _, m := range minutes {
			sum += m.USD
		}
		if err != nil || math.Abs(sum-want) > 1e-9 {
			t.Errorf("%s: blocks = %v, %v; want %v", step, sum, err, want)
		}
		minutes, err = scanUsageSince(log, now.Add(-24*time.Hour), now)
		sum = 0
		for _, m := range minutes {
			sum += m.USD
		}
		if err != nil || math.Abs(sum-want) > 1e-9 {
			t.Errorf("%s: whole scan = %v, %v; want %v", step, sum, err, want)
		}
	}

	write(first)
	check("one file", 3)
	if b, _ := os.ReadFile(today); !containsOffset(b, len(first)) {
		t.Fatalf("the cache must stay readable as the old format: %s", b)
	}
	write(first + second)
	if err := os.Rename(log, filepath.Join(dir, "events-20261229T113000.000Z.jsonl")); err != nil {
		t.Fatal(err)
	}
	check("closed, no live file", 7)
	write(third)
	check("new live file", 15)
	_ = os.Remove(today)
	_ = os.Remove(blocks)
	check("no cache", 15)

	files, err := eventlog.Files(log, now)
	if err != nil || len(files) != 2 {
		t.Errorf("files = %v, %v", files, err)
	}
}

func containsOffset(b []byte, n int) bool {
	var c struct {
		Offset int `json:"offset"`
	}
	return json.Unmarshal(b, &c) == nil && c.Offset == n
}
