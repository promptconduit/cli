package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

func reportFixture() costReport {
	now := time.Date(2026, 12, 29, 1, 0, 0, 0, time.FixedZone("UTC-5", -5*3600))
	req := func(day int, session, model, cwd string, usd float64, priced bool) cost.ScannedRequest {
		return cost.ScannedRequest{
			// 03:00 UTC is still the previous day at UTC-5.
			Time: time.Date(2026, 12, day, 3, 0, 0, 0, time.UTC), SessionID: session, Model: model, Cwd: cwd,
			USD: usd, Priced: priced, Tokens: cost.Tokens{Input: 1000},
		}
	}
	reqs := []cost.ScannedRequest{
		req(28, "s1", "opus", "/w/a", 1200, true),
		req(28, "s1", "haiku", "/w/a/sub", 34.5, true),
		req(29, "s2", "mystery", "/w/b", 0, false),
		req(30, "s3", "opus", "/w/b", 9, true), // after now
	}
	reqs[1].PricedAs = "haiku-old"
	return buildCostReport(reqs, now, 7, func(cwd string) string { return "acme/" + strings.Split(cwd, "/")[2] })
}

func TestBuildCostReport(t *testing.T) {
	rep := reportFixture()
	if rep.From != "2026-12-23" || rep.To != "2026-12-29" || rep.Sessions != 2 || rep.Requests != 3 || rep.USD != 1234.5 || rep.Unpriced != 1 {
		t.Fatalf("totals = %+v", rep)
	}
	names := func(rows []reportRow) string {
		var n []string
		for _, r := range rows {
			n = append(n, r.Name)
		}
		return strings.Join(n, ",")
	}
	if got := names(rep.ByDay); got != "2026-12-28,2026-12-27" {
		t.Errorf("days = %s", got)
	}
	if got := names(rep.ByModel); got != "opus,haiku,mystery" {
		t.Errorf("models = %s", got)
	}
	if got := names(rep.ByRepo); got != "acme/a,acme/b" {
		t.Errorf("repos = %s", got)
	}
}

func TestRenderCostReport(t *testing.T) {
	var b bytes.Buffer
	renderCostReport(&b, reportFixture())
	for _, want := range []string{
		"$1,234.50", "2 sessions, 3 requests", "97.2%", "unpriced", "lower bound", "rates of haiku-old",
		"not your bill", "Nothing was uploaded", reportProURL, reportTeamURL,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}

	b.Reset()
	renderCostReport(&b, costReport{Days: 30})
	if !strings.Contains(b.String(), "No Claude Code usage found") || strings.Contains(b.String(), "Pro") {
		t.Errorf("empty report:\n%s", b.String())
	}
}

func TestDollars(t *testing.T) {
	for v, want := range map[float64]string{0: "0.00", 999.999: "1,000.00", 1234567.8: "1,234,567.80", 12.3: "12.30"} {
		if got := dollars(v); got != want {
			t.Errorf("dollars(%v) = %q, want %q", v, got, want)
		}
	}
}

// The report promises no account, no upload and nothing left behind.
func TestReportStaysQuietAndLocal(t *testing.T) {
	if !skipUpdateCheckFor(reportCmd) {
		t.Error("report must skip the update check, rate-card download, hook migration and telemetry ping")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".claude", "projects", "-w-a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"assistant","requestId":"r1","sessionId":"s1","timestamp":"` + time.Now().UTC().Format(time.RFC3339) +
		`","cwd":"/nowhere/shop","message":{"model":"claude-sonnet-4-5","usage":{"input_tokens":1000,"output_tokens":1000}}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	r := callTool(t, "cost_report", `{}`)
	var got costReport
	if err := json.Unmarshal([]byte(toolText(r)), &got); err != nil || r["isError"] == true {
		t.Fatalf("cost_report = %v (%v)", r, err)
	}
	if got.Requests != 1 || got.USD <= 0 || len(got.ByRepo) != 1 || got.ByRepo[0].Name != "shop" {
		t.Errorf("cost_report = %+v", got)
	}
	if r := callTool(t, "cost_report", `{"days":0.5}`); r["isError"] != true {
		t.Errorf("bad days accepted: %v", r)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 1 {
		t.Errorf("report left files behind: %v (%v)", entries, err)
	}
}
