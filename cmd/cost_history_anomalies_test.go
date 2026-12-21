package cmd

import (
	"math"
	"testing"
	"time"
)

// anomalyRows builds consecutive days ending 2026-10-20: oldest first, each
// with the given requests and USD per request.
func anomalyRows(reqs []int, perReq []float64) []costDay {
	end := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	rows := make([]costDay, len(reqs))
	for i := range reqs {
		day := end.AddDate(0, 0, -(len(reqs) - 1 - i)).Format("2006-01-02")
		rows[i] = costDay{Day: day, Requests: reqs[i], CostTotal: float64(reqs[i]) * perReq[i]}
	}
	return rows
}

func repeat[T any](v T, n int) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func lastDay(t *testing.T, rows []costDay) costDayAnomaly {
	t.Helper()
	out := flagAnomalies(rows, "0000-00-00")
	if len(out) != len(rows) {
		t.Fatalf("got %d rows, want %d", len(out), len(rows))
	}
	return out[0] // newest first
}

func TestAnomalyFlagsThreeX(t *testing.T) {
	reqs := append(repeat(50, 14), 50)
	per := append(repeat(0.10, 14), 0.30)
	got := lastDay(t, anomalyRows(reqs, per))
	if !got.Anomaly || got.RatioVsBaseline == nil || math.Abs(*got.RatioVsBaseline-3) > 1e-9 {
		t.Fatalf("want anomaly at ratio 3, got %+v ratio=%v", got.Anomaly, got.RatioVsBaseline)
	}
	for _, d := range flagAnomalies(anomalyRows(reqs, per), "0000-00-00")[1:] {
		if d.Anomaly {
			t.Errorf("baseline day %s flagged", d.Day)
		}
	}
}

func TestAnomalyThresholdEdges(t *testing.T) {
	base := repeat(0.10, 14)
	cases := []struct {
		name     string
		reqs     []int
		per      []float64
		anomaly  bool
		hasRatio bool
	}{
		{"exactly 1.5x flags", append(repeat(50, 14), 50), append(base, 0.15), true, true},
		{"just under 1.5x", append(repeat(50, 14), 50), append(base, 0.1499), false, true},
		{"19 requests never flagged", append(repeat(50, 14), 19), append(base, 0.50), false, false},
		{"20 requests judged", append(repeat(50, 14), 20), append(base, 0.50), true, true},
		{"6 prior days never flagged", append(repeat(50, 6), 50), append(repeat(0.10, 6), 0.50), false, false},
		{"7 prior days judged", append(repeat(50, 7), 50), append(repeat(0.10, 7), 0.50), true, true},
	}
	for _, c := range cases {
		got := lastDay(t, anomalyRows(c.reqs, c.per))
		if got.Anomaly != c.anomaly || (got.RatioVsBaseline != nil) != c.hasRatio {
			t.Errorf("%s: anomaly=%v ratio=%v", c.name, got.Anomaly, got.RatioVsBaseline)
		}
	}
}

func TestAnomalyBaselineIgnoresOlderThan14Days(t *testing.T) {
	// 10 old expensive days, then 14 cheap days, then a spike: only the 14
	// cheap days form the baseline.
	reqs := repeat(50, 25)
	per := append(append(repeat(5.0, 10), repeat(0.10, 14)...), 0.30)
	got := lastDay(t, anomalyRows(reqs, per))
	if !got.Anomaly || math.Abs(*got.RatioVsBaseline-3) > 1e-9 {
		t.Fatalf("got %+v ratio=%v", got.Anomaly, got.RatioVsBaseline)
	}
}

func TestAnomalyFromTrimsBaselineRows(t *testing.T) {
	rows := anomalyRows(repeat(50, 15), append(repeat(0.10, 14), 0.30))
	out := flagAnomalies(rows, rows[14].Day)
	if len(out) != 1 || !out[0].Anomaly {
		t.Fatalf("got %+v", out)
	}
}
