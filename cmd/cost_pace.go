package cmd

import (
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// `cost pace` turns the saved weekly limit into a daily budget. Everything is
// computed locally from plan.json and the event log; there are no network calls.

const (
	paceOnPace   = "on_pace"
	paceAhead    = "ahead"
	paceBehind   = "behind"
	paceTolerant = 0.10 // today within ±10% of the budget counts as on pace
	paceNote     = "Limits are estimates in API-equivalent USD: vendors don't publish exact caps. Set yours with `promptconduit cost plan`."
)

// paceReport is what `cost pace --json` prints.
type paceReport struct {
	GeneratedAt    time.Time `json:"generated_at"`
	Tool           string    `json:"tool"`
	HasPlan        bool      `json:"has_plan"`
	Plan           string    `json:"plan,omitempty"`
	WeekLimitUSD   float64   `json:"week_limit_usd"`
	WeekStart      time.Time `json:"week_start"`
	WeekResetsAt   time.Time `json:"week_resets_at"`
	WeekUsedUSD    float64   `json:"week_used_usd"`
	RemainingUSD   float64   `json:"remaining_usd"`
	DaysLeft       float64   `json:"days_left"`
	DailyBudgetUSD float64   `json:"daily_budget_usd"`
	// WorkDays and WorkDaysLeft are set only when working days are
	// configured; the daily budget is then divided by max(WorkDaysLeft, 1).
	WorkDays     []string `json:"work_days,omitempty"`
	WorkDaysLeft *int     `json:"work_days_left,omitempty"`
	TodayUSD     float64  `json:"today_usd"`
	// Status is "ahead" (today is under budget), "on_pace" (within 10%) or
	// "behind" (over budget).
	Status   string `json:"status"`
	Estimate bool   `json:"limits_are_estimates"`
	Currency string `json:"currency"`
	Note     string `json:"note"`
	// Boost is set when WeekLimitUSD includes a limit boost.
	Boost     *planBoost `json:"boost,omitempty"`
	BoostHint string     `json:"boost_hint,omitempty"`
}

// paceCompute derives the pace from minute buckets. With no weekly limit it
// returns HasPlan=false.
func paceCompute(ms []usageMinute, now time.Time, tool string, cfg planConfig) (paceReport, error) {
	wd, h, m, err := parseWeekReset(cfg.WeekReset)
	if err != nil {
		return paceReport{}, err
	}
	var workDays []time.Weekday
	if cfg.WorkDays != "" {
		if workDays, err = parseWorkDays(cfg.WorkDays); err != nil {
			return paceReport{}, err
		}
	}
	lim := cfg.limits()
	ws := weekStart(now, wd, h, m)
	rep := paceReport{
		GeneratedAt:  now.Truncate(time.Second),
		Tool:         tool,
		Plan:         lim.Plan,
		WeekLimitUSD: lim.WeekUSD,
		WeekStart:    ws,
		WeekResetsAt: ws.Add(weekLength),
		Estimate:     true,
		Currency:     cost.Currency,
		Note:         paceNote,
	}
	if v := formatWorkDays(workDays); v != "" {
		rep.WorkDays = strings.Split(v, ",")
	}
	if lim.WeekUSD <= 0 {
		return rep, nil
	}
	rep.HasPlan = true
	rep.BoostHint = boostHint(cfg.Boost, now, tool)
	if f := cfg.Boost.factor(now); f != 1 {
		lim.WeekUSD *= f
		rep.WeekLimitUSD, rep.Boost = lim.WeekUSD, cfg.Boost
	}

	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if midnight.Before(ws) {
		midnight = ws // the week reset earlier today
	}
	for _, x := range ms {
		if tool != "all" && x.Tool != tool {
			continue
		}
		if x.Minute < ws.Unix() || x.Minute > now.Unix() {
			continue
		}
		rep.WeekUsedUSD += x.USD
		if x.Minute >= midnight.Unix() {
			rep.TodayUSD += x.USD
		}
	}
	rep.RemainingUSD = math.Max(0, lim.WeekUSD-rep.WeekUsedUSD)
	rep.DaysLeft = math.Max(0, rep.WeekResetsAt.Sub(now).Hours()/24)
	// Today's budget comes from what was left when today began: taking today's
	// spend out of it first would count that spend twice in the status.
	left := math.Max(0, lim.WeekUSD-(rep.WeekUsedUSD-rep.TodayUSD))
	rep.DailyBudgetUSD = left / math.Max(rep.WeekResetsAt.Sub(midnight).Hours()/24, 1)
	if rep.WorkDays != nil {
		n := workDaysLeft(now, rep.WeekResetsAt, workDays)
		rep.WorkDaysLeft = &n
		rep.DailyBudgetUSD = left / float64(max(n, 1))
	}

	switch {
	case rep.TodayUSD > rep.DailyBudgetUSD*(1+paceTolerant):
		rep.Status = paceBehind
	case rep.TodayUSD < rep.DailyBudgetUSD*(1-paceTolerant):
		rep.Status = paceAhead
	default:
		rep.Status = paceOnPace
	}
	rep.WeekUsedUSD, rep.RemainingUSD = round4(rep.WeekUsedUSD), round4(rep.RemainingUSD)
	rep.DailyBudgetUSD, rep.TodayUSD = round4(rep.DailyBudgetUSD), round4(rep.TodayUSD)
	rep.DaysLeft = math.Round(rep.DaysLeft*100) / 100
	return rep, nil
}

// weekdayNames are the names --work-days takes, Monday first.
var weekdayNames = []struct {
	day         time.Weekday
	short, long string
}{
	{time.Monday, "mon", "monday"},
	{time.Tuesday, "tue", "tuesday"},
	{time.Wednesday, "wed", "wednesday"},
	{time.Thursday, "thu", "thursday"},
	{time.Friday, "fri", "friday"},
	{time.Saturday, "sat", "saturday"},
	{time.Sunday, "sun", "sunday"},
}

// parseWorkDays parses "mon,tue,fri" (short or full names).
func parseWorkDays(s string) ([]time.Weekday, error) {
	var days []time.Weekday
next:
	for _, f := range strings.Split(s, ",") {
		f = strings.ToLower(strings.TrimSpace(f))
		for _, n := range weekdayNames {
			if f == n.short || f == n.long {
				days = append(days, n.day)
				continue next
			}
		}
		return nil, fmt.Errorf("work days %q: unknown day %q (use mon,tue,wed,thu,fri,sat,sun)", s, f)
	}
	return days, nil
}

// formatWorkDays is the saved form: short names, Monday first, no repeats.
// All seven days (the default) and none both give "".
func formatWorkDays(days []time.Weekday) string {
	var out []string
	for _, n := range weekdayNames {
		if slices.Contains(days, n.day) {
			out = append(out, n.short)
		}
	}
	if len(out) == len(weekdayNames) {
		return ""
	}
	return strings.Join(out, ",")
}

// workDaysLeft counts the working calendar days from today up to the reset,
// including today and a reset day whose reset is after midnight.
func workDaysLeft(now, reset time.Time, days []time.Weekday) int {
	n := 0
	for d := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()); d.Before(reset); d = d.AddDate(0, 0, 1) {
		if slices.Contains(days, d.Weekday()) {
			n++
		}
	}
	return n
}

var paceTool string

var costPaceCmd = &cobra.Command{
	Use:   "pace",
	Short: "Daily budget for what's left of your weekly plan limit",
	Long: `Turn your saved weekly plan limit into a daily budget.

Reads the plan saved with 'promptconduit cost plan' (weekly limit and reset
time) and the local event log, then prints the API-equivalent USD used this
week, USD remaining, days left until the reset, a recommended daily budget
(what was left when today began, divided by the days from then to the reset,
with at least one day), and today's spend against it. With working days saved
('cost plan --work-days'), it is divided by the working days left before the
reset (today included, at least one) instead. Status is "ahead" when today is under budget, "on_pace" within 10%
of it, and "behind" when over.

Limits are estimates. Only Claude Code requests count by default (--tool all
counts every tool). Local only: no network.`,
	Example: `  promptconduit cost pace
  promptconduit cost pace --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostPace,
}

func init() {
	costPaceCmd.Flags().StringVar(&paceTool, "tool", defaultBlocksTool, "capture tool to count, or \"all\"")
	costPaceCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a summary")
	costCmd.AddCommand(costPaceCmd)
}

func runCostPace(cmd *cobra.Command, args []string) error {
	cfg := readPlanConfig(planPath())
	now := time.Now()
	var ms []usageMinute
	if cfg.limits().WeekUSD > 0 {
		var err error
		ms, err = usageSince(eventlog.EventsJSONLPath(), filepath.Join(eventlog.Dir(), blocksCacheFile), now)
		if err == nil {
			ms, err = withPiUsage(ms, paceTool, now.Add(-blocksKeepDays*24*time.Hour), now)
		}
		if err != nil {
			return fmt.Errorf("read event log: %w", err)
		}
	}
	rep, err := paceCompute(ms, now, paceTool, cfg)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if costJSON {
		return printMemoryJSON(out, rep)
	}
	renderPaceHuman(out, rep)
	return nil
}

func renderPaceHuman(out io.Writer, r paceReport) {
	if !r.HasPlan {
		_, _ = fmt.Fprintln(out, "No weekly plan limit saved yet. Run `promptconduit cost plan max5` (or pro, max20, or custom --week-usd N) to set one, then run this again.")
		return
	}
	_, _ = fmt.Fprintf(out, "Weekly pace (%s; limits are estimates)\n\n", r.Tool)
	_, _ = fmt.Fprintf(out, "  used this week  %s of %s\n", fmtUSD(r.WeekUsedUSD), fmtUSD(r.WeekLimitUSD))
	_, _ = fmt.Fprintf(out, "  remaining       %s\n", fmtUSD(r.RemainingUSD))
	_, _ = fmt.Fprintf(out, "  days left       %.1f (resets %s)\n", r.DaysLeft, r.WeekResetsAt.Format("Mon Jan 2 15:04"))
	if r.WorkDaysLeft != nil {
		_, _ = fmt.Fprintf(out, "  work days       %s (%d left)\n", strings.Join(r.WorkDays, ","), *r.WorkDaysLeft)
	}
	_, _ = fmt.Fprintf(out, "  daily budget    %s\n", fmtUSD(r.DailyBudgetUSD))
	_, _ = fmt.Fprintf(out, "  today           %s (%s)\n", fmtUSD(r.TodayUSD), paceLabel(r.Status))
	if r.Boost != nil {
		_, _ = fmt.Fprintf(out, "\nBoosted: %s. The weekly limit above includes it.\n", r.Boost.label())
	}
	if r.BoostHint != "" {
		_, _ = fmt.Fprintf(out, "\n%s\n", r.BoostHint)
	}
}

func paceLabel(s string) string {
	switch s {
	case paceAhead:
		return "ahead: under budget"
	case paceBehind:
		return "behind: over budget"
	}
	return "on pace"
}
