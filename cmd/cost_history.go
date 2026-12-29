package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
	"github.com/spf13/cobra"
)

// costDay is one calendar day (local time) of priced requests. CostTotal and
// the token/request counts include subagent spend (Claude Code writes each
// subagent to its own transcript, priced on SubagentStop); SubagentCost is
// that share. UnpricedModels names the models behind Unpriced, with counts.
type costDay struct {
	Day          string  `json:"day"`
	CostTotal    float64 `json:"cost_total"`
	SubagentCost float64 `json:"subagent_cost"`
	Input        int64   `json:"input"`
	Output       int64   `json:"output"`
	CacheRead    int64   `json:"cache_read"`
	CacheWrite   int64   `json:"cache_write"`
	// CacheWrite5mTokens + CacheWrite1hTokens equal CacheWrite; requests with
	// no TTL data count as 5m.
	CacheWrite5mTokens int64 `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64 `json:"cache_write_1h_tokens"`
	Requests           int   `json:"requests"`
	Unpriced           int   `json:"unpriced"`
	// MissingUsage counts requests with no token usage (not estimated).
	MissingUsage   int            `json:"missing_usage_requests"`
	UnpricedModels map[string]int `json:"unpriced_models,omitempty"`
	// Fallback counts requests priced at another model's rates because theirs
	// has no row in the rate table; FallbackModels maps each to that model.
	Fallback       int               `json:"fallback_priced,omitempty"`
	FallbackModels map[string]string `json:"fallback_models,omitempty"`
	Currency       string            `json:"currency"`
	// UsdPerMillionTokens is CostTotal per 1M tokens of priced requests only
	// (unpriced models are left out of both sides); null when there are none.
	UsdPerMillionTokens *float64 `json:"usd_per_million_tokens"`
	// CacheHitRate is CacheRead / (Input + CacheRead + CacheWrite); null when
	// that denominator is zero.
	CacheHitRate *float64 `json:"cache_hit_rate"`
	// Retirements lists announced retirements of models used in the row.
	Retirements []cost.Retirement `json:"retirements"`
	models      map[string]bool
	// pricedTokens sums every token of requests whose model is priced.
	pricedTokens int64
	// Tool is set only by the --by tool breakdown (one row per day and tool).
	Tool string `json:"tool,omitempty"`
}

// maxCostDays caps --days: the local log is trimmed to its retention window, so
// a longer look-back is never complete anyway.
const maxCostDays = 365

// bucketFunc maps a request time and capture tool to its aggregation bucket: a
// unique key plus the row template (Day/Tool) for a new bucket.
type bucketFunc func(t time.Time, tool string) (string, costDay)

func dayBucket(t time.Time, _ string) (string, costDay) {
	day := t.Format("2006-01-02")
	return day, costDay{Day: day}
}

func dayToolBucket(t time.Time, tool string) (string, costDay) {
	if tool == "" {
		tool = "unknown"
	}
	day := t.Format("2006-01-02")
	return day + "\x00" + tool, costDay{Day: day, Tool: tool}
}

func hourBucket(t time.Time, _ string) (string, costDay) {
	h := fmt.Sprintf("%02d", t.Hour())
	return h, costDay{Day: h}
}

// historyEnvelope is the slice of a v2 envelope that cost history reads: the
// `cost` enrichment's requests, the `subagent` enrichment's priced totals, plus
// captured_at as a timestamp fallback.
type historyEnvelope struct {
	Tool        string `json:"tool"`
	CapturedAt  string `json:"captured_at"`
	Enrichments struct {
		Cost *struct {
			Requests []struct {
				RequestID   string      `json:"request_id"`
				Timestamp   string      `json:"ts"`
				Model       string      `json:"model"`
				ModelPriced bool        `json:"model_priced"`
				PricedAs    string      `json:"priced_as"`
				Tokens      cost.Tokens `json:"tokens"`
				USD         cost.Cost   `json:"usd"`
			} `json:"requests"`
		} `json:"cost"`
		Subagent *historySubagent `json:"subagent"`
	} `json:"enrichments"`
}

// historySubagent is the SubagentStop slice of the `subagent` enrichment: the
// subagent transcript's priced totals. The main-turn `cost` enrichment never
// includes these requests (they live in a separate transcript), so adding them
// does not double count.
type historySubagent struct {
	AgentID          string       `json:"agent_id"`
	Phase            string       `json:"phase"`
	Requests         int          `json:"requests"`
	Model            string       `json:"model"`
	Tokens           *cost.Tokens `json:"tokens"`
	USD              *cost.Cost   `json:"usd"`
	ModelPriced      *bool        `json:"model_priced"`
	UnpricedRequests int          `json:"unpriced_requests"`
	UnpricedModel    string       `json:"unpriced_model"`
	FallbackRequests int          `json:"fallback_requests"`
	FallbackModel    string       `json:"fallback_model"`
	PricedAs         string       `json:"priced_as"`
}

// costEnrichmentKey and subagentEnrichmentKey cheaply pre-filter event-log
// lines: most envelopes carry neither, and full JSON decoding of large tool
// payloads is wasted.
var (
	costEnrichmentKey     = []byte(`"cost":`)
	subagentEnrichmentKey = []byte(`"subagent":`)
)

// requestTime returns the request's timestamp: its own `ts`, else the
// envelope's captured_at (also when `ts` is present but unparseable).
func requestTime(ts, capturedAt string) (time.Time, bool) {
	for _, s := range []string{ts, capturedAt} {
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// aggregateCostHistory sums the `cost` and `subagent` enrichments in an
// events.jsonl stream into per-day totals for the last `days` calendar days
// (today included), newest first. Requests without a request_id are skipped,
// and a request (or subagent) repeated across envelopes is counted once (first
// in-window occurrence wins). Malformed lines are skipped and lines have no
// length cap (raw tool payloads can be very large). Days are bucketed in loc.
// days must be >= 1.
func aggregateCostHistory(r io.Reader, now time.Time, days int, loc *time.Location) ([]costDay, error) {
	return aggregateCostHistoryBy(r, now, days, loc, dayBucket)
}

// aggregateCostHistoryBy is aggregateCostHistory with a caller-chosen bucket.
// Rows come back sorted by Day descending, then Tool ascending.
func aggregateCostHistoryBy(r io.Reader, now time.Time, days int, loc *time.Location, bucket bucketFunc) ([]costDay, error) {
	if days < 1 {
		return nil, fmt.Errorf("days must be at least 1, got %d", days)
	}
	nowLocal := now.In(loc)
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(days - 1))

	byDay := map[string]*costDay{}
	seen := map[string]bool{} // in-window request ids and subagent ids only
	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 && (bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey)) {
			aggregateLineBy(line, start, nowLocal, loc, seen, byDay, bucket)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}

	out := make([]costDay, 0, len(byDay))
	for _, d := range byDay {
		d.finishRates()
		d.finishRetirements()
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day > out[j].Day
		}
		return out[i].Tool < out[j].Tool
	})
	return out, nil
}

// aggregateLine adds one envelope's in-window, not-yet-seen requests (and its
// subagent total, if any) to byDay.
func aggregateLine(line []byte, start, nowLocal time.Time, loc *time.Location, seen map[string]bool, byDay map[string]*costDay) {
	aggregateLineBy(line, start, nowLocal, loc, seen, byDay, dayBucket)
}

func aggregateLineBy(line []byte, start, nowLocal time.Time, loc *time.Location, seen map[string]bool, byDay map[string]*costDay, bucket bucketFunc) {
	var env historyEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	type bkt struct {
		key string
		row costDay
	}
	inWindow := func(ts string) (bkt, bool) {
		t, ok := requestTime(ts, env.CapturedAt)
		if !ok {
			return bkt{}, false
		}
		t = t.In(loc)
		if t.Before(start) || t.After(nowLocal) {
			return bkt{}, false
		}
		k, row := bucket(t, env.Tool)
		return bkt{k, row}, true
	}
	dayFor := func(b bkt) *costDay {
		d := byDay[b.key]
		if d == nil {
			row := b.row
			row.Currency = cost.Currency
			d = &row
			byDay[b.key] = d
		}
		return d
	}

	if c := env.Enrichments.Cost; c != nil {
		for _, req := range c.Requests {
			if req.RequestID == "" || seen[req.RequestID] {
				continue
			}
			key, ok := inWindow(req.Timestamp)
			if !ok {
				continue
			}
			// Mark only once counted, so an unusable copy can't shadow a good one.
			seen[req.RequestID] = true
			d := dayFor(key)
			d.Requests++
			if tokenSum(req.Tokens) == 0 {
				d.MissingUsage++
			}
			d.addTokens(req.Tokens)
			d.addModel(req.Model)
			if req.ModelPriced {
				d.CostTotal += req.USD.Total
				d.pricedTokens += tokenSum(req.Tokens)
			} else {
				d.addUnpriced(req.Model, 1)
			}
			if req.PricedAs != "" {
				d.addFallback(req.Model, req.PricedAs, 1)
			}
		}
	}

	sa := env.Enrichments.Subagent
	if sa == nil || sa.Phase != "stop" || sa.AgentID == "" || sa.Tokens == nil {
		return
	}
	seenKey := "subagent:" + sa.AgentID
	if seen[seenKey] {
		return
	}
	key, ok := inWindow("")
	if !ok {
		return
	}
	seen[seenKey] = true
	d := dayFor(key)
	d.Requests += sa.Requests
	d.addTokens(*sa.Tokens)
	d.addModel(sa.Model)
	usd := 0.0
	if sa.USD != nil {
		usd = sa.USD.Total
	}
	d.CostTotal += usd
	d.SubagentCost += usd
	if sa.PricedAs != "" {
		d.addFallback(sa.FallbackModel, sa.PricedAs, sa.FallbackRequests)
	}
	switch {
	case sa.ModelPriced != nil:
		if *sa.ModelPriced {
			d.pricedTokens += tokenSum(*sa.Tokens)
		} else {
			model := sa.UnpricedModel
			if model == "" {
				model = sa.Model
			}
			d.addUnpriced(model, sa.UnpricedRequests)
		}
	case usd == 0 && tokenSum(*sa.Tokens) > 0:
		// Recorded before the enrichment carried model_priced: tokens at $0
		// mean the model was missing from the rate table.
		d.addUnpriced(sa.Model, sa.Requests)
	default:
		d.pricedTokens += tokenSum(*sa.Tokens)
	}
}

// finishRates fills the derived UsdPerMillionTokens and CacheHitRate; each stays
// nil when its denominator is zero.
func (d *costDay) finishRates() {
	d.UsdPerMillionTokens, d.CacheHitRate = nil, nil
	if d.pricedTokens > 0 {
		v := d.CostTotal / float64(d.pricedTokens) * 1e6
		d.UsdPerMillionTokens = &v
	}
	if in := d.Input + d.CacheRead + d.CacheWrite; in > 0 {
		v := float64(d.CacheRead) / float64(in)
		d.CacheHitRate = &v
	}
}

func fmtUSDPerMillion(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f", *v)
}

func fmtCacheHit(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", *v*100)
}

func (d *costDay) addTokens(t cost.Tokens) {
	d.Input += t.Input
	d.Output += t.Output
	d.CacheRead += t.CacheRead
	d.CacheWrite += t.CacheWrite
	w5, w1 := t.CacheWriteSplit()
	d.CacheWrite5mTokens += w5
	d.CacheWrite1hTokens += w1
}

// addUnpriced records n requests (at least one) on a model missing from the
// rate table.
func (d *costDay) addUnpriced(model string, n int) {
	if n < 1 {
		n = 1
	}
	if model == "" {
		model = "unknown"
	}
	d.Unpriced += n
	if d.UnpricedModels == nil {
		d.UnpricedModels = map[string]int{}
	}
	d.UnpricedModels[model] += n
}

// addFallback records n requests on a model priced at another model's rates.
func (d *costDay) addFallback(model, pricedAs string, n int) {
	d.Fallback += n
	if d.FallbackModels == nil {
		d.FallbackModels = map[string]string{}
	}
	d.FallbackModels[model] = pricedAs
}

// mergeFallbacks sums the per-day borrowed-rate counts and models.
func mergeFallbacks(days []costDay) (n int, models map[string]string) {
	models = map[string]string{}
	for _, d := range days {
		n += d.Fallback
		for m, as := range d.FallbackModels {
			models[m] = as
		}
	}
	return n, models
}

// formatFallbacks renders {"a": "b"} as "a at b rates", sorted.
func formatFallbacks(models map[string]string) string {
	parts := make([]string, 0, len(models))
	for m, as := range models {
		parts = append(parts, fmt.Sprintf("%s at %s rates", m, as))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

func tokenSum(t cost.Tokens) int64 {
	return t.Input + t.Output + t.CacheRead + t.CacheWrite
}

// mergeModelCounts sums per-day unpriced model counts.
func mergeModelCounts(days []costDay) map[string]int {
	out := map[string]int{}
	for _, d := range days {
		for m, n := range d.UnpricedModels {
			out[m] += n
		}
	}
	return out
}

// formatModelCounts renders {"m1": 3, "m2": 1} as "m1 x3, m2 x1", sorted by
// count then name so the output is stable.
func formatModelCounts(m map[string]int) string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if m[names[i]] != m[names[j]] {
			return m[names[i]] > m[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = fmt.Sprintf("%s x%d", name, m[name])
	}
	return strings.Join(parts, ", ")
}

// loadCostHistory aggregates the last n days of priced requests from the
// local event log. A missing log is an empty history, not an error.
func loadCostHistory(n int, bucket bucketFunc) ([]costDay, error) {
	f, err := openCostLog(costWindowStart(n))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read event log: %w", err)
	}
	defer func() { _ = f.Close() }()
	days, err := aggregateCostHistoryBy(f, time.Now(), n, time.Local, bucket)
	if err != nil {
		return nil, fmt.Errorf("read event log: %w", err)
	}
	return days, nil
}

// costHour is one local hour of day (0-23), summed over the whole window.
type costHour struct {
	Hour         int     `json:"hour"`
	CostTotal    float64 `json:"cost_total"`
	SubagentCost float64 `json:"subagent_cost"`
	Requests     int     `json:"requests"`
	Tokens       int64   `json:"tokens"`
	Unpriced     int     `json:"unpriced"`
	Currency     string  `json:"currency"`
	// Retirements lists announced retirements of models used in the hour.
	Retirements []cost.Retirement `json:"retirements"`
}

// hourlyBuckets expands aggregated hour rows into all 24 hours, zero-filled.
func hourlyBuckets(rows []costDay) []costHour {
	out := make([]costHour, 24)
	for h := range out {
		out[h] = costHour{Hour: h, Currency: cost.Currency, Retirements: []cost.Retirement{}}
	}
	for _, r := range rows {
		var h int
		if _, err := fmt.Sscanf(r.Day, "%d", &h); err != nil || h < 0 || h > 23 {
			continue
		}
		out[h].CostTotal = r.CostTotal
		out[h].SubagentCost = r.SubagentCost
		out[h].Requests = r.Requests
		out[h].Tokens = r.Input + r.Output + r.CacheRead + r.CacheWrite
		out[h].Unpriced = r.Unpriced
		out[h].Retirements = r.Retirements
	}
	return out
}

func runCostHistory(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	if costDays < 1 {
		return fmt.Errorf("--days must be at least 1, got %d", costDays)
	}
	if costDays > maxCostDays {
		return fmt.Errorf("--days must be at most %d, got %d", maxCostDays, costDays)
	}
	if costBy != "" && costBy != "tool" && !isPeriodGrouping(costBy) {
		return fmt.Errorf("--by must be \"tool\", \"week\" or \"month\", got %q", costBy)
	}
	if costHourly && costBy != "" {
		return fmt.Errorf("--hourly and --by cannot be combined")
	}

	if costCompare {
		if costAnomalies {
			return fmt.Errorf("--anomalies cannot be combined with --hourly, --by or --compare")
		}
		if costHourly || costBy == "tool" {
			return fmt.Errorf("--compare cannot be combined with --hourly or --by tool")
		}
		return runCostHistoryCompare(out)
	}

	if costAnomalies {
		if costHourly || costBy != "" || costCompare {
			return fmt.Errorf("--anomalies cannot be combined with --hourly, --by or --compare")
		}
		return runCostHistoryAnomalies(cmd)
	}

	bucket := bucketFunc(dayBucket)
	switch {
	case costHourly:
		bucket = hourBucket
	case costBy == "tool":
		bucket = dayToolBucket
	}
	days, err := loadCostHistory(costDays, bucket)
	if err != nil {
		return err
	}

	if costHourly {
		return printHourly(cmd, hourlyBuckets(days))
	}

	byPeriod := isPeriodGrouping(costBy)
	if byPeriod {
		days = rollupCostDays(days, costBy)
	}

	if costJSON {
		if days == nil {
			days = []costDay{}
		}
		var rows any = days
		if byPeriod {
			rows = costPeriods(days)
		}
		data, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}

	// events.jsonl only guarantees the retention window; older records are
	// trimmed once the log passes its size ceiling, so a longer window may be
	// partial. Say so rather than presenting a short total as complete.
	if retention := client.LoadConfig().RetentionDays(); retention > 0 && costDays > retention {
		defer func() {
			_, _ = fmt.Fprintf(out, "Note: local history is kept for at least %d days; days before that may be incomplete.\n", retention)
		}()
	}

	if len(days) == 0 {
		_, _ = fmt.Fprintf(out, "No priced AI requests in the last %d day(s).\n", costDays)
		_, _ = fmt.Fprintln(out, "Cost is recorded by the Claude Code and Cursor hooks; `promptconduit status` shows which are installed.")
		return nil
	}

	byTool := costBy == "tool"
	toolCol := func(d costDay) string {
		if byTool {
			return fmt.Sprintf(" %-12s", d.Tool)
		}
		return ""
	}
	hdrTool := ""
	if byTool {
		hdrTool = fmt.Sprintf(" %-12s", "TOOL")
	}
	if byPeriod {
		printPeriodRows(out, days, costBy)
	} else {
		_, _ = fmt.Fprintf(out, "%-12s%s %12s %10s %12s %12s %14s %12s %10s\n", "DAY", hdrTool, "COST (USD)", "REQUESTS", "INPUT", "OUTPUT", "CACHE READ", "USD/1M tok", "Cache hit")
	}
	var total, subagent float64
	unpriced, requests, missing := 0, 0, 0
	for _, d := range days {
		if !byPeriod {
			_, _ = fmt.Fprintf(out, "%-12s%s %12.4f %10d %12d %12d %14d %12s %10s\n", d.Day, toolCol(d), d.CostTotal, d.Requests, d.Input, d.Output, d.CacheRead, fmtUSDPerMillion(d.UsdPerMillionTokens), fmtCacheHit(d.CacheHitRate))
		}
		total += d.CostTotal
		subagent += d.SubagentCost
		unpriced += d.Unpriced
		requests += d.Requests
		missing += d.MissingUsage
	}
	_, _ = fmt.Fprintf(out, "%-12s %12.4f\n", "TOTAL", total)
	if subagent > 0 {
		_, _ = fmt.Fprintf(out, "Includes $%.4f of subagent spend.\n", subagent)
	}
	if unpriced > 0 {
		_, _ = fmt.Fprintf(out, "%d request(s) used a model not in the rate table (%s): tokens are counted, cost is not.\n",
			unpriced, formatModelCounts(mergeModelCounts(days)))
		printRouterNote(out, modelNames(mergeModelCounts(days))...)
	}
	if n, models := mergeFallbacks(days); n > 0 {
		_, _ = fmt.Fprintf(out, "%d request(s) used a model with no rates of its own, so their cost is a guess (%s).\n", n, formatFallbacks(models))
	}
	printMissingUsageNote(out, missing, requests)
	printRetirementWarnings(out, dayRetirements(days)...)
	maybeTeamNudge(out)
	return nil
}

// printMissingUsageNote says how many requests had no token usage. It prints
// nothing when there are none.
func printMissingUsageNote(out io.Writer, missing, requests int) {
	if missing <= 0 {
		return
	}
	share := 0.0
	if requests > 0 {
		share = float64(missing) / float64(requests) * 100
	}
	_, _ = fmt.Fprintf(out, "%d request(s) (%.1f%%) had no usage data; total is a lower bound.\n", missing, share)
}

// printHourly renders the 24 local-hour buckets as JSON or a table.
func printHourly(cmd *cobra.Command, hours []costHour) error {
	out := cmd.OutOrStdout()
	if costJSON {
		data, err := json.Marshal(hours)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	_, _ = fmt.Fprintf(out, "%-6s %12s %10s %14s\n", "HOUR", "COST (USD)", "REQUESTS", "TOKENS")
	var total float64
	for _, h := range hours {
		_, _ = fmt.Fprintf(out, "%02d:00  %12.4f %10d %14d\n", h.Hour, h.CostTotal, h.Requests, h.Tokens)
		total += h.CostTotal
	}
	_, _ = fmt.Fprintf(out, "%-6s %12.4f\n", "TOTAL", total)
	lists := make([][]cost.Retirement, len(hours))
	for i, h := range hours {
		lists[i] = h.Retirements
	}
	printRetirementWarnings(out, lists...)
	return nil
}
