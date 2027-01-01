package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/promptconduit/cli/internal/git"
	"github.com/promptconduit/cli/internal/report"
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

// reportMaxFindings is how many findings the terminal shows; the page and
// --json have them all.
const reportMaxFindings = 3

// loadCostReport reads this machine's Claude Code transcripts. Local only.
func loadCostReport(days int, hidePrompts, page bool) (report.Report, error) {
	table, err := cost.LoadPriceTable()
	if err != nil {
		return report.Report{}, fmt.Errorf("load pricing table: %w", err)
	}
	now := time.Now()
	scan, err := cost.ScanTranscripts(table, report.Start(now, days))
	if err != nil {
		return report.Report{}, fmt.Errorf("read Claude Code transcripts: %w", err)
	}
	home, _ := os.UserHomeDir()
	return report.Build(scan, report.Options{
		Now: now, Days: days, Repos: git.RepoLabels, HidePrompts: hidePrompts, Home: home, Table: table, Timeline: page,
	}), nil
}

// writeReportPage saves the report as a page only this user can read, and
// returns its absolute path. An empty path means the reports folder, one file
// per end date and window.
func writeReportPage(rep report.Report, path string) (string, error) {
	page, err := report.Page(rep)
	if err != nil {
		return "", fmt.Errorf("build the page: %w", err)
	}
	if path == "" {
		dir := filepath.Join(eventlog.Dir(), "reports")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("create %s: %w", dir, err)
		}
		path = filepath.Join(dir, fmt.Sprintf("claude-code-%s-%dd.html", rep.To, rep.Days))
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, page, 0o600); err != nil {
		return "", fmt.Errorf("save the page: %w", err)
	}
	return path, nil
}

var (
	reportDays      int
	reportJSON      bool
	reportHTML      bool
	reportOutput    string
	reportNoOpen    bool
	reportNoPrompts bool
)

var reportCmd = &cobra.Command{
	Use:   "report",
	Short: "What Claude Code cost you, where it went and what to change (100% local)",
	Long: `Print what Claude Code cost over the last --days days, by day, model and repo,
and what stands out: expired prompt caches, heavy session starts, subagents on a
premium model.

With --html it makes a page instead and opens it: every day drawn in ten-minute
strokes, the most expensive prompts, and where each dollar went. The page is one
file that loads nothing from the network, saved in ~/.promptconduit/reports. It
holds the start of some of your prompts, with secrets masked where they were
recognized; add --no-prompts for one to share.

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
  promptconduit report --html
  promptconduit report --days 7
  promptconduit report --html --no-prompts -o cost.html
  promptconduit report --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if reportDays < 1 || reportDays > maxCostDays {
			return fmt.Errorf("--days must be between 1 and %d, got %d", maxCostDays, reportDays)
		}
		if reportJSON && reportHTML {
			return fmt.Errorf("--json and --html can't be used together")
		}
		if !reportHTML && (reportOutput != "" || reportNoOpen) {
			return fmt.Errorf("--output and --no-open need --html")
		}
		rep, err := loadCostReport(reportDays, reportNoPrompts, reportHTML)
		if err != nil {
			return err
		}
		if reportHTML && rep.Requests > 0 {
			out := cmd.OutOrStdout()
			path, err := writeReportPage(rep, reportOutput)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "Claude Code cost $%s from %s to %s.\nReport saved to %s\n", report.Dollars(rep.USD), rep.From, rep.To, path)
			if !reportNoOpen && isTerminalWriter(out) {
				if err := openBrowserURL(path); err != nil {
					_, _ = fmt.Fprintln(out, "Couldn't open a browser. Open that file to see it.")
				}
			}
			return nil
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
	reportCmd.Flags().BoolVar(&reportHTML, "html", false, "make a page with charts and open it in the browser")
	reportCmd.Flags().StringVarP(&reportOutput, "output", "o", "", "where to save the page (default: a file in ~/.promptconduit/reports)")
	reportCmd.Flags().BoolVar(&reportNoOpen, "no-open", false, "save the page without opening it")
	reportCmd.Flags().BoolVar(&reportNoPrompts, "no-prompts", false, "leave out what you typed, in --html and --json")
}

func renderCostReport(out io.Writer, rep report.Report) {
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
		report.Dollars(rep.USD), report.Thousands(int64(rep.Sessions)), report.Thousands(int64(rep.Requests)), humanCount(rep.Tokens))

	table := func(title string, rows []report.Row, limit int) {
		p("\n  %-34s %12s %7s %10s %9s\n", title, "COST (USD)", "SHARE", "REQUESTS", "TOKENS")
		shown := rows
		if limit > 0 && len(rows) > limit {
			shown = rows[:limit]
		}
		line := func(r report.Row) {
			usd, share := report.Dollars(r.USD), "-"
			if rep.USD > 0 {
				share = fmt.Sprintf("%.1f%%", r.USD/rep.USD*100)
			}
			if r.Unpriced == r.Requests {
				usd, share = "unpriced", "-"
			}
			p("  %-34s %12s %7s %10s %9s\n", clip(r.Name, 34), usd, share, report.Thousands(int64(r.Requests)), humanCount(r.Tokens))
		}
		for _, r := range shown {
			line(r)
		}
		if rest := rows[len(shown):]; len(rest) > 0 {
			other := report.Row{Name: fmt.Sprintf("%d more (see --json)", len(rest))}
			for _, r := range rest {
				other.USD += r.USD
				other.Requests += r.Requests
				other.Tokens += r.Tokens
				other.Unpriced += r.Unpriced
			}
			line(other)
		}
	}
	if len(rep.Findings) > 0 {
		p("\n  WHAT YOU COULD CHANGE (these overlap, don't add them up)\n")
		for _, f := range rep.Findings[:min(len(rep.Findings), reportMaxFindings)] {
			p("  %12s  %s\n", "$"+report.Dollars(f.USD), f.Title)
		}
		p("  For the reasons, the fixes and the charts: promptconduit report --html --days %d\n", rep.Days)
	}

	table("BY MODEL", rep.ByModel, reportMaxRows)
	table("BY REPO", rep.ByRepo, reportMaxRows)
	table("BY DAY", rep.ByDay, 0)

	p("\nAPI list rates. On a Pro or Max plan, this is what the same usage would cost on the API, not your bill.\n")
	if rep.Unpriced > 0 {
		p("%s request(s) used a model with no known price, so the total is a lower bound.\n", report.Thousands(int64(rep.Unpriced)))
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

// clip shortens s to n characters, keeping its end: the repo name.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n+1:])
}

// Limits on the prompts an agent gets: enough to recognize each one.
const (
	toolPrompts   = 10
	toolPromptMax = 200
)

func toolCostReport(_ context.Context, raw json.RawMessage) (interface{}, error) {
	rep, err := reportForTool(raw, nil)
	if err != nil {
		return nil, err
	}
	rep.TopPrompts = rep.TopPrompts[:min(len(rep.TopPrompts), toolPrompts)]
	for i := range rep.TopPrompts {
		if r := []rune(rep.TopPrompts[i].Text); len(r) > toolPromptMax {
			rep.TopPrompts[i].Text = string(r[:toolPromptMax-1]) + "…"
		}
	}
	return rep, nil
}

func toolCostReportPage(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var hide bool
	rep, err := reportForTool(raw, &hide)
	if err != nil {
		return nil, err
	}
	if rep.Requests == 0 {
		return nil, fmt.Errorf("no Claude Code usage found in the last %d day(s)", rep.Days)
	}
	path, err := writeReportPage(rep, "")
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"path": path, "from": rep.From, "to": rep.To, "usd": rep.USD, "findings": rep.Findings,
		"contains_prompts": !hide,
	}, nil
}

// reportForTool builds the report a tool call asks for. The page tool passes
// hide, which receives the call's no_prompts.
func reportForTool(raw json.RawMessage, hide *bool) (report.Report, error) {
	var a struct {
		Days      int  `json:"days"`
		NoPrompts bool `json:"no_prompts"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return report.Report{}, err
	}
	if hide != nil {
		*hide = a.NoPrompts
	}
	if a.Days == 0 {
		a.Days = 30
	}
	if a.Days < 1 || a.Days > maxCostDays {
		return report.Report{}, fmt.Errorf("days must be between 1 and %d", maxCostDays)
	}
	return loadCostReport(a.Days, a.NoPrompts, hide != nil)
}
