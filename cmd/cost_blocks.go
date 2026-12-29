package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// Plan-limit forecast. Subscription plans (Claude Pro, Max 5x, Max 20x) cap
// usage per 5-hour window and per week, not in dollars. Vendors don't publish
// the caps, so limits here are estimates in API-equivalent USD (what the same
// requests would cost on the API, as priced by the local rate table), and
// every one of them can be set by the user.
//
// Usage comes from the local event log through an incremental cache
// (blocks-cache.json): per-minute, per-tool totals for the last
// blocksKeepDays, plus how far into the log has been read. The statusline,
// the MCP tool and the extension all read through it, so only new bytes are
// ever scanned.

const (
	planFile        = "plan.json"
	blocksCacheFile = "blocks-cache.json"
	blockLength     = 5 * time.Hour
	weekLength      = 7 * 24 * time.Hour
	// blocksKeepDays is how many days of minute buckets the cache keeps: a
	// whole week plus a day of slack for the week's reset hour.
	blocksKeepDays = 8
	// minBurnWindow keeps a block or week that just started from projecting
	// an absurd burn rate off one request.
	minBurnWindow = 10 * time.Minute
	// defaultBlocksTool is the tool whose subscription the forecast tracks.
	defaultBlocksTool = "claude-code"
)

// planPreset is a built-in plan's estimated limits, in API-equivalent USD.
type planPreset struct {
	Name     string
	Label    string
	BlockUSD float64
	WeekUSD  float64
}

// planPresets are estimates, not vendor numbers: the 5-hour figures follow
// the community-measured values other monitors use, and the weekly figures
// are ten full blocks. Override either with --block-usd / --week-usd.
var planPresets = []planPreset{
	{Name: "pro", Label: "Claude Pro", BlockUSD: 18, WeekUSD: 180},
	{Name: "max5", Label: "Claude Max 5x", BlockUSD: 35, WeekUSD: 350},
	{Name: "max20", Label: "Claude Max 20x", BlockUSD: 140, WeekUSD: 1400},
}

func findPreset(name string) (planPreset, bool) {
	for _, p := range planPresets {
		if p.Name == name {
			return p, true
		}
	}
	return planPreset{}, false
}

func presetNames() string {
	names := make([]string, 0, len(planPresets)+1)
	for _, p := range planPresets {
		names = append(names, p.Name)
	}
	return strings.Join(append(names, "custom"), ", ")
}

// planConfig is plan.json in the config dir. A preset plan takes its limits
// from planPresets unless BlockUSD/WeekUSD override them; "custom" uses only
// the overrides. WeekReset is when the weekly window starts ("mon 00:00",
// local time).
type planConfig struct {
	Plan      string  `json:"plan,omitempty"`
	BlockUSD  float64 `json:"block_usd,omitempty"`
	WeekUSD   float64 `json:"week_usd,omitempty"`
	WeekReset string  `json:"week_reset,omitempty"`
	// WorkDays is the days `cost pace` spreads the weekly budget over
	// ("mon,tue,wed,thu,fri"); empty means all seven.
	WorkDays string `json:"work_days,omitempty"`
	// Boost is a temporary limit boost ('cost plan boost'), applied when
	// forecasting. BlockUSD and WeekUSD are always the baseline.
	Boost *planBoost `json:"boost,omitempty"`
	// CalibratePrev is the plan as it was before the last --calibrate, for
	// --calibrate-undo.
	CalibratePrev *planBackup `json:"calibrate_prev,omitempty"`
}

// planBackup is the part of planConfig a calibration changes.
type planBackup struct {
	Plan     string  `json:"plan,omitempty"`
	BlockUSD float64 `json:"block_usd,omitempty"`
	WeekUSD  float64 `json:"week_usd,omitempty"`
	// RecordAt is the time of the history record that calibration added, so
	// undo removes that one.
	RecordAt string `json:"record_at,omitempty"`
}

// planLimits are the resolved limits (0 = none).
type planLimits struct {
	Plan     string  `json:"plan,omitempty"`
	Label    string  `json:"label,omitempty"`
	BlockUSD float64 `json:"block_usd,omitempty"`
	WeekUSD  float64 `json:"week_usd,omitempty"`
}

func (c planConfig) limits() planLimits {
	l := planLimits{Plan: c.Plan}
	if p, ok := findPreset(c.Plan); ok {
		l.Label, l.BlockUSD, l.WeekUSD = p.Label, p.BlockUSD, p.WeekUSD
	} else if c.Plan == "custom" {
		l.Label = "Custom"
	}
	if c.BlockUSD > 0 {
		l.BlockUSD = c.BlockUSD
	}
	if c.WeekUSD > 0 {
		l.WeekUSD = c.WeekUSD
	}
	return l
}

func planPath() string { return filepath.Join(client.ConfigDir(), planFile) }

func readPlanConfig(path string) planConfig {
	var c planConfig
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c
}

func writePlanConfig(path string, c planConfig) error {
	if c == (planConfig{}) {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'))
}

func validatePlanName(name string) error {
	if name == "" || name == "custom" {
		return nil
	}
	if _, ok := findPreset(name); ok {
		return nil
	}
	return fmt.Errorf("unknown plan %q (one of: %s)", name, presetNames())
}

// parseWeekReset parses "mon 09:00" (weekday, then optional HH:MM).
func parseWeekReset(s string) (time.Weekday, int, int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return time.Monday, 0, 0, nil
	}
	fields := strings.Fields(s)
	days := map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday,
		"wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}
	if len(fields) == 0 || len(fields) > 2 || len(fields[0]) < 3 {
		return 0, 0, 0, fmt.Errorf("week reset %q: want a weekday and time, e.g. \"mon 09:00\"", s)
	}
	wd, ok := days[fields[0][:3]]
	if !ok {
		return 0, 0, 0, fmt.Errorf("week reset %q: unknown weekday", s)
	}
	h, m := 0, 0
	if len(fields) == 2 {
		t, err := time.Parse("15:04", fields[1])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("week reset %q: time must be HH:MM", s)
		}
		h, m = t.Hour(), t.Minute()
	}
	return wd, h, m, nil
}

// weekStart is the latest reset at or before now.
func weekStart(now time.Time, wd time.Weekday, h, m int) time.Time {
	d := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	back := (int(now.Weekday()) - int(wd) + 7) % 7
	d = d.AddDate(0, 0, -back)
	if d.After(now) {
		d = d.AddDate(0, 0, -7)
	}
	return d
}

// ---- incremental usage cache ----

// usageMinute is one minute of one tool's priced usage.
type usageMinute struct {
	Minute   int64   `json:"m"` // unix seconds, start of the minute
	Tool     string  `json:"t"`
	USD      float64 `json:"usd"`
	Tokens   int64   `json:"tok"`
	Requests int     `json:"n"`
}

// blocksCache is blocks-cache.json: how far the event log has been read, the
// request ids already counted (with their minute, for pruning), and the
// minute buckets of the last blocksKeepDays.
type blocksCache struct {
	Offset  int64            `json:"offset"`
	Seen    map[string]int64 `json:"seen"`
	Minutes []usageMinute    `json:"minutes"`
}

// usageSince brings the cache at cachePath up to date with the event log at
// logPath and returns its minute buckets. Like the statusline's today cache it
// reads only appended bytes; a log shorter than the saved offset was rewritten
// by prune, so it rescans.
func usageSince(logPath, cachePath string, now time.Time) ([]usageMinute, error) {
	var c blocksCache
	if b, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	f, err := os.Open(logPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return c.Minutes, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return c.Minutes, err
	}
	if st.Size() < c.Offset {
		c = blocksCache{}
	}
	if c.Seen == nil {
		c.Seen = map[string]int64{}
	}
	cutoff := now.Add(-blocksKeepDays * 24 * time.Hour)
	if st.Size() == c.Offset {
		return pruneMinutes(c.Minutes, cutoff), nil
	}
	if _, err := f.Seek(c.Offset, io.SeekStart); err != nil {
		return c.Minutes, err
	}

	byKey := map[string]*usageMinute{}
	for i := range c.Minutes {
		m := c.Minutes[i]
		byKey[minuteKey(m.Minute, m.Tool)] = &m
	}
	seen := map[string]bool{}
	for id := range c.Seen {
		seen[id] = true
	}
	r := bufio.NewReaderSize(f, 256<<10)
	read := c.Offset
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			read += int64(len(line))
			if bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey) {
				rows := map[string]*costDay{}
				aggregateLineBy(line, cutoff, now, time.UTC, seen, rows, minuteBucket)
				foldMinutes(byKey, rows)
			}
		}
		// A partial last line (a hook mid-write) is left for next time.
		if err != nil {
			break
		}
	}
	c.Offset = read
	for id := range seen {
		if _, ok := c.Seen[id]; !ok {
			c.Seen[id] = now.Unix()
		}
	}

	c.Minutes = c.Minutes[:0]
	for _, m := range byKey {
		c.Minutes = append(c.Minutes, *m)
	}
	c.Minutes = pruneMinutes(c.Minutes, cutoff)
	for id, at := range c.Seen {
		if at < cutoff.Unix() {
			delete(c.Seen, id)
		}
	}
	if b, err := json.Marshal(c); err == nil {
		_ = writeFileAtomic(cachePath, b)
	}
	return c.Minutes, nil
}

func minuteKey(unix int64, tool string) string { return strconv.FormatInt(unix, 10) + "\x00" + tool }

// pruneMinutes drops buckets before cutoff and sorts the rest by time.
func pruneMinutes(ms []usageMinute, cutoff time.Time) []usageMinute {
	out := ms[:0]
	for _, m := range ms {
		if m.Minute >= cutoff.Unix() {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Minute != out[j].Minute {
			return out[i].Minute < out[j].Minute
		}
		return out[i].Tool < out[j].Tool
	})
	return out
}

// ---- forecast ----

// usageWindow is one 5-hour block or one week, with its forecast.
type usageWindow struct {
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end"`
	Active      bool       `json:"active"`
	USD         float64    `json:"usd"`
	Tokens      int64      `json:"tokens"`
	Requests    int        `json:"requests"`
	BurnUSDHour float64    `json:"burn_usd_per_hour"`
	LimitUSD    float64    `json:"limit_usd,omitempty"`
	Percent     *float64   `json:"percent,omitempty"`
	RunsOutAt   *time.Time `json:"runs_out_at,omitempty"`
	// LimitReached is true once usage is at or over the estimated limit.
	LimitReached bool `json:"limit_reached,omitempty"`
	// BoostMultiplier is set when LimitUSD includes a limit boost.
	BoostMultiplier float64 `json:"boost_multiplier,omitempty"`
	// Sessions and NonPrompt are filled by --explain / --by session for the
	// current and previous block only.
	Sessions  []blockSession  `json:"sessions,omitempty"`
	NonPrompt *blockNonPrompt `json:"non_prompt,omitempty"`
}

// blocksReport is what `cost blocks --json`, the MCP tool and the extension get.
type blocksReport struct {
	GeneratedAt time.Time     `json:"generated_at"`
	Tool        string        `json:"tool"`
	Limits      planLimits    `json:"limits"`
	Estimate    bool          `json:"limits_are_estimates"`
	Current     *usageWindow  `json:"current_block"`
	Week        usageWindow   `json:"week"`
	Blocks      []usageWindow `json:"blocks"`
	Currency    string        `json:"currency"`
	Note        string        `json:"note"`
	// Boost is set when any window above was measured against a boosted
	// limit; Limits stays the baseline.
	Boost     *planBoost `json:"boost,omitempty"`
	BoostHint string     `json:"boost_hint,omitempty"`
}

const blocksNote = "Limits are estimates in API-equivalent USD: vendors don't publish exact caps. Set your own with `promptconduit cost plan`."

// buildBlocks groups minute buckets (sorted, filtered to one tool) into
// 5-hour blocks. A block starts at its first request's hour and lasts five
// hours; the first request after it ends starts the next one.
func buildBlocks(ms []usageMinute, loc *time.Location) []usageWindow {
	var out []usageWindow
	for _, m := range ms {
		t := time.Unix(m.Minute, 0).In(loc)
		if len(out) == 0 || !t.Before(out[len(out)-1].End) {
			start := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
			out = append(out, usageWindow{Start: start, End: start.Add(blockLength)})
		}
		b := &out[len(out)-1]
		b.USD += m.USD
		b.Tokens += m.Tokens
		b.Requests += m.Requests
	}
	return out
}

// forecast fills in a window's burn rate, percent and exhaustion time as of now.
func (w *usageWindow) forecast(now time.Time, limit float64) {
	w.Active = !now.Before(w.Start) && now.Before(w.End)
	elapsed := now.Sub(w.Start)
	if !w.Active {
		elapsed = w.End.Sub(w.Start)
	}
	if elapsed < minBurnWindow {
		elapsed = minBurnWindow
	}
	w.BurnUSDHour = round4(w.USD / elapsed.Hours())
	w.USD = round4(w.USD)
	if limit <= 0 {
		return
	}
	w.LimitUSD = limit
	pct := math.Round(w.USD/limit*1000) / 10
	w.Percent = &pct
	if w.USD >= limit {
		w.LimitReached = true
		return
	}
	if !w.Active || w.BurnUSDHour <= 0 {
		return
	}
	eta := now.Add(time.Duration((limit - w.USD) / w.BurnUSDHour * float64(time.Hour)))
	if eta.Before(w.End) {
		eta = eta.Truncate(time.Minute)
		w.RunsOutAt = &eta
	}
}

// forecastBoosted is forecast against the baseline limit times whatever boost
// covers the window.
func (w *usageWindow) forecastBoosted(now time.Time, limit float64, boost *planBoost) {
	f := boost.windowFactor(w.Start, w.End, now)
	if f != 1 && limit > 0 {
		w.BoostMultiplier = f
	}
	w.forecast(now, limit*f)
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// blocksForecast computes the report for one tool ("all" for every tool).
func blocksForecast(ms []usageMinute, now time.Time, tool string, cfg planConfig) (blocksReport, error) {
	wd, h, m, err := parseWeekReset(cfg.WeekReset)
	if err != nil {
		return blocksReport{}, err
	}
	lim := cfg.limits()
	rep := blocksReport{
		GeneratedAt: now.Truncate(time.Second),
		Tool:        tool,
		Limits:      lim,
		Estimate:    true,
		Currency:    cost.Currency,
		Note:        blocksNote,
	}
	var mine []usageMinute
	for _, x := range ms {
		if tool == "all" || x.Tool == tool {
			mine = append(mine, x)
		}
	}

	ws := weekStart(now, wd, h, m)
	rep.Week = usageWindow{Start: ws, End: ws.Add(weekLength)}
	for _, x := range mine {
		if x.Minute >= ws.Unix() && x.Minute <= now.Unix() {
			rep.Week.USD += x.USD
			rep.Week.Tokens += x.Tokens
			rep.Week.Requests += x.Requests
		}
	}
	rep.Week.forecastBoosted(now, lim.WeekUSD, cfg.Boost)

	blocks := buildBlocks(mine, now.Location())
	rep.Blocks = []usageWindow{}
	for i := range blocks {
		blocks[i].forecastBoosted(now, lim.BlockUSD, cfg.Boost)
		if blocks[i].End.After(ws) {
			rep.Blocks = append(rep.Blocks, blocks[i])
		}
	}
	if n := len(blocks); n > 0 && blocks[n-1].Active {
		cur := blocks[n-1]
		rep.Current = &cur
	}
	if rep.Week.BoostMultiplier > 0 || slices.ContainsFunc(rep.Blocks, func(w usageWindow) bool { return w.BoostMultiplier > 0 }) {
		rep.Boost = cfg.Boost
	}
	if lim.BlockUSD > 0 || lim.WeekUSD > 0 {
		rep.BoostHint = boostHint(cfg.Boost, now, tool)
	}
	return rep, nil
}

// loadBlocksReport reads the event log through the cache and forecasts.
func loadBlocksReport(now time.Time, tool string, cfg planConfig) (blocksReport, error) {
	ms, err := usageSince(eventlog.EventsJSONLPath(), filepath.Join(eventlog.Dir(), blocksCacheFile), now)
	if err == nil {
		ms, err = withPiUsage(ms, tool, now.Add(-blocksKeepDays*24*time.Hour), now)
	}
	if err != nil {
		return blocksReport{}, fmt.Errorf("read event log: %w", err)
	}
	return blocksForecast(ms, now, tool, cfg)
}

// ---- commands ----

var (
	blocksPlan      string
	blocksBlockUSD  float64
	blocksWeekUSD   float64
	blocksWeekReset string
	blocksTool      string
	blocksExplain   bool
	blocksBy        string
	planClear       bool
	calibratePct    float64
	calibrateWeek   bool
	calibrateUndo   bool
)

var costBlocksCmd = &cobra.Command{
	Use:   "blocks",
	Short: "5-hour and weekly plan usage, burn rate and when you'll hit the limit",
	Long: `Forecast your subscription limits from the local event log.

Claude Pro and Max plans cap usage per 5-hour window and per week. This groups
your requests into 5-hour blocks (a block starts at the hour of its first
request) and into the current week, then shows what each has used, the burn
rate per hour, and when the current block or week runs out at that rate.

Vendors don't publish exact caps, so the limits are estimates in
API-equivalent USD (the same requests priced at API rates). Pick a plan with
--plan (` + "pro, max5, max20" + `) or save one with 'promptconduit cost plan', and set
your own numbers with --block-usd / --week-usd once you know where yours bite.

Only Claude Code requests count by default (--tool all counts every tool).

--explain (or --by session) adds, for the current and the previous block, the
top sessions by spend with tool, repo, USD, requests and share of the block,
plus the spend that no user prompt started (subagents, background activity).
With --json every block gets a "sessions" array (session_id, usd, requests,
share as a 0 to 1 fraction) and a "non_prompt" object.
Everything is computed locally.`,
	Example: `  promptconduit cost blocks --plan max5
  promptconduit cost blocks --json
  promptconduit cost blocks --explain
  promptconduit cost plan max20 --week-reset "thu 18:00"`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostBlocks,
}

var planWorkDays string

var costPlanCmd = &cobra.Command{
	Use:   "plan [pro|max5|max20|custom]",
	Short: "Save your subscription plan and its estimated 5-hour and weekly limits",
	Long: `Save the plan 'cost blocks', the statusline and the editor extension
forecast against, in plan.json in the config directory. With no argument it
prints the saved plan.

The built-in limits are estimates (vendors don't publish caps):

  pro    $18 per 5 hours, $180 per week
  max5   $35 per 5 hours, $350 per week
  max20  $140 per 5 hours, $1,400 per week

in API-equivalent USD. --block-usd and --week-usd override either; "custom"
uses only your numbers. --week-reset sets when your weekly window restarts
(local time, default "mon 00:00"). --work-days sets the days 'cost pace'
spreads the weekly budget over (default all seven; list all seven to go back).
--clear removes the saved plan (and any boost).

For a temporary limit promotion, see 'cost plan boost'.

--calibrate <percent> derives the limit from your vendor's own meter: pass the
percent its UI shows right now and the limit becomes the API-equivalent USD
used in the current 5-hour block divided by that percent (--week uses the
current week instead). It prints the new and the prior limit. --calibrate-undo
restores what the plan was before the last calibration. 'cost plan history'
lists how the implied limit changed across calibrations. Local only.`,
	Example: `  promptconduit cost plan max5
  promptconduit cost plan custom --block-usd 50 --week-usd 400
  promptconduit cost plan --week-reset "thu 18:00"
  promptconduit cost plan --work-days mon,tue,wed,thu,fri
  promptconduit cost plan --calibrate 40
  promptconduit cost plan --calibrate 25 --week
  promptconduit cost plan --calibrate-undo
  promptconduit cost plan --clear`,
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE:         runCostPlan,
}

func init() {
	costBlocksCmd.Flags().StringVar(&blocksPlan, "plan", "", "plan to forecast against: "+presetNames()+" (default: the saved plan)")
	costBlocksCmd.Flags().Float64Var(&blocksBlockUSD, "block-usd", 0, "5-hour limit in API-equivalent USD (overrides the plan)")
	costBlocksCmd.Flags().Float64Var(&blocksWeekUSD, "week-usd", 0, "weekly limit in API-equivalent USD (overrides the plan)")
	costBlocksCmd.Flags().StringVar(&blocksTool, "tool", defaultBlocksTool, "capture tool to count, or \"all\"")
	costBlocksCmd.Flags().BoolVar(&blocksExplain, "explain", false, "show which sessions drove the current and previous block, and spend outside any prompt")
	costBlocksCmd.Flags().StringVar(&blocksBy, "by", "", "attribute block spend to \"session\" (same as --explain; adds sessions to --json)")
	costBlocksCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a summary")

	costPlanCmd.Flags().Float64Var(&blocksBlockUSD, "block-usd", 0, "5-hour limit in API-equivalent USD")
	costPlanCmd.Flags().Float64Var(&blocksWeekUSD, "week-usd", 0, "weekly limit in API-equivalent USD")
	costPlanCmd.Flags().StringVar(&blocksWeekReset, "week-reset", "", "when the weekly window restarts, e.g. \"mon 09:00\" (local time)")
	costPlanCmd.Flags().StringVar(&planWorkDays, "work-days", "", "days 'cost pace' budgets over, e.g. \"mon,tue,wed,thu,fri\" (default: all seven)")
	costPlanCmd.Flags().BoolVar(&planClear, "clear", false, "remove the saved plan")
	costPlanCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON")
	costPlanCmd.Flags().Float64Var(&calibratePct, "calibrate", 0, "percent your vendor's UI shows for the current 5-hour block; saves the limit it implies")
	costPlanCmd.Flags().BoolVar(&calibrateWeek, "week", false, "with --calibrate, calibrate the weekly limit from the current week")
	costPlanCmd.Flags().BoolVar(&calibrateUndo, "calibrate-undo", false, "restore the limits from before the last --calibrate")

	costCmd.AddCommand(costBlocksCmd, costPlanCmd)
}

func runCostBlocks(cmd *cobra.Command, args []string) error {
	if blocksBlockUSD < 0 || blocksWeekUSD < 0 {
		return fmt.Errorf("limits can't be negative")
	}
	cfg := readPlanConfig(planPath())
	if blocksPlan != "" {
		if err := validatePlanName(blocksPlan); err != nil {
			return err
		}
		cfg.Plan, cfg.BlockUSD, cfg.WeekUSD = blocksPlan, 0, 0
	}
	if blocksBlockUSD > 0 {
		cfg.BlockUSD = blocksBlockUSD
	}
	if blocksWeekUSD > 0 {
		cfg.WeekUSD = blocksWeekUSD
	}
	if blocksBy != "" && blocksBy != "session" {
		return fmt.Errorf("--by takes \"session\" (got %q)", blocksBy)
	}
	explain := blocksExplain || blocksBy == "session"
	now := time.Now()
	rep, err := loadBlocksReport(now, blocksTool, cfg)
	if err != nil {
		return err
	}
	if explain {
		if err := attachExplanations(&rep, now); err != nil {
			return err
		}
	}
	out := cmd.OutOrStdout()
	if costJSON {
		return printMemoryJSON(out, rep)
	}
	renderBlocksHuman(out, rep, now)
	if explain {
		renderExplainHuman(out, rep, now)
	}
	return nil
}

func renderBlocksHuman(out io.Writer, r blocksReport, now time.Time) {
	plan := "no plan set"
	if r.Limits.Label != "" {
		plan = r.Limits.Label
	}
	_, _ = fmt.Fprintf(out, "Plan usage (%s, %s; limits are estimates)\n\n", r.Tool, plan)

	if r.Current == nil {
		_, _ = fmt.Fprintln(out, "5-hour block: none active (the next request starts one)")
	} else {
		b := r.Current
		_, _ = fmt.Fprintf(out, "5-hour block  %s – %s (%s left)\n", clock(b.Start, now), clock(b.End, now), shortDur(b.End.Sub(now)))
		_, _ = fmt.Fprintf(out, "  used   %s%s · %d requests · %s tokens\n", fmtUSD(b.USD), ofLimit(*b), b.Requests, humanCount(b.Tokens))
		_, _ = fmt.Fprintf(out, "  burn   %s/hour\n", fmtUSD(b.BurnUSDHour))
		_, _ = fmt.Fprintf(out, "  %s\n", runsOutLine(*b, "block", now))
	}
	_, _ = fmt.Fprintln(out)

	w := r.Week
	_, _ = fmt.Fprintf(out, "Week          %s – %s\n", w.Start.Format("Mon Jan 2 15:04"), w.End.Format("Mon Jan 2 15:04"))
	_, _ = fmt.Fprintf(out, "  used   %s%s · %d requests · %s tokens\n", fmtUSD(w.USD), ofLimit(w), w.Requests, humanCount(w.Tokens))
	_, _ = fmt.Fprintf(out, "  burn   %s/hour\n", fmtUSD(w.BurnUSDHour))
	_, _ = fmt.Fprintf(out, "  %s\n", runsOutLine(w, "week", now))

	if len(r.Blocks) > 0 {
		_, _ = fmt.Fprintf(out, "\n%-18s %12s %8s %10s %12s\n", "BLOCKS THIS WEEK", "USED (USD)", "OF LIMIT", "REQUESTS", "BURN/HOUR")
		for i := len(r.Blocks) - 1; i >= 0; i-- {
			b := r.Blocks[i]
			pct := "-"
			if b.Percent != nil {
				pct = fmt.Sprintf("%.0f%%", *b.Percent)
			}
			label := b.Start.Format("Mon 15:04")
			if b.Active {
				label += " *"
			}
			_, _ = fmt.Fprintf(out, "%-18s %12.2f %8s %10d %12.2f\n", label, b.USD, pct, b.Requests, b.BurnUSDHour)
		}
	}
	_, _ = fmt.Fprintln(out)
	if r.Limits.BlockUSD == 0 && r.Limits.WeekUSD == 0 {
		_, _ = fmt.Fprintln(out, "Set your plan to see when you'll hit the limit: promptconduit cost plan max5 (or pro, max20, custom).")
	} else {
		_, _ = fmt.Fprintln(out, "Limits are estimates in API-equivalent USD; vendors don't publish exact caps. Tune them with promptconduit cost plan.")
	}
	if r.Boost != nil {
		_, _ = fmt.Fprintf(out, "Boosted: %s. Percentages in that period are of the boosted limit.\n", r.Boost.label())
	}
	if r.BoostHint != "" {
		_, _ = fmt.Fprintln(out, r.BoostHint)
	}
}

func ofLimit(w usageWindow) string {
	if w.Percent == nil {
		return ""
	}
	return fmt.Sprintf(" of ~%s (%.0f%%)", fmtUSD(w.LimitUSD), *w.Percent)
}

func runsOutLine(w usageWindow, what string, now time.Time) string {
	switch {
	case w.LimitUSD == 0:
		return "no limit set"
	case w.LimitReached:
		return fmt.Sprintf("limit reached (estimate); resets %s", clock(w.End, now))
	case w.RunsOutAt != nil:
		return fmt.Sprintf("runs out ~%s at this rate", clock(*w.RunsOutAt, now))
	default:
		return fmt.Sprintf("lasts the %s at this rate (resets %s)", what, clock(w.End, now))
	}
}

// clock formats t as "16:40" today, else "Tue 16:40".
func clock(t, now time.Time) string {
	t = t.In(now.Location())
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

func shortDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

func humanCount(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

func runCostPlan(cmd *cobra.Command, args []string) error {
	path := planPath()
	out := cmd.OutOrStdout()
	if planClear {
		if len(args) > 0 {
			return fmt.Errorf("--clear takes no plan")
		}
		if err := writePlanConfig(path, planConfig{}); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "Removed the saved plan.")
		return nil
	}
	if blocksBlockUSD < 0 || blocksWeekUSD < 0 {
		return fmt.Errorf("limits can't be negative")
	}
	c := readPlanConfig(path)
	if cmd.Flags().Changed("calibrate") || calibrateUndo {
		if cmd.Flags().Changed("work-days") {
			return fmt.Errorf("--work-days can't be used with --calibrate or --calibrate-undo")
		}
		return runCalibrate(cmd, path, c)
	}
	changed := false
	if len(args) == 1 {
		if err := validatePlanName(args[0]); err != nil {
			return err
		}
		c.Plan, c.BlockUSD, c.WeekUSD = args[0], 0, 0
		changed = true
	}
	if cmd.Flags().Changed("block-usd") {
		c.BlockUSD, changed = blocksBlockUSD, true
	}
	if cmd.Flags().Changed("week-usd") {
		c.WeekUSD, changed = blocksWeekUSD, true
	}
	if cmd.Flags().Changed("week-reset") {
		if _, _, _, err := parseWeekReset(blocksWeekReset); err != nil {
			return err
		}
		c.WeekReset, changed = strings.ToLower(strings.TrimSpace(blocksWeekReset)), true
	}
	if cmd.Flags().Changed("work-days") {
		days, err := parseWorkDays(planWorkDays)
		if err != nil {
			return err
		}
		c.WorkDays, changed = formatWorkDays(days), true
	}
	if changed {
		if c.Plan == "" {
			c.Plan = "custom"
		}
		if c.Plan == "custom" && c.BlockUSD == 0 && c.WeekUSD == 0 {
			return fmt.Errorf("a custom plan needs --block-usd or --week-usd")
		}
		if err := writePlanConfig(path, c); err != nil {
			return err
		}
	}
	lim := c.limits()
	if costJSON {
		return printMemoryJSON(out, map[string]interface{}{"plan": c, "limits": lim, "limits_are_estimates": true, "path": path})
	}
	if c.Boost != nil {
		defer func() { _, _ = fmt.Fprintf(out, "Boost: %s\n", c.Boost.label()) }()
	}
	if c.Plan == "" {
		_, _ = fmt.Fprintf(out, "No plan saved. Pick one: promptconduit cost plan <%s>\n", presetNames())
		return nil
	}
	reset := c.WeekReset
	if reset == "" {
		reset = "mon 00:00"
	}
	verb := "Plan"
	if changed {
		verb = "Saved plan"
	}
	_, _ = fmt.Fprintf(out, "%s: %s · ~%s per 5 hours · ~%s per week · week resets %s\n",
		verb, lim.Label, limitStr(lim.BlockUSD), limitStr(lim.WeekUSD), reset)
	if c.WorkDays != "" {
		_, _ = fmt.Fprintf(out, "Work days: %s\n", c.WorkDays)
	}
	_, _ = fmt.Fprintln(out, "Limits are estimates in API-equivalent USD; vendors don't publish exact caps.")
	return nil
}

func limitStr(v float64) string {
	if v <= 0 {
		return "no limit"
	}
	return fmtUSD(v)
}

// statuslineBlock is the statusline's forecast segment: "block 62% · runs
// out ~16:40", or "" when no plan is saved or no block is active.
func statuslineBlock(rep blocksReport, now time.Time) string {
	b := rep.Current
	if b == nil || b.Percent == nil {
		return ""
	}
	s := fmt.Sprintf("block %.0f%%", *b.Percent)
	if b.BoostMultiplier > 0 {
		s += fmt.Sprintf(" (%gx boost)", b.BoostMultiplier)
	}
	switch {
	case b.LimitReached:
		s += " · limit ~reached, resets " + clock(b.End, now)
	case b.RunsOutAt != nil:
		s += " · runs out ~" + clock(*b.RunsOutAt, now)
	default:
		s += " · resets " + clock(b.End, now)
	}
	return s
}

// calibrateLimit is the limit implied by used USD showing as pct percent.
func calibrateLimit(used, pct float64) (float64, error) {
	if math.IsNaN(pct) || pct <= 0 || pct > 100 {
		return 0, fmt.Errorf("--calibrate takes the percent your vendor shows, above 0 and at most 100 (got %v)", pct)
	}
	if used <= 0 {
		return 0, fmt.Errorf("no usage recorded in the current window, so there is nothing to calibrate from")
	}
	return round4(used / (pct / 100)), nil
}

// applyCalibration saves limit as the block (or week) limit, remembering the
// plan as it was so undoCalibration can restore it.
func applyCalibration(c planConfig, limit float64, week bool) planConfig {
	c.CalibratePrev = &planBackup{Plan: c.Plan, BlockUSD: c.BlockUSD, WeekUSD: c.WeekUSD}
	if c.Plan == "" {
		c.Plan = "custom"
	}
	if week {
		c.WeekUSD = limit
	} else {
		c.BlockUSD = limit
	}
	return c
}

// undoCalibration restores the plan from before the last calibration.
func undoCalibration(c planConfig) (planConfig, error) {
	if c.CalibratePrev == nil {
		return c, fmt.Errorf("nothing to undo: no calibration saved")
	}
	p := *c.CalibratePrev
	c.Plan, c.BlockUSD, c.WeekUSD, c.CalibratePrev = p.Plan, p.BlockUSD, p.WeekUSD, nil
	return c, nil
}

func runCalibrate(cmd *cobra.Command, path string, c planConfig) error {
	out := cmd.OutOrStdout()
	calibrating := cmd.Flags().Changed("calibrate")
	if calibrating && calibrateUndo {
		return fmt.Errorf("--calibrate and --calibrate-undo can't be used together")
	}
	if calibrateWeek && !calibrating {
		return fmt.Errorf("--week goes with --calibrate")
	}
	before := c.limits()
	var after planConfig
	var record calibrationRecord
	var undone string // history record to remove
	var err error
	var boosted float64 // boost divided out of a calibration
	what := "5-hour"
	if calibrateWeek {
		what = "weekly"
	}
	if calibrateUndo {
		if after, err = undoCalibration(c); err != nil {
			return err
		}
		undone = c.CalibratePrev.RecordAt
	} else {
		if calibratePct <= 0 || calibratePct > 100 {
			if _, err := calibrateLimit(1, calibratePct); err != nil {
				return err
			}
		}
		rep, err := loadBlocksReport(time.Now(), defaultBlocksTool, c)
		if err != nil {
			return err
		}
		used := rep.Week.USD
		if !calibrateWeek {
			if rep.Current == nil {
				return fmt.Errorf("no 5-hour block is active, so there is nothing to calibrate from; send a request first or use --week")
			}
			used = rep.Current.USD
		}
		limit, err := calibrateLimit(used, calibratePct)
		if err != nil {
			return err
		}
		// The vendor's percent is of the boosted limit: save the baseline.
		shown := rep.Week
		if !calibrateWeek {
			shown = *rep.Current
		}
		if shown.BoostMultiplier > 0 {
			boosted = shown.BoostMultiplier
			limit = round4(limit / boosted)
		}
		after = applyCalibration(c, limit, calibrateWeek)
		window := "block"
		if calibrateWeek {
			window = "week"
		}
		record = calibrationRecord{Time: time.Now().UTC().Format(time.RFC3339Nano), Window: window,
			Tool: defaultBlocksTool, Percent: calibratePct, UsedUSD: round4(used), LimitUSD: limit, BoostMultiplier: boosted}
		after.CalibratePrev.RecordAt = record.Time
	}
	if err := writePlanConfig(path, after); err != nil {
		return err
	}
	// The plan is saved at this point, so a history failure only warns.
	if record.Time != "" {
		err = appendPlanHistory(planHistoryPath(), record)
	} else if undone != "" {
		err = removePlanHistory(planHistoryPath(), undone)
	}
	if err != nil {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: couldn't update the calibration history: %v\n", err)
	}
	now := after.limits()
	pick := func(l planLimits) float64 {
		if calibrateWeek {
			return l.WeekUSD
		}
		return l.BlockUSD
	}
	if costJSON {
		return printMemoryJSON(out, map[string]interface{}{"plan": after, "limits": now, "previous_limits": before, "limits_are_estimates": true, "path": path})
	}
	if calibrateUndo {
		_, _ = fmt.Fprintf(out, "Restored the plan from before the last calibration: ~%s per 5 hours · ~%s per week (was ~%s · ~%s).\n",
			limitStr(now.BlockUSD), limitStr(now.WeekUSD), limitStr(before.BlockUSD), limitStr(before.WeekUSD))
		return nil
	}
	_, _ = fmt.Fprintf(out, "Calibrated the %s limit to ~%s (was %s) from %.0f%% shown. Undo with: promptconduit cost plan --calibrate-undo\n",
		what, limitStr(pick(now)), limitStr(pick(before)), calibratePct)
	if boosted > 0 {
		_, _ = fmt.Fprintf(out, "That is the baseline limit: the %gx boost was divided out.\n", boosted)
	}
	return nil
}

// minuteBucket is the aggregateLineBy bucket for per-minute usage by tool.
func minuteBucket(t time.Time, tool string) (string, costDay) {
	if tool == "" {
		tool = "unknown"
	}
	unix := t.Truncate(time.Minute).Unix()
	return minuteKey(unix, tool), costDay{Day: strconv.FormatInt(unix, 10), Tool: tool}
}

// foldMinutes adds rows bucketed by minuteBucket to byKey.
func foldMinutes(byKey map[string]*usageMinute, rows map[string]*costDay) {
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
