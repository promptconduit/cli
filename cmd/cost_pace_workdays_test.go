package cmd

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

const weekdays = "mon,tue,wed,thu,fri"

func workDaysPace(t *testing.T, workDays string, now time.Time) paceReport {
	t.Helper()
	ms := []usageMinute{{Minute: now.Add(-time.Hour).Unix(), Tool: "claude-code", USD: 100}}
	r, err := paceCompute(ms, now, "claude-code",
		planConfig{Plan: "custom", WeekUSD: 700, WeekReset: "mon 00:00", WorkDays: workDays})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func paceOutput(t *testing.T, r paceReport) string {
	t.Helper()
	var b bytes.Buffer
	if err := printMemoryJSON(&b, r); err != nil {
		t.Fatal(err)
	}
	renderPaceHuman(&b, r)
	return b.String()
}

func TestPaceWorkDays(t *testing.T) {
	r := workDaysPace(t, weekdays, paceNow) // Wed: Wed, Thu, Fri left
	if r.WorkDaysLeft == nil || *r.WorkDaysLeft != 3 || r.RemainingUSD != 600 || r.DailyBudgetUSD != 200 {
		t.Fatalf("got %+v", r)
	}
	out := paceOutput(t, r)
	for _, want := range []string{`"work_days"`, `"fri"`, `"work_days_left": 3`, "work days       " + weekdays + " (3 left)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestPaceWorkDaysUnset(t *testing.T) {
	r := workDaysPace(t, "", paceNow)
	if r.WorkDays != nil || r.WorkDaysLeft != nil || r.DailyBudgetUSD != 133.3333 { // 600 / 4.5
		t.Fatalf("got %+v", r)
	}
	if out := paceOutput(t, r); strings.Contains(out, "work_days") || strings.Contains(out, "work days") {
		t.Fatalf("output changed: %s", out)
	}
}

func TestPaceWorkDaysNoneLeft(t *testing.T) {
	sat := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	r := workDaysPace(t, weekdays, sat)
	if r.WorkDaysLeft == nil || *r.WorkDaysLeft != 0 || r.DailyBudgetUSD != 600 {
		t.Fatalf("got %+v", r)
	}
}

func TestCostPlanWorkDays(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetErr(&out)
		rootCmd.SetArgs(append([]string{"cost", "plan"}, args...))
		defer func() {
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
			rootCmd.SetArgs(nil)
			costPlanCmd.Flags().VisitAll(func(f *pflag.Flag) {
				_ = f.Value.Set(f.DefValue)
				f.Changed = false
			})
		}()
		err := rootCmd.Execute()
		return out.String(), err
	}

	out, err := run("max5", "--work-days", "Friday, mon,mon")
	if err != nil || !strings.Contains(out, "Work days: mon,fri") {
		t.Fatalf("%v: %s", err, out)
	}
	before, err := os.ReadFile(planPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"mon,funday", "monkey", "mon,", ""} {
		if _, err := run("pro", "--work-days", bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
		after, _ := os.ReadFile(planPath())
		if !slices.Equal(before, after) {
			t.Fatalf("%q changed plan.json: %s", bad, after)
		}
	}
	if _, err := run("--work-days", weekdays+",sat,sun"); err != nil {
		t.Fatal(err)
	}
	if c := readPlanConfig(planPath()); c.WorkDays != "" || c.Plan != "max5" {
		t.Fatalf("got %+v", c)
	}
}
