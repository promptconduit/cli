package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
)

// retirementFixture writes a one-request event log for model into a temp HOME.
func retirementFixture(t *testing.T, model string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ts := time.Now().Add(-time.Second).Format(time.RFC3339Nano)
	req := strings.Replace(costReq("r1", ts, true, 1.5, 100, 50, 0), `{`, `{"model":"`+model+`",`, 1)
	path := eventlog.EventsJSONLPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(costLine(ts, req)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// historyOutput runs `cost history` over the fixture log.
func historyOutput(t *testing.T, asJSON bool) string {
	t.Helper()
	oldDays, oldHourly, oldBy, oldJSON, oldCompare, oldAnomalies := costDays, costHourly, costBy, costJSON, costCompare, costAnomalies
	t.Cleanup(func() {
		costDays, costHourly, costBy, costJSON, costCompare, costAnomalies = oldDays, oldHourly, oldBy, oldJSON, oldCompare, oldAnomalies
	})
	costDays, costHourly, costBy, costJSON, costCompare, costAnomalies = 7, false, "", asJSON, false, false
	var buf bytes.Buffer
	costHistoryCmd.SetOut(&buf)
	t.Cleanup(func() { costHistoryCmd.SetOut(nil) })
	if err := runCostHistory(costHistoryCmd, nil); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func setRetirementClock(t *testing.T, date string) {
	t.Helper()
	now, err := time.Parse("2006-01-02", date)
	if err != nil {
		t.Fatal(err)
	}
	old := retirementNow
	retirementNow = func() time.Time { return now }
	t.Cleanup(func() { retirementNow = old })
}

func TestCostHistoryWarnsAboutRetiringModel(t *testing.T) {
	retirementFixture(t, "claude-opus-4-1-20250805")
	setRetirementClock(t, "2026-12-24")
	out := historyOutput(t, false)
	if n := strings.Count(out, "Retirement:"); n != 1 {
		t.Fatalf("want one warning line, got %d:\n%s", n, out)
	}
	for _, want := range []string{"Amazon Bedrock on 2027-01-08 (upcoming)", "Google Vertex AI on 2026-09-14 (passed)", "provider-specific"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestCostHistoryNoRetirementWarning(t *testing.T) {
	retirementFixture(t, "claude-opus-4-8")
	if out := historyOutput(t, false); strings.Contains(out, "Retirement:") {
		t.Fatalf("unexpected warning:\n%s", out)
	}
}

func TestCostHistoryJSONRetirements(t *testing.T) {
	retirementFixture(t, "claude-opus-4-1")
	for date, passed := range map[string]bool{"2027-01-07": false, "2027-01-08": true} {
		setRetirementClock(t, date)
		var days []costDay
		if err := json.Unmarshal([]byte(historyOutput(t, true)), &days); err != nil || len(days) != 1 {
			t.Fatalf("days=%v err=%v", days, err)
		}
		want := cost.Retirement{Model: "claude-opus-4-1", Provider: cost.ProviderBedrock, Date: "2027-01-08", Passed: passed}
		if len(days[0].Retirements) != 2 || days[0].Retirements[0] != want {
			t.Errorf("%s: retirements = %+v, want first %+v", date, days[0].Retirements, want)
		}
	}
}

func TestSessionReportRetirements(t *testing.T) {
	setRetirementClock(t, "2026-12-24")
	data, err := json.Marshal(newSessionReport(cost.SessionSummary{
		SessionID: "s1",
		ByModel:   []cost.ModelTotal{{Model: "us.anthropic.claude-opus-4-1-20250805-v1:0"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	// The summary's own fields stay at the top level.
	for _, want := range []string{`"session_id":"s1"`, `"retirements":[{`, `"provider":"Amazon Bedrock"`, `"passed":false`, `"provider_identified":true`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %s in %s", want, data)
		}
	}
	if strings.Contains(string(data), cost.ProviderVertex) {
		t.Errorf("a Bedrock id must not get the Vertex date: %s", data)
	}
}

func TestRetirementTableDoesNotChangeTotals(t *testing.T) {
	retirementFixture(t, "claude-opus-4-1")
	load := func() []costDay {
		days, err := loadCostHistory(7, dayBucket)
		if err != nil || len(days) != 1 {
			t.Fatalf("days=%v err=%v", days, err)
		}
		return days
	}
	with := load()
	old := cost.ModelRetirements
	cost.ModelRetirements = nil
	t.Cleanup(func() { cost.ModelRetirements = old })
	without := load()
	if len(with[0].Retirements) == 0 || len(without[0].Retirements) != 0 {
		t.Fatalf("table swap had no effect: %+v vs %+v", with[0].Retirements, without[0].Retirements)
	}
	with[0].Retirements, without[0].Retirements = nil, nil
	if with[0].CostTotal != 1.5 || !reflect.DeepEqual(with, without) {
		t.Fatalf("totals differ: %+v vs %+v", with, without)
	}
}
