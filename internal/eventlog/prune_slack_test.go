package eventlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A retention shorter than the default is enforced without delay, also long
// after it was set.
func TestShortRetentionGetsNoSlack(t *testing.T) {
	withTempDir(t)
	now := time.Now().UTC()
	fixedNow(t, now)
	f, err := os.Create(EventsJSONLPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(EventsCeiling + 1); err != nil { // sparse: no real disk
		t.Fatal(err)
	}
	_ = f.Close()
	lapsed := time.Now().Add(-2 * pruneMinInterval)
	for days, want := range map[int]bool{1: true, 7: true, 29: true, 30: false, 90: false} {
		savePruneStamp(&pruneStamp{
			Oldest:        map[string]time.Time{"events.jsonl": now.Add(-time.Duration(days)*24*time.Hour - time.Minute)},
			RetentionDays: days,
		})
		_ = os.Chtimes(pruneStampPath(), lapsed, lapsed)
		if got := NeedsPrune(days); got != want {
			t.Errorf("retention %d days, oldest record a minute past it: NeedsPrune = %v, want %v", days, got, want)
		}
	}
}

// TestAutomaticPassesAreRareWhenTheWindowIsOverTheCeiling replays 14 days of a
// hook every 15 minutes against a log whose in-window data alone is over the
// ceiling. A pass can only bring the oldest record back to the window's edge, so
// without slack every one of the 1,344 hooks starts a full rewrite.
func TestAutomaticPassesAreRareWhenTheWindowIsOverTheCeiling(t *testing.T) {
	withTempDir(t)
	f, err := os.Create(EventsJSONLPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(EventsCeiling + 1); err != nil { // sparse: no real disk
		t.Fatal(err)
	}
	_ = f.Close()

	const window = 30 * 24 * time.Hour
	start := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	now := start
	prev := nowUTC
	nowUTC = func() time.Time { return now }
	t.Cleanup(func() { nowUTC = prev })
	lapsed := time.Now().Add(-2 * pruneMinInterval)
	pass := func() {
		savePruneStamp(&pruneStamp{
			Oldest:        map[string]time.Time{"events.jsonl": now.Add(-window)},
			RetentionDays: 30,
		})
		_ = os.Chtimes(pruneStampPath(), lapsed, lapsed)
	}
	pass()

	passes := 0
	for now = start.Add(pruneMinInterval); !now.After(start.Add(14 * 24 * time.Hour)); now = now.Add(pruneMinInterval) {
		if NeedsPrune(30) {
			passes++
			pass()
		}
	}
	if passes != 13 {
		t.Fatalf("%d passes in 14 days, want 13 (about one a day)", passes)
	}
}

func TestPruneStampRecordsTheRetentionItUsed(t *testing.T) {
	withTempDir(t)
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	fixedNow(t, now)
	writeEvents(t, iso(20, now), iso(1, now))
	Prune(30)
	if got := loadPruneStamp().RetentionDays; got != 30 {
		t.Fatalf("stamp retention = %d, want 30", got)
	}
}

func TestPruneExpiredIgnoresTheSlack(t *testing.T) {
	withTempDir(t)
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	fixedNow(t, now)
	const window = 30 * 24 * time.Hour
	writeEvents(t,
		now.Add(-window-time.Minute).Format(time.RFC3339),
		now.Add(-window+time.Minute).Format(time.RFC3339))
	removed, err := PruneExpired(30)
	if err != nil || removed != 1 {
		t.Fatalf("a record one minute past the window must go at once: removed=%d err=%v", removed, err)
	}
	if got := len(readEventLines(t)); got != 1 {
		t.Fatalf("the record one minute inside the window must stay, got %d lines", got)
	}
}

// The retry after a killed pass can run pruneMinInterval later and then be the
// last pass for a day, so it must already remove the killed pass's temp file.
func TestRetryAfterAKilledPassSweepsItsTemp(t *testing.T) {
	dir := withTempDir(t)
	orphan := filepath.Join(dir, ".prune-killed")
	if err := os.WriteFile(orphan, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	killed := time.Now().Add(-pruneMinInterval)
	_ = os.Chtimes(orphan, killed, killed)
	Prune(30)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("temp file of a pass killed %v ago should be swept", pruneMinInterval)
	}
}
