package cmd

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/spf13/cobra"
)

// Anomaly thresholds for `cost history --anomalies`.
const (
	anomalyRatio        = 1.5 // flag a day at >= this multiple of the baseline
	anomalyBaselineDays = 14  // preceding calendar days that form the baseline
	anomalyMinPriorDays = 7   // prior days with data needed for a baseline
	anomalyMinRequests  = 20  // requests a day needs to be judged
)

// costDayAnomaly is a costDay plus its cost-per-request anomaly verdict.
// RatioVsBaseline is null when the day could not be judged (too few requests
// or too little prior data).
type costDayAnomaly struct {
	costDay
	Anomaly         bool     `json:"anomaly"`
	RatioVsBaseline *float64 `json:"ratio_vs_baseline"`
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// flagAnomalies compares each day's USD per request with the median of the
// same figure over the anomalyBaselineDays calendar days before it. rows are
// per-day (no tool split) in any order and must include the baseline days
// before the oldest row to judge. Only days on or after from are returned,
// newest first.
func flagAnomalies(rows []costDay, from string) []costDayAnomaly {
	perReq := map[string]float64{}
	for _, d := range rows {
		if d.Requests > 0 {
			perReq[d.Day] = d.CostTotal / float64(d.Requests)
		}
	}
	var out []costDayAnomaly
	for _, d := range rows {
		if d.Day < from {
			continue
		}
		a := costDayAnomaly{costDay: d}
		t, err := time.Parse("2006-01-02", d.Day)
		if err == nil && d.Requests >= anomalyMinRequests {
			var prior []float64
			for i := 1; i <= anomalyBaselineDays; i++ {
				if v, ok := perReq[t.AddDate(0, 0, -i).Format("2006-01-02")]; ok {
					prior = append(prior, v)
				}
			}
			if len(prior) >= anomalyMinPriorDays {
				if base := median(prior); base > 0 {
					r := perReq[d.Day] / base
					a.RatioVsBaseline = &r
					a.Anomaly = r >= anomalyRatio-1e-9 // tolerate float error at exactly 1.5x
				}
			}
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day > out[j].Day })
	return out
}

// runCostHistoryAnomalies prints the per-day table (or JSON) with each day's
// cost-per-request verdict. It loads anomalyBaselineDays extra days so the
// oldest shown day still has a baseline, then drops them from the output.
func runCostHistoryAnomalies(cmd *cobra.Command) error {
	out := cmd.OutOrStdout()
	loadDays := costDays + anomalyBaselineDays
	rows, err := loadCostHistory(loadDays, dayBucket)
	if err != nil {
		return err
	}
	now := time.Now()
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, -(costDays - 1)).Format("2006-01-02")
	days := flagAnomalies(rows, from)

	if costJSON {
		if days == nil {
			days = []costDayAnomaly{}
		}
		data, err := json.Marshal(days)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	if len(days) == 0 {
		_, _ = fmt.Fprintf(out, "No priced AI requests in the last %d day(s).\n", costDays)
		return nil
	}
	_, _ = fmt.Fprintf(out, "%-12s %12s %10s %12s %8s\n", "DAY", "COST (USD)", "REQUESTS", "USD/REQUEST", "VS BASE")
	flagged := 0
	for _, d := range days {
		per, vs, mark := "-", "-", ""
		if d.Requests > 0 {
			per = fmt.Sprintf("%.4f", d.CostTotal/float64(d.Requests))
		}
		if d.RatioVsBaseline != nil {
			vs = fmt.Sprintf("%.2fx", *d.RatioVsBaseline)
		}
		if d.Anomaly {
			mark = "  <-- ANOMALY"
			flagged++
		}
		_, _ = fmt.Fprintf(out, "%-12s %12.4f %10d %12s %8s%s\n", d.Day, d.CostTotal, d.Requests, per, vs, mark)
	}
	_, _ = fmt.Fprintf(out, "Anomaly: USD per request at least %.1fx the median of the preceding %d days (needs %d+ requests that day and %d+ prior days of data). %d flagged.\n",
		anomalyRatio, anomalyBaselineDays, anomalyMinRequests, anomalyMinPriorDays, flagged)
	lists := make([][]cost.Retirement, len(days))
	for i, d := range days {
		lists[i] = d.Retirements
	}
	printRetirementWarnings(out, lists...)
	return nil
}
