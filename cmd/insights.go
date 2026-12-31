package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/promptconduit/cli/internal/client"
	"github.com/spf13/cobra"
)

var (
	insightsPeriod string
	insightsRepo   string
	insightsFormat string
	insightsLimit  int
)

var insightsCmd = &cobra.Command{
	Use:   "insights",
	Short: "View your AI coding assistant usage insights",
	Long: `View personal analytics and insights about your AI coding assistant usage.

This command shows you:
  - Session counts and activity trends
  - Tool usage patterns and mastery levels
  - Error patterns and areas for improvement
  - Activity streaks and consistency

All data is private to you - compare yourself to your own history, not others.`,
	RunE: runInsights,
}

var insightsToolsCmd = &cobra.Command{
	Use:   "tools",
	Short: "View tool usage breakdown",
	Long:  `See which tools you use most frequently and your success rates.`,
	RunE:  runInsightsTools,
}

var insightsErrorsCmd = &cobra.Command{
	Use:   "errors",
	Short: "View error patterns",
	Long:  `See common error patterns to identify areas for improvement.`,
	RunE:  runInsightsErrors,
}

var insightsSessionsCmd = &cobra.Command{
	Use:   "sessions",
	Short: "List recent sessions",
	Long:  `View your recent AI coding assistant sessions.`,
	RunE:  runInsightsSessions,
}

func init() {
	insightsCmd.PersistentFlags().StringVarP(&insightsPeriod, "period", "p", "7d", "Time period (24h, 7d, 30d, 90d)")
	insightsCmd.PersistentFlags().StringVarP(&insightsRepo, "repo", "r", "", "Filter by repository name")
	insightsCmd.PersistentFlags().StringVarP(&insightsFormat, "format", "f", "text", "Output format (text, json)")

	insightsSessionsCmd.Flags().IntVarP(&insightsLimit, "limit", "l", 10, "Number of sessions to show")

	insightsCmd.AddCommand(insightsToolsCmd)
	insightsCmd.AddCommand(insightsErrorsCmd)
	insightsCmd.AddCommand(insightsSessionsCmd)
}

func runInsights(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	apiClient := client.NewClient(cfg, Version)
	resp := apiClient.GetInsights(insightsPeriod, insightsRepo)

	if !resp.Success {
		return fmt.Errorf("failed to get insights: %s", resp.Error)
	}

	if insightsWantJSON() {
		return outputJSON(resp.Data)
	}

	return writeInsightsSummary(os.Stdout, resp.Data)
}

func runInsightsTools(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	apiClient := client.NewClient(cfg, Version)
	resp := apiClient.GetInsightsTools(insightsPeriod, insightsRepo)

	if !resp.Success {
		return fmt.Errorf("failed to get tool insights: %s", resp.Error)
	}

	if insightsWantJSON() {
		return outputJSON(resp.Data)
	}

	return writeToolsBreakdown(os.Stdout, resp.Data)
}

func runInsightsErrors(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	apiClient := client.NewClient(cfg, Version)
	resp := apiClient.GetInsightsErrors(insightsPeriod, insightsRepo)

	if !resp.Success {
		return fmt.Errorf("failed to get error insights: %s", resp.Error)
	}

	if insightsWantJSON() {
		return outputJSON(resp.Data)
	}

	return writeErrorPatterns(os.Stdout, resp.Data)
}

func runInsightsSessions(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}

	apiClient := client.NewClient(cfg, Version)
	resp := apiClient.GetSessions(insightsLimit, insightsRepo)

	if !resp.Success {
		return fmt.Errorf("failed to get sessions: %s", resp.Error)
	}

	if insightsWantJSON() {
		return outputJSON(resp.Data)
	}

	return writeSessionsList(os.Stdout, resp.Data)
}

func outputJSON(data map[string]interface{}) error {
	return printMemoryJSON(os.Stdout, data)
}

// The writers below read the field names the API sends (the same ones --json
// prints). insights_test.go pins them against full response bodies.

func writeInsightsSummary(out io.Writer, data map[string]interface{}) error {
	period, _ := data["period"].(map[string]interface{})
	summary, _ := data["summary"].(map[string]interface{})
	streak, _ := summary["streak"].(map[string]interface{})
	tokens, _ := data["token_usage"].(map[string]interface{})
	comparison, _ := data["comparison"].(map[string]interface{})
	previous, _ := comparison["previous_period"].(map[string]interface{})

	writeInsightsTitle(out, "Your AI Coding Insights")
	_, _ = fmt.Fprintf(out, "Period: %s to %s (%s)\n\n",
		jsonStr(period["start"]), jsonStr(period["end"]), fmtPlural(jsonNum(period["days"]), "day"))

	_, _ = fmt.Fprintln(out, "Summary")
	_, _ = fmt.Fprintln(out, strings.Repeat("-", 30))
	_, _ = fmt.Fprintf(out, "  Sessions:          %s\n", fmtCount(jsonNum(summary["sessions"])))
	_, _ = fmt.Fprintf(out, "  Prompts:           %s\n", fmtCount(jsonNum(summary["prompts"])))
	_, _ = fmt.Fprintf(out, "  Tool Calls:        %s\n", fmtCount(jsonNum(summary["tool_invocations"])))
	_, _ = fmt.Fprintf(out, "  Tool Success:      %s\n", fmtRate(summary["tool_success_rate"]))
	_, _ = fmt.Fprintf(out, "  Tokens:            %s\n", fmtCount(jsonNum(tokens["total"])))
	_, _ = fmt.Fprintf(out, "  Cache Hit Rate:    %s\n", fmtRate(tokens["cache_hit_rate"]))
	_, _ = fmt.Fprintf(out, "  Active Days:       %s\n", fmtCount(jsonNum(summary["active_days"])))
	_, _ = fmt.Fprintf(out, "  Current Streak:    %s\n", fmtPlural(jsonNum(streak["current"]), "day"))
	_, _ = fmt.Fprintf(out, "  Longest Streak:    %s\n\n", fmtPlural(jsonNum(streak["best"]), "day"))

	_, _ = fmt.Fprintln(out, "vs Previous Period")
	_, _ = fmt.Fprintln(out, strings.Repeat("-", 30))
	for _, row := range []struct {
		label            string
		change, previous interface{}
	}{
		{"Sessions:", summary["sessions_change"], previous["sessions"]},
		{"Prompts:", summary["prompts_change"], previous["prompts"]},
		{"Tokens:", tokens["total_change"], previous["total_tokens"]},
	} {
		_, _ = fmt.Fprintf(out, "  %-10s %s (was %s)\n", row.label, formatChange(jsonNum(row.change)), fmtCount(jsonNum(row.previous)))
	}

	_, _ = fmt.Fprintln(out, "\nRun 'promptconduit insights tools' for detailed tool breakdown")
	_, _ = fmt.Fprintln(out, "Run 'promptconduit insights errors' to see error patterns")
	_, _ = fmt.Fprintln(out, "Run 'promptconduit insights sessions' to see recent sessions")
	return nil
}

func writeToolsBreakdown(out io.Writer, data map[string]interface{}) error {
	writeInsightsTitle(out, "Tool Usage Breakdown")

	tools, _ := data["tools"].([]interface{})
	if len(tools) == 0 {
		_, _ = fmt.Fprintln(out, "No tool usage data found for this period.")
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "Uses\tShare\tSuccess\tLevel\tTool")
	for _, t := range tools { // names last: MCP tool names are long
		tool, _ := t.(map[string]interface{})
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			fmtCount(jsonNum(tool["invocations"])), fmtRate(tool["share"]), fmtRate(tool["success_rate"]),
			strings.ReplaceAll(jsonStr(tool["mastery_level"]), "_", " "), jsonStr(tool["name"]))
	}
	return w.Flush()
}

func writeErrorPatterns(out io.Writer, data map[string]interface{}) error {
	writeInsightsTitle(out, "Error Patterns")

	tools, _ := data["by_tool"].([]interface{})
	if len(tools) == 0 {
		_, _ = fmt.Fprintln(out, "No failed tool calls found.")
		return nil
	}
	summary, _ := data["summary"].(map[string]interface{})
	_, _ = fmt.Fprintf(out, "Failed tool calls: %s (%s of calls)\n\n",
		fmtCount(jsonNum(summary["total_failures"])), fmtRate(summary["failure_rate"]))

	for _, t := range tools {
		tool, _ := t.(map[string]interface{})
		_, _ = fmt.Fprintf(out, "%s: %s failed\n", jsonStr(tool["tool"]), fmtCount(jsonNum(tool["failures"])))
		patterns, _ := tool["errors"].([]interface{})
		for _, p := range patterns {
			pattern, _ := p.(map[string]interface{})
			_, _ = fmt.Fprintf(out, "  %5s  %s\n", fmtCount(jsonNum(pattern["count"])), jsonStr(pattern["pattern"]))
		}
		_, _ = fmt.Fprintln(out)
	}
	return nil
}

func writeSessionsList(out io.Writer, data map[string]interface{}) error {
	writeInsightsTitle(out, "Recent Sessions")

	sessions, _ := data["sessions"].([]interface{})
	if len(sessions) == 0 {
		_, _ = fmt.Fprintln(out, "No sessions found.")
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, s := range sessions {
		session, _ := s.(map[string]interface{})
		id := jsonStr(session["id"])
		if len(id) > 8 {
			id = id[:8]
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			id, jsonStr(session["tool"]), orUnknown(jsonStr(session["repo_name"]), "(no repo)"),
			fmtPlural(jsonNum(session["prompts"]), "prompt"),
			fmtPlural(jsonNum(session["tool_invocations"]), "tool call"),
			formatTimestamp(jsonStr(session["started_at"])))
	}
	if err := w.Flush(); err != nil {
		return err
	}

	pagination, _ := data["pagination"].(map[string]interface{})
	_, _ = fmt.Fprintf(out, "\nShowing %d of %s total sessions\n", len(sessions), fmtCount(jsonNum(pagination["total"])))
	return nil
}

func writeInsightsTitle(out io.Writer, title string) {
	_, _ = fmt.Fprintf(out, "%s\n%s\n\n", title, strings.Repeat("=", 50))
}

// fmtRate formats a 0-1 rate as a percentage: 0.9723 → 97.2%.
func fmtRate(v interface{}) string {
	return fmt.Sprintf("%.1f%%", jsonNum(v)*100)
}

func formatChange(change float64) string {
	if change > 0 {
		return fmt.Sprintf("+%.0f%% increase", change*100)
	} else if change < 0 {
		return fmt.Sprintf("%.0f%% decrease", change*100)
	}
	return "No change"
}

func formatTimestamp(ts string) string {
	if ts == "" {
		return "-"
	}
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}
