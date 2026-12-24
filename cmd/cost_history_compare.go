package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// periodTotals is one comparison window summed over its days.
type periodTotals struct {
	From     string  `json:"from"`
	To       string  `json:"to"`
	Cost     float64 `json:"cost_total"`
	Requests int     `json:"requests"`
	Tokens   int64   `json:"tokens"`
}

// deltaPct is the percent change from the previous period to the current one.
// A field is nil (JSON null, "n/a" in text) when the previous value is zero.
type deltaPct struct {
	Cost     *float64 `json:"cost_total"`
	Requests *float64 `json:"requests"`
	Tokens   *float64 `json:"tokens"`
}

// historyCompare is the --compare --json shape: the daily rows plus period totals.
type historyCompare struct {
	Days     []costDay    `json:"days"`
	Current  periodTotals `json:"current"`
	Previous periodTotals `json:"previous"`
	DeltaPct deltaPct     `json:"delta_pct"`
}

// historyPeriodCompare is the --compare --by week|month --json shape: the
// current window's period rows in place of its days.
type historyPeriodCompare struct {
	Periods  []costPeriod `json:"periods"`
	Current  periodTotals `json:"current"`
	Previous periodTotals `json:"previous"`
	DeltaPct deltaPct     `json:"delta_pct"`
}

// pctChange returns (cur-prev)/prev*100, or nil when prev is zero.
func pctChange(cur, prev float64) *float64 {
	if prev == 0 {
		return nil
	}
	v := (cur - prev) / prev * 100
	return &v
}

func fmtPct(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%+.1f%%", *p)
}

// splitCompareWindows splits per-day rows covering the last 2*days calendar
// days into the current window (the last `days` days, today included) and the
// previous window (the `days` days right before it). The boundary is a day
// string, so the windows neither overlap nor leave a gap.
func splitCompareWindows(rows []costDay, now time.Time, days int, loc *time.Location) historyCompare {
	nowLocal := now.In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	const layout = "2006-01-02"
	curFrom := today.AddDate(0, 0, -(days - 1))
	prevFrom := curFrom.AddDate(0, 0, -days)
	prevTo := curFrom.AddDate(0, 0, -1)

	res := historyCompare{
		Days:     []costDay{},
		Current:  periodTotals{From: curFrom.Format(layout), To: today.Format(layout)},
		Previous: periodTotals{From: prevFrom.Format(layout), To: prevTo.Format(layout)},
	}
	for _, d := range rows {
		p := &res.Current
		if d.Day < res.Current.From {
			p = &res.Previous
		} else {
			res.Days = append(res.Days, d)
		}
		p.Cost += d.CostTotal
		p.Requests += d.Requests
		p.Tokens += d.Input + d.Output + d.CacheRead + d.CacheWrite
	}
	res.DeltaPct = deltaPct{
		Cost:     pctChange(res.Current.Cost, res.Previous.Cost),
		Requests: pctChange(float64(res.Current.Requests), float64(res.Previous.Requests)),
		Tokens:   pctChange(float64(res.Current.Tokens), float64(res.Previous.Tokens)),
	}
	return res
}

func printCompareSummary(out io.Writer, c historyCompare) {
	_, _ = fmt.Fprintf(out, "Current  %s..%s: $%.4f, %d requests, %d tokens\n", c.Current.From, c.Current.To, c.Current.Cost, c.Current.Requests, c.Current.Tokens)
	_, _ = fmt.Fprintf(out, "Previous %s..%s: $%.4f, %d requests, %d tokens\n", c.Previous.From, c.Previous.To, c.Previous.Cost, c.Previous.Requests, c.Previous.Tokens)
	_, _ = fmt.Fprintf(out, "Change: cost %s, requests %s, tokens %s\n", fmtPct(c.DeltaPct.Cost), fmtPct(c.DeltaPct.Requests), fmtPct(c.DeltaPct.Tokens))
}

// runCostHistoryCompare handles `cost history --compare`.
func runCostHistoryCompare(out io.Writer) error {
	rows, err := loadCostHistory(costDays*2, dayBucket)
	if err != nil {
		return err
	}
	c := splitCompareWindows(rows, time.Now(), costDays, time.Local)
	var periods []costDay
	if isPeriodGrouping(costBy) {
		periods = rollupCostDays(c.Days, costBy)
	}
	if costJSON {
		var shape any = c
		if isPeriodGrouping(costBy) {
			shape = historyPeriodCompare{Periods: costPeriods(periods), Current: c.Current, Previous: c.Previous, DeltaPct: c.DeltaPct}
		}
		data, err := json.Marshal(shape)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	if len(periods) > 0 {
		printPeriodRows(out, periods, costBy)
	}
	printCompareSummary(out, c)
	printRetirementWarnings(out, dayRetirements(c.Days)...)
	return nil
}
