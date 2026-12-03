package cmd

import (
	"fmt"
	"strings"

	"github.com/promptconduit/cli/internal/client"
	"github.com/spf13/cobra"
)

// skillsImpactCmd shows sessions before vs after approved skills, per repo.
var skillsImpactCmd = &cobra.Command{
	Use:   "impact",
	Short: "Compare sessions before and after your approved skills",
	Long: `For each repo, compare your sessions before and after the first approved
skill that applies to it (approval or first use, whichever is earlier):
median turns, tokens and cost per session, tool-error rate, how often
the skill was invoked since adoption, and an estimated saving per month.

It is a correlation, not proof: sample sizes are shown, a repo needs
enough sessions on each side before it gets an estimate, and a skill
nobody invoked gets no estimate at all.`,
	RunE: runSkillsImpact,
}

func init() {
	skillsImpactCmd.Flags().StringP("format", "f", "text", "Output format (text, json)")
	skillsCmd.AddCommand(skillsImpactCmd)
}

func runSkillsImpact(cmd *cobra.Command, args []string) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return fmt.Errorf("API key not configured. Run: promptconduit login")
	}
	resp := client.NewClient(cfg, Version).GetSkillsImpact()
	if !resp.Success {
		return fmt.Errorf("failed to get skills impact: %s", resp.Error)
	}
	if format, _ := cmd.Flags().GetString("format"); format == "json" {
		return outputJSON(resp.Data)
	}
	fmt.Print(formatSkillsImpact(resp.Data))
	return nil
}

func formatSkillsImpact(data map[string]interface{}) string {
	var b strings.Builder
	b.WriteString("Skills impact\n")
	b.WriteString(strings.Repeat("=", 60) + "\n\n")

	repos, _ := data["repos"].([]interface{})
	if len(repos) == 0 {
		b.WriteString("No repo has sessions within 60 days of an approved skill's adoption yet: nothing to compare.\n")
		return b.String()
	}

	if v, ok := data["estimated_monthly_savings_usd"].(float64); ok {
		if v >= 0 {
			fmt.Fprintf(&b, "Estimated savings: $%.2f/month\n\n", v)
		} else {
			fmt.Fprintf(&b, "Estimated extra cost: $%.2f/month\n\n", -v)
		}
	} else {
		b.WriteString("Estimated savings: not enough data yet\n\n")
	}

	for _, r := range repos {
		repo, _ := r.(map[string]interface{})
		before, _ := repo["before"].(map[string]interface{})
		after, _ := repo["after"].(map[string]interface{})
		adopted, _ := repo["adopted_at"].(string)
		if len(adopted) > 10 {
			adopted = adopted[:10]
		}
		fmt.Fprintf(&b, "%s (since %s, %v before / %v after sessions, %s)\n", repo["repo_name"], adopted, impactInt(before["sessions"]), impactInt(after["sessions"]), usesLabel(repo["invocations"]))
		enough, _ := repo["enough_data"].(bool)
		if never, _ := repo["never_invoked"].(bool); never || !enough {
			fmt.Fprintf(&b, "  %v\n\n", repo["note"])
			continue
		}
		fmt.Fprintf(&b, "  cost/session  %s -> %s\n", usdOrDash(before["median_cost_usd"]), usdOrDash(after["median_cost_usd"]))
		fmt.Fprintf(&b, "  turns         %s -> %s\n", numOrDash(before["median_turns"]), numOrDash(after["median_turns"]))
		fmt.Fprintf(&b, "  tokens        %s -> %s\n", numOrDash(before["median_tokens"]), numOrDash(after["median_tokens"]))
		fmt.Fprintf(&b, "  tool errors   %s -> %s\n", pctOrDash(before["tool_error_rate"]), pctOrDash(after["tool_error_rate"]))
		fmt.Fprintf(&b, "  est./month    %s\n\n", usdOrDash(repo["estimated_monthly_savings_usd"]))
	}
	if skills, _ := data["skills"].([]interface{}); len(skills) > 0 {
		b.WriteString("Uses since adoption\n")
		for _, s := range skills {
			skill, _ := s.(map[string]interface{})
			line := fmt.Sprintf("  %v  %s", skill["name"], usesLabel(skill["invocations"]))
			if never, _ := skill["never_invoked"].(bool); never {
				line += " (never invoked: no savings estimate)"
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}
	if caveat, ok := data["caveat"].(string); ok {
		b.WriteString(caveat + "\n")
	}
	return b.String()
}

// usesLabel renders an invocation count; "uses ?" when the API predates the field.
func usesLabel(v interface{}) string {
	f, ok := v.(float64)
	switch {
	case !ok:
		return "uses ?"
	case f == 1:
		return "1 use"
	default:
		return fmt.Sprintf("%d uses", int(f))
	}
}

func impactInt(v interface{}) interface{} {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return v
}

func usdOrDash(v interface{}) string {
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("$%.2f", f)
	}
	return "-"
}

func numOrDash(v interface{}) string {
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", f)
	}
	return "-"
}

func pctOrDash(v interface{}) string {
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.1f%%", f*100)
	}
	return "-"
}
