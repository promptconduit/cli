package cmd

// `cost plan boost`: a temporary usage-limit boost (a multiplier between two
// dates), saved in plan.json. It is never applied on its own, because who gets
// a promotion and how big it is varies. Saved and calibrated limits are always
// the baseline; the boost is applied when a forecast is made.

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/spf13/cobra"
)

const (
	boostDateLayout = "2006-01-02"
	maxBoost        = 100
	// The announced promotion: while it runs and no boost is saved, the
	// forecasts say how to set one.
	announcedBoostFrom = "2026-12-21"
	announcedBoostTo   = "2027-01-03"
	boostHintText      = "A temporary usage-limit boost was announced for " + announcedBoostFrom + " to " + announcedBoostTo +
		". If your plan has it: promptconduit cost plan boost 2 --from " + announcedBoostFrom + " --to " + announcedBoostTo
)

// planBoost multiplies the plan's limits from From through To (local dates,
// both included).
type planBoost struct {
	Multiplier float64 `json:"multiplier"`
	From       string  `json:"from"`
	To         string  `json:"to"`
}

func newBoost(multiplier float64, from, to string) (*planBoost, error) {
	if math.IsNaN(multiplier) || multiplier <= 1 || multiplier > maxBoost {
		return nil, fmt.Errorf("the boost multiplier must be above 1 and at most %d (got %v)", maxBoost, multiplier)
	}
	for _, d := range []string{from, to} {
		if _, err := time.Parse(boostDateLayout, d); err != nil {
			return nil, fmt.Errorf("a boost needs --from and --to dates as YYYY-MM-DD (got %q)", d)
		}
	}
	if to < from {
		return nil, fmt.Errorf("--to %s is before --from %s", to, from)
	}
	return &planBoost{Multiplier: multiplier, From: from, To: to}, nil
}

// factor is what the limits are multiplied by at t: 1 with no boost or
// outside its dates. t's location decides the date.
func (b *planBoost) factor(t time.Time) float64 {
	if b == nil || b.Multiplier <= 1 {
		return 1
	}
	if d := t.Format(boostDateLayout); d < b.From || d > b.To {
		return 1
	}
	return b.Multiplier
}

// windowFactor is the factor for a block or week: the window running now goes
// by today's date, a past one by the date it started.
func (b *planBoost) windowFactor(start, end, now time.Time) float64 {
	if !now.Before(start) && now.Before(end) {
		return b.factor(now)
	}
	return b.factor(start.In(now.Location()))
}

func (b *planBoost) label() string {
	return fmt.Sprintf("%sx limit boost, %s to %s", strconv.FormatFloat(b.Multiplier, 'g', -1, 64), b.From, b.To)
}

// boostHint is the one-line note shown during the announced promotion when no
// boost is saved, for forecasts of Claude Code usage.
func boostHint(b *planBoost, now time.Time, tool string) string {
	d := now.Format(boostDateLayout)
	if b != nil || d < announcedBoostFrom || d > announcedBoostTo || (tool != defaultBlocksTool && tool != "all") {
		return ""
	}
	return boostHintText
}

var (
	boostFrom  string
	boostTo    string
	boostClear bool
)

var costPlanBoostCmd = &cobra.Command{
	Use:   "boost <multiplier>",
	Short: "Set or remove a temporary usage-limit boost",
	Long: `Tell the forecasts about a temporary usage-limit promotion.

The boost multiplies your plan's limits from --from through --to (local dates,
both included) in 'cost blocks', 'cost pace', 'cost plan-fit', the statusline
and the cost_blocks MCP tool. A window running now is boosted when today is
inside the dates; a past window when it started inside them. Saved limits stay
the baseline: 'cost plan --calibrate' during a boost divides the boost out.

Nothing is boosted unless you set it, because eligibility and size vary.
--clear removes the boost ('cost plan --clear' removes it with the plan).
With no argument it prints the saved boost. Local only.`,
	Example: `  promptconduit cost plan boost 2 --from 2026-12-21 --to 2027-01-03
  promptconduit cost plan boost
  promptconduit cost plan boost --clear`,
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE:         runCostPlanBoost,
}

func init() {
	costPlanBoostCmd.Flags().StringVar(&boostFrom, "from", "", "first day of the boost, YYYY-MM-DD (local)")
	costPlanBoostCmd.Flags().StringVar(&boostTo, "to", "", "last day of the boost, YYYY-MM-DD (local)")
	costPlanBoostCmd.Flags().BoolVar(&boostClear, "clear", false, "remove the saved boost")
	costPlanBoostCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON")
	costPlanCmd.AddCommand(costPlanBoostCmd)
}

func runCostPlanBoost(cmd *cobra.Command, args []string) error {
	path := planPath()
	out := cmd.OutOrStdout()
	c := readPlanConfig(path)
	dated := cmd.Flags().Changed("from") || cmd.Flags().Changed("to")
	switch {
	case boostClear:
		if len(args) > 0 || dated {
			return fmt.Errorf("--clear takes no multiplier or dates")
		}
		c.Boost = nil
	case len(args) == 1:
		m, err := strconv.ParseFloat(args[0], 64)
		if err != nil {
			return fmt.Errorf("the boost multiplier must be a number, e.g. 2 (got %q)", args[0])
		}
		if c.Boost, err = newBoost(m, boostFrom, boostTo); err != nil {
			return err
		}
	case dated:
		return fmt.Errorf("--from and --to go with a multiplier, e.g. boost 2")
	}
	if boostClear || len(args) == 1 {
		if err := writePlanConfig(path, c); err != nil {
			return err
		}
	}
	if costJSON {
		return printMemoryJSON(out, map[string]interface{}{"boost": c.Boost, "path": path})
	}
	switch {
	case boostClear:
		_, _ = fmt.Fprintln(out, "Removed the limit boost.")
	case c.Boost == nil:
		_, _ = fmt.Fprintln(out, "No limit boost saved.")
	default:
		_, _ = fmt.Fprintf(out, "Boost: %s\n", c.Boost.label())
	}
	return nil
}
