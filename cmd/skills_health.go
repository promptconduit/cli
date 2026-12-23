package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/promptconduit/cli/internal/client"
	"github.com/spf13/cobra"
)

// Skill health: the service re-checks approved skills daily and flags the
// ones that may be outdated (unused, failing, a command they name now fails
// or is gone, or the patterns they replaced were voted not helpful). Each
// skill in GET /v1/skills carries `health` (null until checked):
//
//	{"status": "ok"|"outdated", "reasons": [{"flag", "detail", "command"?, "error"?, "at"?}],
//	 "checked_at": ISO|null, "snoozed_until": ISO|null}
//
// The owner's choice is update (edit or regenerate it) or retire (archive);
// "keep" hides the flags for 30 days.

// skillHealthReasons returns a skill's health reasons when it is flagged
// outdated, or nil.
func skillHealthReasons(skill map[string]interface{}) []map[string]interface{} {
	h, _ := skill["health"].(map[string]interface{})
	if h == nil {
		return nil
	}
	if status, _ := h["status"].(string); status != "outdated" {
		return nil
	}
	list, _ := h["reasons"].([]interface{})
	out := make([]map[string]interface{}, 0, len(list))
	for _, raw := range list {
		r, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if d, _ := r["detail"].(string); d == "" {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// skillOutdated reports whether a skill is flagged "may be outdated".
func skillOutdated(skill map[string]interface{}) bool {
	return skillHealthReasons(skill) != nil
}

// filterOutdated mutates the response data in place to keep only skills
// flagged outdated. The service has no health filter, so it's a client pass.
func filterOutdated(data map[string]interface{}) {
	list, ok := data["skills"].([]interface{})
	if !ok {
		return
	}
	kept := make([]interface{}, 0, len(list))
	for _, s := range list {
		if m, ok := s.(map[string]interface{}); ok && skillOutdated(m) {
			kept = append(kept, s)
		}
	}
	data["skills"] = kept
	data["total"] = float64(len(kept))
}

// printSkillHealth prints the "may be outdated" note for a flagged skill and
// reports whether it printed anything.
func printSkillHealth(skill map[string]interface{}, indent string) bool {
	reasons := skillHealthReasons(skill)
	if reasons == nil {
		return false
	}
	h, _ := skill["health"].(map[string]interface{})
	head := "May be outdated: update or retire?"
	if checked, _ := h["checked_at"].(string); checked != "" {
		head += " (checked " + shortDate(checked) + ")"
	}
	fmt.Printf("%s%s\n", indent, head)
	for _, r := range reasons {
		detail, _ := r["detail"].(string)
		fmt.Printf("%s  • %s\n", indent, truncateString(detail, 110))
		if msg, _ := r["error"].(string); msg != "" {
			fmt.Printf("%s    error: %s\n", indent, truncateString(msg, 90))
		}
	}
	name, _ := skill["name"].(string)
	if name == "" {
		name, _ = skill["id"].(string)
	}
	fmt.Printf("%s  Retire: promptconduit skills retire %s   Keep: promptconduit skills keep %s\n", indent, name, name)
	return true
}

// ============================================================================
// retire / keep
// ============================================================================

var skillsRetireCmd = &cobra.Command{
	Use:   "retire [name|uuid]",
	Short: "Archive a skill on the platform (for one that may be outdated)",
	Long: `Archive a skill so it leaves your skill lists. Use it for a skill flagged
"may be outdated" that you no longer want. Copies installed on this machine
are removed too, except a SKILL.md you edited.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillHealthAction(args[0], true)
	},
}

var skillsKeepCmd = &cobra.Command{
	Use:   "keep [name|uuid]",
	Short: `Keep a skill flagged "may be outdated" (hides the flags for 30 days)`,
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillHealthAction(args[0], false)
	},
}

func init() {
	skillsCmd.AddCommand(skillsRetireCmd)
	skillsCmd.AddCommand(skillsKeepCmd)
}

func runSkillHealthAction(identifier string, retire bool) error {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return errors.New(`API key not configured. Run: promptconduit login`)
	}
	apiClient := client.NewClient(cfg, Version)
	skill, err := resolveSkill(apiClient, identifier)
	if err != nil {
		return err
	}
	id, _ := skill["id"].(string)
	if id == "" {
		return fmt.Errorf("skill %q has no id", identifier)
	}
	resp, verb, done := skillHealthAction(apiClient, id, retire)
	if !resp.Success {
		return fmt.Errorf("%s %s: %s", verb, identifier, resp.Error)
	}
	name, _ := skill["name"].(string)
	if name == "" {
		name = identifier
	}
	fmt.Printf("%s %s\n", done, name)
	if retire {
		reportRemovedSkill(os.Stdout, id)
	}
	return nil
}

// skillHealthAction runs retire or keep for a resolved skill id.
func skillHealthAction(c *client.Client, id string, retire bool) (resp *client.APIResponse, verb, done string) {
	if retire {
		return c.RetireSkill(id), "retire", "retired"
	}
	return c.KeepSkill(id), "keep", "kept (flags hidden for 30 days)"
}
