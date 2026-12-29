package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/git"
	"github.com/spf13/cobra"
)

// The links a report ends with. The campaign tells the site which line was
// followed; the CLI itself records nothing.
const (
	reportProURL  = "https://promptconduit.dev/pricing?utm_source=cli&utm_campaign=report-pro"
	reportTeamURL = "https://promptconduit.dev/pricing?utm_source=cli&utm_campaign=report-team"
)

// reportMaxRows caps the model and repo tables; --json has every row.
const reportMaxRows = 10

type reportRow struct {
	Name     string  `json:"name"`
	USD      float64 `json:"usd"`
	Requests int     `json:"requests"`
	Tokens   int64   `json:"tokens"`
	// Unpriced counts requests on models missing from the rate table: their
	// tokens count, their cost doesn't.
	Unpriced int `json:"unpriced_requests"`
}

type costReport struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Days     int    `json:"window_days"`
	Sessions int    `json:"sessions"`
	reportRow
	ByDay   []reportRow `json:"by_day"`
	ByModel []reportRow `json:"by_model"`
	ByRepo  []reportRow `json:"by_repo"`
	// FallbackModels maps each model priced at another model's rates to it.
	FallbackModels map[string]string `json:"fallback_models,omitempty"`
	// Unreadable counts transcripts that couldn't be read to the end.
	Unreadable int `json:"unreadable_transcripts"`
}

func (r *reportRow) add(q cost.ScannedRequest) {
	r.Requests++
	r.Tokens += tokenTotal(q.Tokens)
	if q.Priced {
		r.USD += q.USD
	} else {
		r.Unpriced++
	}
}

func tokenTotal(t cost.Tokens) int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// reportStart is local midnight of the first of `days` days ending today.
func reportStart(now time.Time, days int) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(days - 1))
}

// buildCostReport groups requests by local day, model and repo. repoOf names
// the repo of a working directory; it is called once per directory.
func buildCostReport(reqs []cost.ScannedRequest, now time.Time, days int, repoOf func(string) string) costReport {
	rep := costReport{
		From: reportStart(now, days).Format("2006-01-02"),
		To:   now.Format("2006-01-02"),
		Days: days, FallbackModels: map[string]string{},
	}
	rep.Name = "total"
	byDay, byModel, byRepo := map[string]*reportRow{}, map[string]*reportRow{}, map[string]*reportRow{}
	sessions, repos := map[string]bool{}, map[string]string{}
	add := func(rows map[string]*reportRow, name string, q cost.ScannedRequest) {
		if rows[name] == nil {
			rows[name] = &reportRow{Name: name}
		}
		rows[name].add(q)
	}
	for _, q := range reqs {
		if q.Time.After(now) {
			continue
		}
		repo, ok := repos[q.Cwd]
		if !ok {
			repo = repoOf(q.Cwd)
			repos[q.Cwd] = repo
		}
		model := q.Model
		if model == "" {
			model = "unknown"
		}
		rep.add(q)
		sessions[q.SessionID] = true
		add(byDay, q.Time.In(now.Location()).Format("2006-01-02"), q)
		add(byModel, model, q)
		add(byRepo, repo, q)
		if q.PricedAs != "" {
			rep.FallbackModels[model] = q.PricedAs
		}
	}
	rep.Sessions = len(sessions)
	rep.ByDay = reportRows(byDay, func(a, b reportRow) bool { return a.Name > b.Name })
	bySpend := func(a, b reportRow) bool {
		if a.USD != b.USD {
			return a.USD > b.USD
		}
		if a.Tokens != b.Tokens {
			return a.Tokens > b.Tokens
		}
		return a.Name < b.Name
	}
	rep.ByModel = reportRows(byModel, bySpend)
	rep.ByRepo = reportRows(byRepo, bySpend)
	return rep
}

func reportRows(m map[string]*reportRow, less func(a, b reportRow) bool) []reportRow {
	out := make([]reportRow, 0, len(m))
	for _, r := range m {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out
}

// loadCostReport reads this machine's Claude Code transcripts. Local only.
func loadCostReport(days int) (costReport, error) {
	table, err := cost.LoadPriceTable()
	if err != nil {
		return costReport{}, fmt.Errorf("load pricing table: %w", err)
	}
	now := time.Now()
	reqs, _, unreadable, err := cost.ScanTranscripts(table, reportStart(now, days))
	if err != nil {
		return costReport{}, fmt.Errorf("read Claude Code transcripts: %w", err)
	}
	rep := buildCostReport(reqs, now, days, git.RepoLabel)
	rep.Unreadable = unreadable
	return rep, nil
}

var (
	reportDays int
	reportJSON bool
)

var reportCmd = &cobra.Command{
	Use:   "report",
	Short: "What Claude Code cost you, by day, model and repo (100% local)",
	Long: `Print what Claude Code cost over the last --days days, by day, model and repo.

It reads the transcripts Claude Code already keeps in ~/.claude/projects,
subagents included, so it works without hooks, setup or an account. It makes no
network request and sends no telemetry.

Amounts are USD at API list rates. On a Pro or Max plan they show what the same
usage would cost on the API, not what you pay. Claude Code deletes transcripts
after 30 days unless you raise cleanupPeriodDays in its settings, so a longer
window may find nothing older.

To run it without installing the CLI:
  curl -fsSL https://promptconduit.dev/report | bash`,
	Example: `  promptconduit report
  promptconduit report --days 7
  promptconduit report --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if reportDays < 1 || reportDays > maxCostDays {
			return fmt.Errorf("--days must be between 1 and %d, got %d", maxCostDays, reportDays)
		}
		rep, err := loadCostReport(reportDays)
		if err != nil {
			return err
		}
		if reportJSON {
			return printMemoryJSON(cmd.OutOrStdout(), rep)
		}
		renderCostReport(cmd.OutOrStdout(), rep)
		return nil
	},
}

func init() {
	reportCmd.Flags().IntVar(&reportDays, "days", 30, fmt.Sprintf("number of local days to include (1-%d)", maxCostDays))
	reportCmd.Flags().BoolVar(&reportJSON, "json", false, "emit JSON instead of tables")
}

func renderCostReport(out io.Writer, rep costReport) {
	p := func(format string, a ...interface{}) { _, _ = fmt.Fprintf(out, format, a...) }
	if rep.Requests == 0 {
		p("No Claude Code usage found in ~/.claude/projects for the last %d day(s).\n", rep.Days)
		p("Use Claude Code on this machine, then run the report again.\n")
		if rep.Unreadable > 0 {
			p("%d transcript(s) couldn't be read.\n", rep.Unreadable)
		}
		return
	}
	p("Claude Code cost, %s to %s\n\n", rep.From, rep.To)
	p("  Total  $%s   %s sessions, %s requests, %s tokens\n",
		dollars(rep.USD), groupThousands(int64(rep.Sessions)), groupThousands(int64(rep.Requests)), humanCount(rep.Tokens))

	table := func(title string, rows []reportRow, limit int) {
		p("\n  %-34s %12s %7s %10s %9s\n", title, "COST (USD)", "SHARE", "REQUESTS", "TOKENS")
		shown := rows
		if limit > 0 && len(rows) > limit {
			shown = rows[:limit]
		}
		line := func(r reportRow) {
			usd, share := dollars(r.USD), "-"
			if rep.USD > 0 {
				share = fmt.Sprintf("%.1f%%", r.USD/rep.USD*100)
			}
			if r.Unpriced == r.Requests {
				usd, share = "unpriced", "-"
			}
			p("  %-34s %12s %7s %10s %9s\n", clip(r.Name, 34), usd, share, groupThousands(int64(r.Requests)), humanCount(r.Tokens))
		}
		for _, r := range shown {
			line(r)
		}
		if rest := rows[len(shown):]; len(rest) > 0 {
			other := reportRow{Name: fmt.Sprintf("%d more (see --json)", len(rest))}
			for _, r := range rest {
				other.USD += r.USD
				other.Requests += r.Requests
				other.Tokens += r.Tokens
				other.Unpriced += r.Unpriced
			}
			line(other)
		}
	}
	table("BY MODEL", rep.ByModel, reportMaxRows)
	table("BY REPO", rep.ByRepo, reportMaxRows)
	table("BY DAY", rep.ByDay, 0)

	p("\nAPI list rates. On a Pro or Max plan, this is what the same usage would cost on the API, not your bill.\n")
	if rep.Unpriced > 0 {
		p("%s request(s) used a model with no known price, so the total is a lower bound.\n", groupThousands(int64(rep.Unpriced)))
	}
	models := make([]string, 0, len(rep.FallbackModels))
	for m := range rep.FallbackModels {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		p("%s has no price of its own yet, so it uses the rates of %s.\n", m, rep.FallbackModels[m])
	}
	if rep.Unreadable > 0 {
		p("%d transcript(s) couldn't be read to the end, so some usage may be missing.\n", rep.Unreadable)
	}
	p("Read from this machine. Nothing was uploaded.\n\n")
	p("Pro   $10/month: 90 days of your cost history and trends, synced to an account.\n      %s\n", reportProURL)
	p("Team  $99/month for up to 15 people: spend by member, repo and pull request.\n      %s\n", reportTeamURL)
}

// dollars formats an amount with two decimals and thousands separators.
func dollars(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	for i := len(s) - 6; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// clip shortens s to n characters, keeping its end: the repo name.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n+1:])
}

func toolCostReport(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Days int `json:"days"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Days == 0 {
		a.Days = 30
	}
	if a.Days < 1 || a.Days > maxCostDays {
		return nil, fmt.Errorf("days must be between 1 and %d", maxCostDays)
	}
	return loadCostReport(a.Days)
}
