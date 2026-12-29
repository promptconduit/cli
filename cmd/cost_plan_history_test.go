package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/pflag"
)

// planHistoryFixture isolates the config dir and event log, with $8 of usage
// ten minutes ago and a weekly window that started two days ago.
func planHistoryFixture(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	eventlog.SetDirForTest(dir)
	t.Cleanup(func() { eventlog.SetDirForTest("") })

	now := time.Now()
	at := now.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	line := toolCostLine("claude-code", at, costReq("a", at, true, 8, 10, 10, 80))
	if err := os.WriteFile(eventlog.EventsJSONLPath(), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reset := strings.ToLower(now.AddDate(0, 0, -2).Weekday().String()[:3]) + " 00:00"
	if err := writePlanConfig(planPath(), planConfig{Plan: "pro", WeekReset: reset}); err != nil {
		t.Fatal(err)
	}
}

// runPlanCmd runs `cost plan <args>` through the root command, then resets the
// flags, which cobra otherwise keeps between runs.
func runPlanCmd(t *testing.T, args ...string) string {
	t.Helper()
	out, err := tryPlanCmd(args...)
	if err != nil {
		t.Fatalf("cost plan %v: %v\n%s", args, err, out)
	}
	return out
}

// tryPlanCmd is runPlanCmd for a command that may fail.
func tryPlanCmd(args ...string) (string, error) {
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(append([]string{"cost", "plan"}, args...))
	defer func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		for _, fs := range []*pflag.FlagSet{costPlanCmd.Flags(), costPlanHistoryCmd.Flags(), costPlanBoostCmd.Flags()} {
			fs.VisitAll(func(f *pflag.Flag) {
				_ = f.Value.Set(f.DefValue)
				f.Changed = false
			})
		}
	}()
	err := rootCmd.Execute()
	return out.String(), err
}

func planHistoryJSON(t *testing.T) []calibrationEntry {
	t.Helper()
	var res struct {
		Records []calibrationEntry `json:"records"`
	}
	out := runPlanCmd(t, "history", "--json")
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("history --json: %v\n%s", err, out)
	}
	return res.Records
}

func TestPlanHistoryTwoCalibrationsAndUndo(t *testing.T) {
	planHistoryFixture(t)
	runPlanCmd(t, "--calibrate", "40")
	runPlanCmd(t, "--calibrate", "25")

	got := planHistoryJSON(t)
	if len(got) != 2 {
		t.Fatalf("records = %+v", got)
	}
	for i, want := range []struct{ pct, limit float64 }{{40, 20}, {25, 32}} {
		r := got[i]
		if r.Window != "block" || r.Tool != "claude-code" || r.Percent != want.pct || r.UsedUSD != 8 || r.LimitUSD != want.limit || r.Time == "" {
			t.Errorf("record %d = %+v", i, r)
		}
	}
	if got[0].ChangePercent != nil || got[1].ChangePercent == nil || *got[1].ChangePercent != 60 {
		t.Errorf("changes = %v, %v; want none, 60", got[0].ChangePercent, got[1].ChangePercent)
	}
	if text := runPlanCmd(t, "history"); !strings.Contains(text, "+60.0%") || !strings.Contains(text, planHistoryNote) {
		t.Errorf("text = %s", text)
	}

	runPlanCmd(t, "--calibrate-undo")
	if got = planHistoryJSON(t); len(got) != 1 || got[0].LimitUSD != 20 {
		t.Errorf("after undo = %+v", got)
	}
}

func TestPlanHistoryKeepsWindowsApart(t *testing.T) {
	planHistoryFixture(t)
	runPlanCmd(t, "--calibrate", "40")
	runPlanCmd(t, "--calibrate", "10", "--week")

	got := planHistoryJSON(t)
	if len(got) != 2 || got[1].Window != "week" || got[1].LimitUSD != 80 {
		t.Fatalf("records = %+v", got)
	}
	if got[1].ChangePercent != nil {
		t.Errorf("week compared with block: %v", *got[1].ChangePercent)
	}

	runPlanCmd(t, "--calibrate", "50")
	got = planHistoryJSON(t)
	// Block 20 -> 16, skipping the week record in between.
	if len(got) != 3 || got[2].ChangePercent == nil || *got[2].ChangePercent != -20 {
		t.Errorf("records = %+v", got)
	}
}

func TestPlanHistoryEmpty(t *testing.T) {
	planHistoryFixture(t)
	if out := runPlanCmd(t, "history"); !strings.Contains(out, "--calibrate <percent>") {
		t.Errorf("out = %s", out)
	}
	if got := planHistoryJSON(t); len(got) != 0 {
		t.Errorf("records = %+v", got)
	}
}
