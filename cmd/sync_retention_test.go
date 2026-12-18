package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func retentionHome(t *testing.T, ageDays int) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".claude", "projects", "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "s1.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := time.Now().AddDate(0, 0, -ageDays)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func TestSyncDryRunJSONReportsAtRisk(t *testing.T) {
	retentionHome(t, 26) // cleanupPeriodDays unset: 30-day default
	syncDryRun, syncJSON = true, true
	t.Cleanup(func() { syncDryRun, syncJSON = false, false })

	var out bytes.Buffer
	syncCmd.SetOut(&out)
	if err := runSync(syncCmd, nil); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	if got["at_risk_count"] != float64(1) || got["cleanup_period_days"] != float64(30) || got["oldest_date"] == "" {
		t.Fatalf("unexpected report: %v", got)
	}
}

func TestSessionsWarnsOnlyWhenAtRisk(t *testing.T) {
	retentionHome(t, 26)
	if w := claudeRetentionReport().Warning(); !strings.Contains(w, "1 unsynced Claude Code transcript is within 7 days") || !strings.Contains(w, "promptconduit sync") {
		t.Fatalf("warning = %q", w)
	}
	retentionHome(t, 2)
	if w := claudeRetentionReport().Warning(); w != "" {
		t.Fatalf("expected no warning, got %q", w)
	}
}
