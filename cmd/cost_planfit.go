package cmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// `cost plan-fit` replays the last N weeks of the local event log against each
// plan preset's estimated limits, to show which plan the usage would have fit.
// Limits are estimates (see planPresets), and everything is computed locally.

const (
	planFitDefaultWeeks = 8
	planFitMaxWeeks     = 52
	planFitNote         = "Limits are estimates in API-equivalent USD: vendors don't publish exact caps. Tune them with `promptconduit cost plan`."
)

// planFitRow is one preset's fit over the period.
type planFitRow struct {
	Preset      string  `json:"preset"`
	Label       string  `json:"label"`
	BlockUSD    float64 `json:"block_limit_usd"`
	WeekUSD     float64 `json:"week_limit_usd"`
	WeeksUnder  int     `json:"weeks_under"`
	WeeksTotal  int     `json:"weeks_total"`
	WeeksPct    float64 `json:"weeks_under_pct"`
	BlocksUnder int     `json:"blocks_under"`
	BlocksTotal int     `json:"blocks_total"`
	BlocksPct   float64 `json:"blocks_under_pct"`
	PeakWeekUSD float64 `json:"peak_week_usd"`
	MonthlyUSD  float64 `json:"monthly_usd"`
}

// planFitReport is what `cost plan-fit --json` prints.
type planFitReport struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Tool        string       `json:"tool"`
	Weeks       int          `json:"weeks"`
	NoData      bool         `json:"no_data"`
	MonthlyUSD  float64      `json:"monthly_usd"`
	PeakWeekUSD float64      `json:"peak_week_usd"`
	Plans       []planFitRow `json:"plans"`
	Estimate    bool         `json:"limits_are_estimates"`
	Currency    string       `json:"currency"`
	Note        string       `json:"note"`
	// Boost is set when some weeks or blocks were scored against boosted
	// limits; each plan's limits stay the baseline.
	Boost         *planBoost `json:"boost,omitempty"`
	BoostedWeeks  int        `json:"boosted_weeks,omitempty"`
	BoostedBlocks int        `json:"boosted_blocks,omitempty"`
	BoostHint     string     `json:"boost_hint,omitempty"`
}

// planFitCompute scores minute buckets against each limit set. Weeks are the
// weeks weekly windows ending with the current one (the current week is
// partial). Blocks are the 5-hour blocks that had any usage.
func planFitCompute(ms []usageMinute, now time.Time, tool string, weeks int, cfg planConfig, custom *planLimits) (planFitReport, error) {
	wd, h, m, err := parseWeekReset(cfg.WeekReset)
	if err != nil {
		return planFitReport{}, err
	}
	rep := planFitReport{
		GeneratedAt: now.Truncate(time.Second),
		Tool:        tool,
		Weeks:       weeks,
		Plans:       []planFitRow{},
		Estimate:    true,
		Currency:    cost.Currency,
		Note:        planFitNote,
	}
	loc := now.Location()
	first := weekStart(now, wd, h, m).AddDate(0, 0, -7*(weeks-1))

	var mine []usageMinute
	for _, x := range ms {
		if x.Minute >= first.Unix() && x.Minute <= now.Unix() && (tool == "all" || x.Tool == tool) {
			mine = append(mine, x)
		}
	}
	if len(mine) == 0 {
		rep.NoData = true
		return rep, nil
	}

	weekUSD := make([]float64, weeks)
	var total float64
	for _, x := range mine {
		t := time.Unix(x.Minute, 0).In(loc)
		for i := weeks - 1; i >= 0; i-- {
			if !t.Before(first.AddDate(0, 0, 7*i)) {
				weekUSD[i] += x.USD
				break
			}
		}
		total += x.USD
	}
	for _, v := range weekUSD {
		if v > rep.PeakWeekUSD {
			rep.PeakWeekUSD = v
		}
	}
	blocks := buildBlocks(mine, loc)
	rep.MonthlyUSD = round4(total / float64(weeks) * 30.0 / 7.0)
	rep.PeakWeekUSD = round4(rep.PeakWeekUSD)

	weekBoost := make([]float64, weeks)
	for i := range weekBoost {
		start := first.AddDate(0, 0, 7*i)
		weekBoost[i] = cfg.Boost.windowFactor(start, start.AddDate(0, 0, 7), now)
		if weekBoost[i] != 1 {
			rep.BoostedWeeks++
		}
	}
	blockBoost := make([]float64, len(blocks))
	for i, b := range blocks {
		blockBoost[i] = cfg.Boost.windowFactor(b.Start, b.End, now)
		if blockBoost[i] != 1 {
			rep.BoostedBlocks++
		}
	}
	if rep.BoostedWeeks > 0 || rep.BoostedBlocks > 0 {
		rep.Boost = cfg.Boost
	}
	rep.BoostHint = boostHint(cfg.Boost, now, tool)

	score := func(name, label string, lim planLimits) planFitRow {
		r := planFitRow{Preset: name, Label: label, BlockUSD: lim.BlockUSD, WeekUSD: lim.WeekUSD,
			WeeksTotal: weeks, BlocksTotal: len(blocks), PeakWeekUSD: rep.PeakWeekUSD, MonthlyUSD: rep.MonthlyUSD}
		for i, v := range weekUSD {
			if lim.WeekUSD <= 0 || v <= lim.WeekUSD*weekBoost[i] {
				r.WeeksUnder++
			}
		}
		for i, b := range blocks {
			if lim.BlockUSD <= 0 || b.USD <= lim.BlockUSD*blockBoost[i] {
				r.BlocksUnder++
			}
		}
		r.WeeksPct = pct1(r.WeeksUnder, r.WeeksTotal)
		r.BlocksPct = pct1(r.BlocksUnder, r.BlocksTotal)
		return r
	}
	for _, p := range planPresets {
		rep.Plans = append(rep.Plans, score(p.Name, p.Label, planLimits{BlockUSD: p.BlockUSD, WeekUSD: p.WeekUSD}))
	}
	if custom != nil && (custom.BlockUSD > 0 || custom.WeekUSD > 0) {
		rep.Plans = append(rep.Plans, score("custom", "Custom", *custom))
	}
	return rep, nil
}

func pct1(n, total int) float64 {
	if total == 0 {
		return 100
	}
	return float64(int(float64(n)/float64(total)*1000+0.5)) / 10
}

// scanUsageSince reads the event log back to cutoff (no cache: the blocks cache
// only keeps a week) and returns per-minute usage since cutoff, sorted by time.
func scanUsageSince(logPath string, cutoff, now time.Time) ([]usageMinute, error) {
	f, err := eventlog.Open(logPath, cutoff)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	byKey := map[string]*usageMinute{}
	seen := map[string]bool{}
	bucket := func(t time.Time, tool string) (string, costDay) {
		if tool == "" {
			tool = "unknown"
		}
		unix := t.Truncate(time.Minute).Unix()
		return minuteKey(unix, tool), costDay{Day: strconv.FormatInt(unix, 10), Tool: tool}
	}
	r := bufio.NewReaderSize(f, 256<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' &&
			(bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey)) {
			rows := map[string]*costDay{}
			aggregateLineBy(line, cutoff, now, time.UTC, seen, rows, bucket)
			for k, d := range rows {
				unix, _ := strconv.ParseInt(d.Day, 10, 64)
				m := byKey[k]
				if m == nil {
					m = &usageMinute{Minute: unix, Tool: d.Tool}
					byKey[k] = m
				}
				m.USD += d.CostTotal
				m.Tokens += d.Input + d.Output + d.CacheRead + d.CacheWrite
				m.Requests += d.Requests
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return nil, err
			}
			break
		}
	}
	out := make([]usageMinute, 0, len(byKey))
	for _, m := range byKey {
		out = append(out, *m)
	}
	return pruneMinutes(out, cutoff), nil
}

var (
	planFitWeeks int
	planFitTool  string
	planFitBlock float64
	planFitWeek  float64
)

var costPlanFitCmd = &cobra.Command{
	Use:   "plan-fit",
	Short: "Which plan tier your recent usage would have fit, from the local event log",
	Long: `Compare your recent spend against each plan tier's estimated limits.

For the last --weeks weeks (default 8), this prices your requests at API rates
(API-equivalent USD), groups them into 5-hour blocks and weeks, and for each
preset (pro, max5, max20, and custom when you set --block-usd/--week-usd or
save a custom plan) shows how many weeks and blocks would have stayed under
its estimated limit, your peak week, and the monthly API-equivalent total.

Vendors don't publish exact caps, so the limits are estimates. Weeks start at
your saved week reset (default mon 00:00, local time) and the current week is
partial. Only Claude Code requests count by default (--tool all counts every
tool). Local only: no network.`,
	Example: `  promptconduit cost plan-fit
  promptconduit cost plan-fit --weeks 4 --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostPlanFit,
}

func init() {
	costPlanFitCmd.Flags().IntVar(&planFitWeeks, "weeks", planFitDefaultWeeks, "how many weeks to look back (1-52)")
	costPlanFitCmd.Flags().StringVar(&planFitTool, "tool", defaultBlocksTool, "capture tool to count, or \"all\"")
	costPlanFitCmd.Flags().Float64Var(&planFitBlock, "block-usd", 0, "custom 5-hour limit in API-equivalent USD")
	costPlanFitCmd.Flags().Float64Var(&planFitWeek, "week-usd", 0, "custom weekly limit in API-equivalent USD")
	costPlanFitCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a table")
	costCmd.AddCommand(costPlanFitCmd)
}

func runCostPlanFit(cmd *cobra.Command, args []string) error {
	if planFitWeeks < 1 || planFitWeeks > planFitMaxWeeks {
		return fmt.Errorf("--weeks must be between 1 and %d", planFitMaxWeeks)
	}
	if planFitBlock < 0 || planFitWeek < 0 {
		return fmt.Errorf("limits can't be negative")
	}
	cfg := readPlanConfig(planPath())
	var custom *planLimits
	if planFitBlock > 0 || planFitWeek > 0 {
		custom = &planLimits{Plan: "custom", BlockUSD: planFitBlock, WeekUSD: planFitWeek}
	} else if cfg.Plan == "custom" {
		l := cfg.limits()
		custom = &l
	}
	now := time.Now()
	wd, h, m, err := parseWeekReset(cfg.WeekReset)
	if err != nil {
		return err
	}
	cutoff := weekStart(now, wd, h, m).AddDate(0, 0, -7*(planFitWeeks-1))
	ms, err := scanUsageSince(eventlog.EventsJSONLPath(), cutoff, now)
	if err == nil {
		ms, err = withPiUsage(ms, planFitTool, cutoff, now)
	}
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	rep, err := planFitCompute(ms, now, planFitTool, planFitWeeks, cfg, custom)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if costJSON {
		return printMemoryJSON(out, rep)
	}
	renderPlanFitHuman(out, rep)
	return nil
}

func renderPlanFitHuman(out io.Writer, r planFitReport) {
	if r.NoData {
		_, _ = fmt.Fprintf(out, "No %s usage in the local event log for the last %d weeks yet. Once your AI tool has run with PromptConduit hooks installed, run this again.\n", r.Tool, r.Weeks)
		return
	}
	_, _ = fmt.Fprintf(out, "Plan fit, last %d weeks (%s; limits are estimates)\n\n", r.Weeks, r.Tool)
	_, _ = fmt.Fprintf(out, "%-16s %12s %12s %14s %14s\n", "PLAN", "WEEK LIMIT", "WEEKS UNDER", "BLOCKS UNDER", "PEAK WEEK")
	for _, p := range r.Plans {
		_, _ = fmt.Fprintf(out, "%-16s %12s %12s %14s %14s\n", p.Label, limitStr(p.WeekUSD),
			fmt.Sprintf("%.0f%% (%d/%d)", p.WeeksPct, p.WeeksUnder, p.WeeksTotal),
			fmt.Sprintf("%.0f%% (%d/%d)", p.BlocksPct, p.BlocksUnder, p.BlocksTotal),
			fmtUSD(p.PeakWeekUSD))
	}
	_, _ = fmt.Fprintf(out, "\nMonthly API-equivalent total: %s (average over %d weeks, scaled to 30 days)\n", fmtUSD(r.MonthlyUSD), r.Weeks)
	_, _ = fmt.Fprintln(out, "Limits are estimates in API-equivalent USD; vendors don't publish exact caps. Tune them with promptconduit cost plan.")
	if r.Boost != nil {
		_, _ = fmt.Fprintf(out, "Boosted: %s. %d weeks and %d blocks were scored against the boosted limits (the table shows baseline limits).\n", r.Boost.label(), r.BoostedWeeks, r.BoostedBlocks)
	}
	if r.BoostHint != "" {
		_, _ = fmt.Fprintln(out, r.BoostHint)
	}
}
