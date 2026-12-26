package cmd

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestSkipUpdateCheckFor(t *testing.T) {
	// Build a small cobra tree: `promptconduit hook`, `promptconduit upgrade`,
	// `promptconduit config show`.
	root := &cobra.Command{Use: "promptconduit"}
	hook := &cobra.Command{Use: "hook"}
	upgrade := &cobra.Command{Use: "upgrade"}
	config := &cobra.Command{Use: "config"}
	show := &cobra.Command{Use: "show"}
	root.AddCommand(hook, upgrade, config)
	config.AddCommand(show)

	cases := []struct {
		cmd  *cobra.Command
		skip bool
	}{
		{hook, true},
		{upgrade, true},
		{config, false},
		{show, false}, // nested under config — still runs the check
		{root, false},
	}
	t.Setenv("PROMPTCONDUIT_AUTO_UPDATE_CHILD", "")
	for _, c := range cases {
		if got := skipUpdateCheckFor(c.cmd); got != c.skip {
			t.Errorf("skipUpdateCheckFor(%s) = %v, want %v", c.cmd.Use, got, c.skip)
		}
	}

	// Child-subprocess env always skips, even for a foreground subcommand.
	t.Setenv("PROMPTCONDUIT_AUTO_UPDATE_CHILD", "1")
	if !skipUpdateCheckFor(config) {
		t.Error("PROMPTCONDUIT_AUTO_UPDATE_CHILD=1 must force a skip")
	}
}
