package cmd

import (
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

// costPeriod is one `cost history --by week|month` row. Period is an ISO week
// ("2026-W53", Monday start) or a calendar month ("2026-12"), in local time.
// A period cut by the --days window holds only the days inside it.
type costPeriod struct {
	Period              string            `json:"period"`
	Cost                float64           `json:"cost"`
	SubagentCost        float64           `json:"subagent_cost"`
	Requests            int               `json:"requests"`
	Tokens              int64             `json:"tokens"`
	UsdPerMillionTokens *float64          `json:"usd_per_million_tokens"`
	CacheHitRate        *float64          `json:"cache_hit_rate"`
	Unpriced            int               `json:"unpriced"`
	MissingUsage        int               `json:"missing_usage_requests"`
	UnpricedModels      map[string]int    `json:"unpriced_models,omitempty"`
	Fallback            int               `json:"fallback_priced,omitempty"`
	FallbackModels      map[string]string `json:"fallback_models,omitempty"`
	Currency            string            `json:"currency"`
	// Retirements lists announced retirements of models used in the period.
	Retirements []cost.Retirement `json:"retirements"`
}

func isPeriodGrouping(by string) bool { return by == "week" || by == "month" }

// periodKey maps a "2006-01-02" day to its ISO week or calendar month.
func periodKey(day, by string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	if by == "month" {
		return t.Format("2006-01")
	}
	year, week := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

// rollupCostDays sums daily rows into one row per week or month, newest first.
// The returned rows carry the period key in Day.
func rollupCostDays(days []costDay, by string) []costDay {
	byKey := map[string]*costDay{}
	for _, d := range days {
		key := periodKey(d.Day, by)
		p := byKey[key]
		if p == nil {
			p = &costDay{Day: key, Currency: d.Currency}
			byKey[key] = p
		}
		p.add(d)
	}
	out := make([]costDay, 0, len(byKey))
	for _, p := range byKey {
		p.finishRates()
		p.finishRetirements()
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day > out[j].Day })
	return out
}

// add sums another row's totals into d. Call finishRates afterwards.
func (d *costDay) add(o costDay) {
	d.CostTotal += o.CostTotal
	d.SubagentCost += o.SubagentCost
	d.Input += o.Input
	d.Output += o.Output
	d.CacheRead += o.CacheRead
	d.CacheWrite += o.CacheWrite
	d.CacheWrite5mTokens += o.CacheWrite5mTokens
	d.CacheWrite1hTokens += o.CacheWrite1hTokens
	d.Requests += o.Requests
	d.MissingUsage += o.MissingUsage
	d.pricedTokens += o.pricedTokens
	for m := range o.models {
		d.addModel(m)
	}
	for m, n := range o.UnpricedModels {
		d.addUnpriced(m, n)
	}
	// Fallback counts requests, so it is summed apart from the model names.
	d.Fallback += o.Fallback
	for m, as := range o.FallbackModels {
		d.addFallback(m, as, 0)
	}
}

func (d costDay) allTokens() int64 {
	return d.Input + d.Output + d.CacheRead + d.CacheWrite
}

// costPeriods converts rolled-up rows to their --json shape (never null).
func costPeriods(rows []costDay) []costPeriod {
	out := make([]costPeriod, 0, len(rows))
	for _, r := range rows {
		out = append(out, costPeriod{
			Period:              r.Day,
			Cost:                r.CostTotal,
			SubagentCost:        r.SubagentCost,
			Requests:            r.Requests,
			Tokens:              r.allTokens(),
			UsdPerMillionTokens: r.UsdPerMillionTokens,
			CacheHitRate:        r.CacheHitRate,
			Unpriced:            r.Unpriced,
			MissingUsage:        r.MissingUsage,
			UnpricedModels:      r.UnpricedModels,
			Fallback:            r.Fallback,
			FallbackModels:      r.FallbackModels,
			Currency:            r.Currency,
			Retirements:         r.Retirements,
		})
	}
	return out
}

// printPeriodRows writes the week or month table, header and rows only.
func printPeriodRows(out io.Writer, rows []costDay, by string) {
	header := "WEEK"
	if by == "month" {
		header = "MONTH"
	}
	_, _ = fmt.Fprintf(out, "%-12s %12s %10s %14s %12s %10s\n", header, "COST (USD)", "REQUESTS", "TOKENS", "USD/1M tok", "Cache hit")
	for _, r := range rows {
		_, _ = fmt.Fprintf(out, "%-12s %12.4f %10d %14d %12s %10s\n", r.Day, r.CostTotal, r.Requests, r.allTokens(), fmtUSDPerMillion(r.UsdPerMillionTokens), fmtCacheHit(r.CacheHitRate))
	}
}
