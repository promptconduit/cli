package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/report"
)

func reportFixture() report.Report {
	return report.Report{
		From: "2026-12-23", To: "2026-12-29", Days: 7, Sessions: 2,
		Row:            report.Row{Name: "total", USD: 1234.5, Requests: 3, Tokens: 3000, Unpriced: 1},
		ByModel:        []report.Row{{Name: "opus", USD: 1200, Requests: 1}, {Name: "haiku", USD: 34.5, Requests: 1}, {Name: "mystery", Requests: 1, Unpriced: 1}},
		FallbackModels: map[string]string{"haiku": "haiku-old"},
		Findings: []report.Finding{
			{USD: 300, Title: "First"}, {USD: 200, Title: "Second"}, {USD: 100, Title: "Third"}, {USD: 50, Title: "Fourth"},
		},
	}
}

func TestRenderCostReport(t *testing.T) {
	var b bytes.Buffer
	renderCostReport(&b, reportFixture())
	for _, want := range []string{
		"$1,234.50", "2 sessions, 3 requests", "97.2%", "unpriced", "lower bound", "rates of haiku-old",
		"$300.00  First", "Third", "promptconduit report --html --days 7", "not your bill", "Nothing was uploaded", reportProURL, reportTeamURL,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}

	if strings.Contains(b.String(), "Fourth") {
		t.Error("the terminal shows the top three findings only")
	}

	b.Reset()
	renderCostReport(&b, report.Report{Days: 30})
	if !strings.Contains(b.String(), "No Claude Code usage found") || strings.Contains(b.String(), "Pro") {
		t.Errorf("empty report:\n%s", b.String())
	}
}

// claudeHome is a home directory with one Claude Code session in it.
func claudeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".claude", "projects", "-w-a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	lines := `{"type":"user","uuid":"u1","promptId":"p1","sessionId":"s1","timestamp":"` + now + `","cwd":"/nowhere/shop","message":{"content":"Fix the cart"}}` + "\n" +
		`{"type":"assistant","requestId":"r1","sessionId":"s1","timestamp":"` + now +
		`","cwd":"/nowhere/shop","message":{"model":"claude-sonnet-4-5","usage":{"input_tokens":1000,"output_tokens":1000}}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// The report promises no account, no upload and nothing left behind.
func TestReportStaysQuietAndLocal(t *testing.T) {
	if !skipUpdateCheckFor(reportCmd) {
		t.Error("report must skip the update check, rate-card download, hook migration and telemetry ping")
	}
	home := claudeHome(t)

	r := callTool(t, "cost_report", `{}`)
	var got report.Report
	if err := json.Unmarshal([]byte(toolText(r)), &got); err != nil || r["isError"] == true {
		t.Fatalf("cost_report = %v (%v)", r, err)
	}
	if got.Requests != 1 || got.USD <= 0 || len(got.ByRepo) != 1 || got.ByRepo[0].Name != "shop" || len(got.TopPrompts) != 1 || got.TopPrompts[0].Text != "Fix the cart" {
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

func TestReportPage(t *testing.T) {
	home := claudeHome(t)
	r := callTool(t, "cost_report_page", `{"days":7}`)
	var got struct {
		Path            string `json:"path"`
		ContainsPrompts bool   `json:"contains_prompts"`
	}
	if err := json.Unmarshal([]byte(toolText(r)), &got); err != nil || r["isError"] == true {
		t.Fatalf("cost_report_page = %v (%v)", r, err)
	}
	if filepath.Dir(got.Path) != filepath.Join(home, ".promptconduit", "reports") || !got.ContainsPrompts {
		t.Errorf("got %+v", got)
	}
	page, err := os.ReadFile(got.Path)
	if err != nil || !strings.Contains(string(page), "Fix the cart") {
		t.Fatalf("page is missing or has no prompt (%v)", err)
	}
	if info, err := os.Stat(got.Path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("only the user may read the page: %v %v", info.Mode(), err)
	}

	r = callTool(t, "cost_report_page", `{"days":7,"no_prompts":true}`)
	page, err = os.ReadFile(got.Path)
	if err != nil || r["isError"] == true || strings.Contains(string(page), "Fix the cart") {
		t.Errorf("no_prompts left a prompt in the page (%v)", err)
	}
}

func TestReportFlagsThatNeedHTML(t *testing.T) {
	for _, set := range []func(){
		func() { reportJSON, reportHTML = true, true },
		func() { reportOutput = "x.html" },
		func() { reportNoOpen = true },
	} {
		reportDays = 30
		set()
		err := reportCmd.RunE(reportCmd, nil)
		reportJSON, reportHTML, reportOutput, reportNoOpen = false, false, "", false
		if err == nil || !strings.Contains(err.Error(), "--html") {
			t.Errorf("err = %v", err)
		}
	}
}
