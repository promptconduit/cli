package retention

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSettings(t *testing.T, home, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupPeriodDays(t *testing.T) {
	cases := map[string]struct {
		body string // "" = no settings file
		want int
	}{
		"no file":      {"", 30},
		"key unset":    {`{"theme":"dark"}`, 30},
		"invalid json": {`{nope`, 30},
		"zero":         {`{"cleanupPeriodDays":0}`, 30},
		"set":          {`{"cleanupPeriodDays":14}`, 14},
		"long":         {`{"cleanupPeriodDays":365}`, 365},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			if c.body != "" {
				writeSettings(t, home, c.body)
			}
			if got := CleanupPeriodDays(home); got != c.want {
				t.Fatalf("got %d, want %d", got, c.want)
			}
		})
	}
}

// fixture writes a transcript last modified ageDays ago.
func fixture(t *testing.T, dir, name string, now time.Time, ageDays int) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.AddDate(0, 0, -ageDays)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScan(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	fresh := fixture(t, dir, "fresh.jsonl", now, 5)
	edge := fixture(t, dir, "edge.jsonl", now, 24) // 6 days left of 30: at risk
	old := fixture(t, dir, "old.jsonl", now, 28)
	syncedOld := fixture(t, dir, "synced.jsonl", now, 29)
	paths := []string{fresh, edge, old, syncedOld, filepath.Join(dir, "gone.jsonl")}
	synced := func(p string) bool { return p == syncedOld }

	r := Scan(paths, DefaultCleanupPeriodDays, now, synced)
	if r.AtRiskCount != 2 {
		t.Fatalf("at risk = %d, want 2", r.AtRiskCount)
	}
	if want := now.AddDate(0, 0, -28).Local().Format("2006-01-02"); r.OldestDate != want {
		t.Fatalf("oldest = %q, want %q", r.OldestDate, want)
	}
	if !strings.Contains(r.Warning(), "2 unsynced") || !strings.Contains(r.Warning(), SyncCommand) {
		t.Fatalf("warning = %q", r.Warning())
	}
	b, _ := json.Marshal(r)
	for _, k := range []string{`"at_risk_count":2`, `"oldest_date"`, `"cleanup_period_days":30`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("json %s missing %s", b, k)
		}
	}
}

func TestScanHonorsPeriodAndNoWarningWhenSafe(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	p := fixture(t, dir, "a.jsonl", now, 28)

	// With a 90-day period a 28-day-old transcript is safe: no warning.
	r := Scan([]string{p}, 90, now, func(string) bool { return false })
	if r.AtRiskCount != 0 || r.Warning() != "" || r.OldestDate != "" {
		t.Fatalf("expected nothing at risk, got %+v", r)
	}
	// Unset period (0) falls back to the 30-day default.
	if r := Scan([]string{p}, 0, now, nil); r.AtRiskCount != 1 || r.CleanupPeriodDays != 30 {
		t.Fatalf("default period not used: %+v", r)
	}
}
