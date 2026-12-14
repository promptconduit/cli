package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func slCostLine(reqID, ts string, usd float64) string {
	return fmt.Sprintf(`{"captured_at":%q,"enrichments":{"cost":{"requests":[{"request_id":%q,"ts":%q,"model":"m","model_priced":true,"tokens":{},"usd":{"total":%v}}]}}}`+"\n", ts, reqID, ts, usd)
}

func appendLog(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}

func TestTodayCostIncremental(t *testing.T) {
	dir := t.TempDir()
	logPath, cachePath := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "cache.json")
	loc := time.UTC
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, loc)

	if got, err := todayCost(logPath, cachePath, now, loc); err != nil || got != 0 {
		t.Fatalf("missing log: got %v, %v", got, err)
	}

	appendLog(t, logPath, slCostLine("r0", "2026-12-13T23:00:00Z", 5)+ // yesterday
		slCostLine("r1", "2026-12-14T09:00:00Z", 1.5)+
		`{"enrichments":{"env":{}}}`+"\n")
	if got, _ := todayCost(logPath, cachePath, now, loc); got != 1.5 {
		t.Fatalf("first scan: got %v want 1.5", got)
	}

	// Appended later: a duplicate of r1 (not counted again), a new request,
	// and a partial line a hook is still writing.
	appendLog(t, logPath, slCostLine("r1", "2026-12-14T09:00:00Z", 1.5)+slCostLine("r2", "2026-12-14T10:00:00Z", 2)+`{"captured_at":`)
	if got, _ := todayCost(logPath, cachePath, now, loc); got != 3.5 {
		t.Fatalf("incremental: got %v want 3.5", got)
	}
	// Finishing the partial line makes it count.
	appendLog(t, logPath, `"2026-12-14T11:00:00Z","enrichments":{"cost":{"requests":[{"request_id":"r3","ts":"2026-12-14T11:00:00Z","model_priced":true,"usd":{"total":1}}]}}}`+"\n")
	if got, _ := todayCost(logPath, cachePath, now, loc); got != 4.5 {
		t.Fatalf("after completing partial line: got %v want 4.5", got)
	}

	// Next day: the running total resets.
	tomorrow := now.Add(24 * time.Hour)
	appendLog(t, logPath, slCostLine("r4", "2026-12-15T08:00:00Z", 0.25))
	if got, _ := todayCost(logPath, cachePath, tomorrow, loc); got != 0.25 {
		t.Fatalf("new day: got %v want 0.25", got)
	}

	// A prune rewrite makes the file shorter: rescan from the top.
	if err := os.WriteFile(logPath, []byte(slCostLine("r5", "2026-12-15T09:00:00Z", 2)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := todayCost(logPath, cachePath, tomorrow, loc); got != 2 {
		t.Fatalf("after rewrite: got %v want 2", got)
	}
}

func TestFormatStatusline(t *testing.T) {
	s, left, total := 1.24, 412.0, 2000.0
	got := formatStatusline(statuslineFigures{SessionUSD: &s, TodayUSD: 18.9, BudgetLeftUSD: &left, BudgetUSD: &total})
	for _, want := range []string{"session", "today", "left of", "budget"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing %q", got, want)
		}
	}
	if got := formatStatusline(statuslineFigures{TodayUSD: 0}); strings.Contains(got, "session") || strings.Contains(got, "budget") {
		t.Errorf("no session/budget should show today only, got %q", got)
	}
	over := -50.0
	if got := formatStatusline(statuslineFigures{BudgetLeftUSD: &over, BudgetUSD: &total}); !strings.Contains(got, "over") {
		t.Errorf("overspend should say over, got %q", got)
	}
}

func TestOrgWideBudget(t *testing.T) {
	var data map[string]interface{}
	_ = json.Unmarshal([]byte(`{"budgets":[{"scope":"repo","monthlyUsd":100,"spendUsd":90},{"scope":"org","monthlyUsd":2000,"spendUsd":1588}]}`), &data)
	m, s := orgWideBudget(data)
	if m != 2000 || s != 1588 {
		t.Fatalf("got %v %v", m, s)
	}
	if m, s := orgWideBudget(map[string]interface{}{}); m != 0 || s != 0 {
		t.Fatalf("no budgets: got %v %v", m, s)
	}
}

func TestBudgetCacheDue(t *testing.T) {
	now := time.Now()
	if !(budgetCache{}).due(now) {
		t.Error("empty cache should be due")
	}
	if (budgetCache{FetchedAt: now.Add(-time.Minute)}).due(now) {
		t.Error("fresh cache should not be due")
	}
	if (budgetCache{FetchedAt: now.Add(-time.Hour), AttemptedAt: now.Add(-30 * time.Second)}).due(now) {
		t.Error("a just-started attempt should hold off another")
	}
}

func TestInstallStatusline(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"hooks":{"Stop":[]},"statusLine":{"type":"command","command":"my-line.sh"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := installStatusline(path, "/bin/promptconduit statusline", false); err == nil {
		t.Fatal("should refuse to replace someone else's statusline without --force")
	}
	if removed, _ := uninstallStatusline(path); removed {
		t.Fatal("uninstall must not remove someone else's statusline")
	}
	if changed, err := installStatusline(path, "/bin/promptconduit statusline", true); err != nil || !changed {
		t.Fatalf("force install: %v %v", changed, err)
	}
	if changed, err := installStatusline(path, "/bin/promptconduit statusline", false); err != nil || changed {
		t.Fatalf("re-install should be a no-op: %v %v", changed, err)
	}
	if changed, err := installStatusline(path, "/new/promptconduit statusline", false); err != nil || !changed {
		t.Fatalf("updating our own path needs no --force: %v %v", changed, err)
	}
	settings, _ := readSettingsMap(path)
	if _, ok := settings["hooks"]; !ok {
		t.Fatal("other settings must be kept")
	}
	if removed, err := uninstallStatusline(path); err != nil || !removed {
		t.Fatalf("uninstall: %v %v", removed, err)
	}
	settings, _ = readSettingsMap(path)
	if _, ok := settings["statusLine"]; ok {
		t.Fatal("statusLine should be gone")
	}
}
