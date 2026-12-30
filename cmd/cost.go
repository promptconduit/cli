package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/spf13/cobra"
)

var (
	costCwd       string
	costJSON      bool
	costDays      int
	costHourly    bool
	costBy        string
	costCompare   bool
	costAnomalies bool
	costSession   string
	costFrom      string
	costTo        string
)

var costCmd = &cobra.Command{
	Use:   "cost",
	Short: "Real-time AI token cost for your sessions (100% local)",
	Long: `Compute what your AI coding sessions cost, in real time, entirely on
your machine. The cost feature reads local transcripts/hook payloads, prices
each turn against a bundled rate table, and never sends any of your data to the
PromptConduit platform or anywhere else.

Run with no subcommand to see the current session's cost.

The live per-request feed the editor extension renders comes from the cost
enrichment on ~/.promptconduit/events.jsonl (the old 'cost watch' stream was
retired with the v2 envelope).

Subcommands:
  (none)          Show the current session's cost summary
  session         Same as running 'cost' with no subcommand
  history         Aggregate cost over the last N days
  refresh-pricing Fetch the latest public model-price table (opt-in)
  refresh-card    Download the PromptConduit rate card (also runs once a day)

Cost tracking is part of the standard setup: 'promptconduit install cursor'
wires the hooks that capture Cursor's exact token usage, Claude Code cost
comes from its local transcripts automatically, and with 'promptconduit install
pi --experimental' Pi's cost comes from its own session files. Models not in the rate table are
reported with exact tokens but flagged unpriced rather than guessed.`,
	SilenceUsage: true,
	// Errors are printed (main exits silently), so a bad --session or window
	// says why instead of just exiting 1.
	RunE: runCostSession, // bare 'promptconduit cost' shows the current session
}

var costSessionCmd = &cobra.Command{
	Use:   "session",
	Short: "Print the current session's cost summary",
	Long: `Print a session's cost summary.

By default it prices the newest session in the workspace (--cwd, or the
current directory). With --session <id> it prices that Claude Code (or Pi)
session wherever its transcript lives, subagents included, and --from/--to (RFC3339)
keep only the requests stamped inside that window, both ends inclusive.

A Claude Code session with 30 or more main-thread requests also compares the
median per request of the latest 10 with the first 10 (subagents excluded).
When input tokens, cache reads and writes included, have grown 3x or more, one
line shows the input and USD figures and suggests a fresh session. --json has
context_growth, null when there is too little data.

Each main-thread request whose recorded model differs from the previous one is
listed with its time, old and new model; subagent models are counted on their
own line and are never changes. --json has model_changes and subagent_models
(null for Cursor). This reflects what the local transcript records and cannot
verify vendor-side routing.`,
	SilenceUsage: true,
	RunE:         runCostSession,
}

var costHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "Daily cost over recent days, from the local event log",
	Long: `Aggregate priced AI requests from the local event log (subagent spend
included). Days are local calendar days; --days accepts 1 to 365, though the
log only keeps its retention window.

  --hourly   group by local hour of day (24 buckets) over the whole window
  --by tool  one row per day and capture tool (e.g. claude-code, cursor, pi)
  --by week  one row per ISO week (Monday start), e.g. 2026-W53
  --by month one row per calendar month, e.g. 2026-12

Week and month rows cover only the days inside --days, so the oldest one may be
partial. --compare works with them.

Everything is computed locally. --json works with every form.`,
	SilenceUsage: true,
	// Errors are printed (main exits silently), so a bad --days or an
	// unreadable log says why instead of just exiting 1.
	RunE: runCostHistory,
}

// litellmPricingURL is the public, maintained model-price table the optional
// refresh fetches. It contains no user data; the request is a plain GET.
// NOTE: the file lives at the repo ROOT, not under litellm/ (the latter 404s).
const litellmPricingURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

var costRefreshPricingCmd = &cobra.Command{
	Use:   "refresh-pricing",
	Short: "Fetch the latest public model-price table and cache it locally (opt-in)",
	Long: `Fetch LiteLLM's public model_prices_and_context_window.json and cache it at
~/.config/promptconduit/cost/pricing.json. The curated built-in rates always
take precedence; the cache only adds coverage for models the built-in table
doesn't include.

The cache only fills models the built-in table and the published PromptConduit
card do not already price. It never overrides those rows.

This sends none of your data — it's a plain GET of a public file. It does not
run from the hook.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runCostRefreshPricing,
}

func init() {
	// Bare `cost` and `cost session` share behavior: human-readable by default,
	// --json for scripts. They bind the same package vars (only one runs).
	for _, c := range []*cobra.Command{costCmd, costSessionCmd} {
		c.Flags().StringVar(&costCwd, "cwd", "", "workspace directory to scope to (default: current directory)")
		c.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a human-readable summary")
		c.Flags().StringVar(&costSession, "session", "", "price this Claude Code session id instead of the newest one")
		c.Flags().StringVar(&costFrom, "from", "", "with --session: only requests at or after this RFC3339 time")
		c.Flags().StringVar(&costTo, "to", "", "with --session: only requests at or before this RFC3339 time")
	}

	costHistoryCmd.Flags().IntVar(&costDays, "days", 7, "number of days to include (1-365)")
	costHistoryCmd.Flags().BoolVar(&costHourly, "hourly", false, "group by local hour of day instead of by day")
	costHistoryCmd.Flags().StringVar(&costBy, "by", "", "group rows: tool (each day by capture tool), week (ISO, Monday start) or month")
	costHistoryCmd.Flags().BoolVar(&costCompare, "compare", false, "also total the N days before the window and show the percent change")
	costHistoryCmd.Flags().BoolVar(&costAnomalies, "anomalies", false, "flag days whose USD per request is at least 1.5x the median of the preceding 14 days (needs 20+ requests that day and 7+ prior days of data)")
	costHistoryCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a table")
	costRepriceCmd.Flags().BoolVar(&costRepriceDryRun, "dry-run", false, "show what would change without writing")

	costCmd.AddCommand(costSessionCmd)
	costCmd.AddCommand(costHistoryCmd)
	costCmd.AddCommand(costRepriceCmd)
	costCmd.AddCommand(costRefreshPricingCmd)
	costCmd.AddCommand(costRefreshCardCmd)
}

var costRefreshCardCmd = &cobra.Command{
	Use:   "refresh-card",
	Short: "Download the PromptConduit rate card (also runs in the background once a day)",
	Long: `Download https://promptconduit.dev/model-rates.json and store it at
~/.config/promptconduit/cost/pricing-card.json. When the card's date is the
same or newer than the rates embedded in this binary, its rows override the
embed. The hook never calls the network; it reads this file if it is present.

A failed download leaves the previous card in place. The same download starts
in the background about once a day from other promptconduit commands, unless
auto-update is disabled. It sends none of your data.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runCostRefreshCard,
}

func runCostRefreshCard(cmd *cobra.Command, args []string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
	defer cancel()
	n, err := cost.RefreshPublishedCard(ctx, cost.PublishedPricingURL)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Saved %d model prices to %s\n", n, cost.PublishedCardPath())
	return nil
}

func runCostRefreshPricing(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Fetching public price table (no data sent): %s\n", litellmPricingURL)

	client := &http.Client{Timeout: 20 * time.Second}
	req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, litellmPricingURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch pricing: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch pricing: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if err != nil {
		return fmt.Errorf("read pricing: %w", err)
	}

	// Validate it parses before caching, so a bad fetch can't poison the table.
	n, err := cost.ValidatePricingData(data)
	if err != nil {
		return fmt.Errorf("fetched pricing did not parse: %w", err)
	}

	path := cost.CachedPricingPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Cached %d model prices to %s\n", n, path)
	_, _ = fmt.Fprintln(out, "Built-in curated rates still take precedence; cached rates fill gaps.")
	return nil
}

// resolveCwd returns the explicit --cwd or the process working directory.
func resolveCwd() string {
	if costCwd != "" {
		return costCwd
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

// latestSessionCost prices the newest AI session for a workspace from local
// transcripts and Cursor feeds. ok is false when nothing is recorded yet.
func latestSessionCost(cwd string) (cost.SessionSummary, bool, error) {
	return sessionCostIn(cwd, false)
}

// newestSessionCostAnywhere prices the newest session across every workspace.
func newestSessionCostAnywhere() (cost.SessionSummary, bool, error) {
	return sessionCostIn("", true)
}

func sessionCostIn(cwd string, all bool) (summary cost.SessionSummary, ok bool, err error) {
	table, err := cost.LoadPriceTable()
	if err != nil {
		return summary, false, fmt.Errorf("load pricing table: %w", err)
	}
	dirs, err := cost.ResolveDirs(cwd, all)
	if err != nil {
		return summary, false, fmt.Errorf("resolve transcript directories: %w", err)
	}

	// We read the summary directly rather than stream it, so the watcher's emit
	// sink is discarded.
	w := cost.NewWatcher(table, nil, io.Discard, false)
	w.SeedNewest(dirs)
	w.SeedCursorFeeds(cost.CursorFeedPaths(cwd, all))

	summary, ok = w.LatestSummary()
	pi, piOK, err := newestPiSession(cwd, all)
	if err != nil {
		return summary, ok, err
	}
	if piOK && (!ok || newerSummary(pi, summary)) {
		return pi, true, nil
	}
	return summary, ok, nil
}

// parseWindowBound parses an optional --from/--to value.
func parseWindowBound(flag, v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("--%s %q is not an RFC3339 time (e.g. 2026-11-26T15:16:28Z)", flag, v)
	}
	return t, nil
}

// sessionCostByID prices one Claude Code or Pi session found by id in any
// project folder, keeping only requests in [from, to]. found is false when no
// transcript exists for the id. A session with no request in the window
// returns a zero summary (requests: 0), not an error.
func sessionCostByID(sessionID string, from, to time.Time) (summary cost.SessionSummary, found bool, err error) {
	path, found, err := cost.FindTranscript(sessionID)
	if err != nil {
		return summary, found, err
	}
	if !found {
		return piSessionByID(sessionID, from, to)
	}
	table, err := cost.LoadPriceTable()
	if err != nil {
		return summary, true, fmt.Errorf("load pricing table: %w", err)
	}
	w := cost.NewWatcher(table, nil, io.Discard, false)
	w.SetWindow(from, to)
	w.SeedSession(path)
	summary, ok := w.SummaryFor(sessionID)
	if !ok {
		summary = cost.SessionSummary{
			V:         cost.SchemaVersion,
			Kind:      "session_summary",
			SessionID: sessionID,
			Tool:      cost.ToolClaudeCode,
			Source:    cost.SourceExact,
			Totals:    cost.SessionTotal{Currency: cost.Currency},
			ByModel:   []cost.ModelTotal{},

			ModelChanges:   []cost.ModelChange{},
			SubagentModels: []cost.SubagentModel{},
		}
	}
	return summary, true, nil
}

func runCostSession(cmd *cobra.Command, args []string) error {
	var (
		summary cost.SessionSummary
		ok      bool
		err     error
	)
	if costSession != "" {
		from, err := parseWindowBound("from", costFrom)
		if err != nil {
			return err
		}
		to, err := parseWindowBound("to", costTo)
		if err != nil {
			return err
		}
		if !from.IsZero() && !to.IsZero() && to.Before(from) {
			return fmt.Errorf("--to is before --from")
		}
		var found bool
		summary, found, err = sessionCostByID(costSession, from, to)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no transcript found for session %s (looked for Claude Code sessions under ~/.claude/projects, and Pi sessions if PromptConduit is installed for Pi)", costSession)
		}
		ok = true
	} else {
		if costFrom != "" || costTo != "" {
			return fmt.Errorf("--from/--to need --session")
		}
		summary, ok, err = latestSessionCost(resolveCwd())
		if err != nil {
			return err
		}
	}
	out := cmd.OutOrStdout()
	if !ok {
		_, _ = fmt.Fprintln(out, "No AI session cost recorded yet for this workspace.")
		_, _ = fmt.Fprintln(out, "Use Claude Code here, or run `promptconduit install cursor` and use Cursor, then try again.")
		return nil
	}
	if costJSON {
		data, err := json.Marshal(newSessionReport(summary))
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	renderSessionHuman(out, summary)
	printMissingUsageNote(out, summary.MissingUsageRequests, summary.Requests+summary.MissingUsageRequests)
	printRetirementWarnings(out, newSessionReport(summary).Retirements)
	maybeTeamNudge(out)
	return nil
}

// renderSessionHuman prints a friendly one-screen cost summary.
func renderSessionHuman(out io.Writer, s cost.SessionSummary) {
	_, _ = fmt.Fprintf(out, "AI session cost — %s  (%s)\n", s.Tool, s.Source)
	_, _ = fmt.Fprintf(out, "  Total: $%.4f %s\n", s.Totals.CostTotal, s.Totals.Currency)
	for _, m := range s.ByModel {
		costStr := fmt.Sprintf("$%.4f", m.CostTotal)
		if !m.ModelPriced {
			costStr = "unpriced"
		}
		_, _ = fmt.Fprintf(out, "    %-22s %-10s  in %d · out %d · cache-read %d · cache-write %d\n",
			m.Model, costStr, m.Tokens.Input, m.Tokens.Output, m.Tokens.CacheRead, m.Tokens.CacheWrite)
		if m.CacheWrite1hTokens > 0 {
			_, _ = fmt.Fprintf(out, "    %-22s %-10s  cache-write split: 5m %d · 1h %d\n",
				"", "", m.CacheWrite5mTokens, m.CacheWrite1hTokens)
		}
	}
	printRouterNote(out, unpricedModels(s)...)
	if s.Tools.Total > 0 {
		_, _ = fmt.Fprintf(out, "  Tools: %d call(s)%s\n", s.Tools.Total, formatToolBreakdown(s.Tools.ByName))
	}
	if models := sessionFallbacks(s); len(models) > 0 {
		_, _ = fmt.Fprintf(out, "  Guessed price: %s. Run `promptconduit cost refresh-card` for the latest rates.\n", formatFallbacks(models))
	}
	renderModelChangesHuman(out, s)
	renderSignalsHuman(out, s.Signals)
	renderContextGrowthHuman(out, s.ContextGrowth)
}

// renderModelChangesHuman prints one line per main-thread model change, and
// the subagent models on their own line. It prints nothing without either.
func renderModelChangesHuman(out io.Writer, s cost.SessionSummary) {
	for _, c := range s.ModelChanges {
		at := c.Timestamp
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
			at = t.Local().Format("2006-01-02 15:04:05")
		}
		_, _ = fmt.Fprintf(out, "  Model changed: %s  %s → %s\n", at, c.PreviousModel, c.NewModel)
	}
	if len(s.ModelChanges) > 0 {
		_, _ = fmt.Fprintln(out, "    As recorded in the local transcript; this cannot verify vendor-side routing.")
	}
	if len(s.SubagentModels) > 0 {
		parts := make([]string, len(s.SubagentModels))
		for i, m := range s.SubagentModels {
			parts[i] = fmt.Sprintf("%s ×%d", m.Model, m.Requests)
		}
		_, _ = fmt.Fprintf(out, "  Subagent models (requests): %s\n", strings.Join(parts, ", "))
	}
}

// renderContextGrowthHuman prints one line when the latest requests carry far
// more input than the first ones did.
func renderContextGrowthHuman(out io.Writer, g *cost.ContextGrowth) {
	if g == nil || !g.Warning {
		return
	}
	usd := ""
	if g.FirstMedianUSD != nil && g.LatestMedianUSD != nil {
		usd = fmt.Sprintf(" and $%.4f → $%.4f", *g.FirstMedianUSD, *g.LatestMedianUSD)
	}
	_, _ = fmt.Fprintf(out, "  Context growth: median per request, first 10 → latest 10: %.0f → %.0f input tokens (%.1fx)%s. Consider starting a fresh session.\n",
		g.FirstMedianInputTokens, g.LatestMedianInputTokens, g.Ratio, usd)
}

// sessionFallbacks maps each model priced at another model's rates to that model.
func sessionFallbacks(s cost.SessionSummary) map[string]string {
	models := map[string]string{}
	for _, m := range s.ByModel {
		if m.PricedAs != "" {
			models[m.Model] = m.PricedAs
		}
	}
	return models
}

// renderSignalsHuman prints the derived cost-reduction signals as percentages.
// Numbers only — no prompt content. Skipped entirely for an unpriced session,
// where the cost-share signal would be a meaningless 0.
func renderSignalsHuman(out io.Writer, sig cost.Signals) {
	_, _ = fmt.Fprintf(out, "  Signals: cache-hit %.0f%% · input-share %.0f%% · tier %s\n",
		sig.CacheHitRate*100, sig.InputTokenShare*100, sig.Tier)
	if sig.ModelPriced {
		_, _ = fmt.Fprintf(out, "           cache-miss cost share %.0f%%\n", sig.CacheMissCostShare*100)
	}
}

// formatToolBreakdown renders a per-tool count like "  (Read ×3, Bash ×1)",
// sorted by count desc then name. Names only — no inputs are ever shown.
// Returns "" when there's no breakdown.
func formatToolBreakdown(byName map[string]int) string {
	if len(byName) == 0 {
		return ""
	}
	type tc struct {
		name  string
		count int
	}
	tcs := make([]tc, 0, len(byName))
	for n, c := range byName {
		tcs = append(tcs, tc{n, c})
	}
	sort.Slice(tcs, func(i, j int) bool {
		if tcs[i].count != tcs[j].count {
			return tcs[i].count > tcs[j].count
		}
		return tcs[i].name < tcs[j].name
	})
	parts := make([]string, len(tcs))
	for i, t := range tcs {
		parts[i] = fmt.Sprintf("%s ×%d", t.name, t.count)
	}
	return "  (" + strings.Join(parts, ", ") + ")"
}
