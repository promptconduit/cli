package cmd

import (
	"fmt"
	"os"

	"github.com/promptconduit/cli/internal/agentskill"
)

// installAgentSkillFor writes the PromptConduit skill after `install <tool>`
// (Claude Code and Cursor). Best-effort: the hooks are already installed, so
// a failure only prints a line.
func installAgentSkillFor(tool string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	path, changed, err := agentskill.Install(home, tool)
	switch {
	case path == "":
		return
	case err != nil:
		fmt.Printf("• Couldn't write the PromptConduit skill: %v\n\n", err)
	case changed:
		fmt.Println("✓ Installed the PromptConduit skill (memory and cost tools)")
		fmt.Printf("  %s\n\n", path)
	}
}

// removeAgentSkillFor deletes the skill alongside a tool's hooks.
func removeAgentSkillFor(tool string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	removed, err := agentskill.Remove(home, tool)
	switch {
	case err != nil:
		fmt.Printf("• Couldn't remove the PromptConduit skill: %v\n", err)
	case removed:
		fmt.Printf("✓ Removed the PromptConduit skill (%s)\n", agentskill.Path(home, tool))
	}
}

// reconcileAgentSkill runs once after a CLI upgrade: it writes or refreshes
// the skill for every tool whose hooks are installed, so the skill follows
// the binary. Quiet unless it added a skill that wasn't there.
func reconcileAgentSkill(notice func(format string, args ...interface{})) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	for _, tool := range agentskill.Tools() {
		t, ok := mcpTargetFor(tool)
		if !ok || !t.hooksInstalled(home) {
			continue
		}
		existed := fileExists(agentskill.Path(home, tool))
		path, changed, err := agentskill.Install(home, tool)
		if err != nil || !changed || existed {
			continue
		}
		notice("promptconduit: added the PromptConduit skill for %s (%s)\n", t.Label, path)
	}
}
